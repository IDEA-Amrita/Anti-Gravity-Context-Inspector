package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEvidenceE01Basic(t *testing.T) {
	path := filepath.Join("..", "..", "evidence", "E01-basic", "transcript.jsonl")
	summary, err := ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile(%q) failed: %v", path, err)
	}

	if summary.TotalSteps != 6 {
		t.Fatalf("expected 6 steps, got %d", summary.TotalSteps)
	}
	if summary.TruncatedStepCount != 0 {
		t.Fatalf("expected 0 truncated steps, got %d", summary.TruncatedStepCount)
	}
	if summary.Steps[0].Category != CategoryUserInput {
		t.Errorf("step 0 category = %q, want %q", summary.Steps[0].Category, CategoryUserInput)
	}
	if summary.Steps[1].Category != CategoryToolCall {
		t.Errorf("step 1 category = %q, want %q", summary.Steps[1].Category, CategoryToolCall)
	}
	if len(summary.Steps[1].ToolNames) != 1 || summary.Steps[1].ToolNames[0] != "write_file" {
		t.Errorf("step 1 tool names = %v, want [write_file]", summary.Steps[1].ToolNames)
	}
	if summary.Steps[2].Category != CategoryToolResult {
		t.Errorf("step 2 category = %q, want %q", summary.Steps[2].Category, CategoryToolResult)
	}
	if summary.Steps[5].Category != CategoryResponse {
		t.Errorf("step 5 category = %q, want %q", summary.Steps[5].Category, CategoryResponse)
	}
	if summary.LatestObservedInput != 2305 || summary.LatestObservedCacheRead != 15891 {
		t.Errorf("latest observed input/cache = (%d, %d), want (2305, 15891)",
			summary.LatestObservedInput, summary.LatestObservedCacheRead)
	}
	if summary.LatestObservedContextSize != 18196 {
		t.Errorf("latest observed context size = %d, want 18196", summary.LatestObservedContextSize)
	}
	if summary.TotalObservedOutputTokens != 404+168+847 {
		t.Errorf("total observed output = %d, want %d", summary.TotalObservedOutputTokens, 404+168+847)
	}
}

func TestParseEvidenceE03LargeAndLazyLoad(t *testing.T) {
	compactPath := filepath.Join("..", "..", "evidence", "E03-large", "transcript.jsonl")
	fullPath := filepath.Join("..", "..", "evidence", "E03-large", "transcript_full.jsonl")

	summary, err := ParseFile(compactPath)
	if err != nil {
		t.Fatalf("ParseFile(%q) failed: %v", compactPath, err)
	}

	if summary.TotalSteps != 15 {
		t.Fatalf("expected 15 steps, got %d", summary.TotalSteps)
	}
	if summary.TruncatedStepCount != 2 {
		t.Fatalf("expected 2 truncated steps, got %d", summary.TruncatedStepCount)
	}

	// Verify step 7 (large write_file tool_calls) and step 8 (large command output) are flagged.
	if len(summary.Steps[7].TruncatedFields) == 0 || summary.Steps[7].TruncatedFields[0] != "tool_calls" {
		t.Errorf("step 7 truncated_fields = %v, want [tool_calls]", summary.Steps[7].TruncatedFields)
	}
	if len(summary.Steps[8].TruncatedFields) == 0 || summary.Steps[8].TruncatedFields[0] != "content" {
		t.Errorf("step 8 truncated_fields = %v, want [content]", summary.Steps[8].TruncatedFields)
	}

	// Verify lazy loading of a compact record via ByteSpan.
	rawCompact, err := LoadRawPayload(compactPath, summary.Steps[7].Span)
	if err != nil {
		t.Fatalf("LoadRawPayload(compact) failed: %v", err)
	}
	var compactObj map[string]any
	if err := json.Unmarshal(rawCompact, &compactObj); err != nil {
		t.Fatalf("compact raw payload is not valid JSON: %v", err)
	}
	if int(compactObj["step_index"].(float64)) != 7 {
		t.Errorf("compact step_index = %v, want 7", compactObj["step_index"])
	}

	// Verify lazy lookup of the untruncated record in transcript_full.jsonl.
	fullIndex, err := BuildStepSpanIndex(fullPath)
	if err != nil {
		t.Fatalf("BuildStepSpanIndex(%q) failed: %v", fullPath, err)
	}
	fullSpan, ok := fullIndex[7]
	if !ok {
		t.Fatalf("step 7 missing from full index")
	}
	rawFull, err := LoadRawPayload(fullPath, fullSpan)
	if err != nil {
		t.Fatalf("LoadRawPayload(full) failed: %v", err)
	}
	if len(rawFull) <= len(rawCompact) {
		t.Errorf("expected full payload (%d bytes) > compact payload (%d bytes)", len(rawFull), len(rawCompact))
	}
	if strings.Contains(string(rawFull), "<truncated ") {
		t.Errorf("full payload should not contain truncation marker")
	}
}

func TestEdgeCasesAudit(t *testing.T) {
	t.Run("empty file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "empty.jsonl")
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := ParseFile(p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.TotalSteps != 0 {
			t.Fatalf("expected 0 steps, got %d", summary.TotalSteps)
		}
	})

	t.Run("malformed middle line fails", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "bad.jsonl")
		data := "{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"ok\"}\n{not valid json\n"
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ParseFile(p); err == nil {
			t.Fatal("expected error for malformed JSONL line")
		}
	})

	t.Run("incomplete trailing record warns and succeeds", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "trailing.jsonl")
		data := "{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"hello\"}\n{\"step_index\":1,\"type\":\"PLANNER_RESP"
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := ParseFile(p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.TotalSteps != 1 {
			t.Fatalf("expected 1 valid step, got %d", summary.TotalSteps)
		}
		if len(summary.Warnings) == 0 {
			t.Fatal("expected warning for incomplete trailing record")
		}
	})

	t.Run("record larger than 64KB", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "huge_line.jsonl")
		big := strings.Repeat("A", 130*1024)
		line := fmt.Sprintf("{\"step_index\":0,\"type\":\"GENERIC\",\"content\":%q}\n", big)
		if err := os.WriteFile(p, []byte(line), 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := ParseFile(p)
		if err != nil {
			t.Fatalf("ParseFile failed on >64KB line: %v", err)
		}
		if summary.TotalSteps != 1 {
			t.Fatalf("expected 1 step, got %d", summary.TotalSteps)
		}
		raw, err := LoadRawPayload(p, summary.Steps[0].Span)
		if err != nil {
			t.Fatalf("LoadRawPayload failed on >64KB line: %v", err)
		}
		if len(raw) < 130*1024 {
			t.Fatalf("expected >= 130KB raw payload, got %d", len(raw))
		}
	})

	t.Run("missing optional fields and duplicate step index", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "dup.jsonl")
		data := "{\"step_index\":2}\n{\"step_index\":2}\n{\"step_index\":1}\n"
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := ParseFile(p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if summary.TotalSteps != 3 {
			t.Fatalf("expected 3 steps, got %d", summary.TotalSteps)
		}
		if len(summary.Warnings) < 2 {
			t.Fatalf("expected duplicate and non-monotonic warnings, got %v", summary.Warnings)
		}
	})

	t.Run("missing transcript_full fallback and invalid byte span", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "transcript.jsonl")
		data := "{\"step_index\":0,\"type\":\"GENERIC\",\"content\":\"<truncated 100 bytes>\",\"truncated_fields\":[\"content\"]}\n"
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := ParseFile(p)
		if err != nil {
			t.Fatal(err)
		}
		payload, fromFull, reason, err := LoadStepPayload(p, summary.Steps[0])
		if err != nil {
			t.Fatalf("LoadStepPayload fallback failed: %v", err)
		}
		if fromFull || reason == "" || len(payload) == 0 {
			t.Fatalf("expected fallback with reason, got fromFull=%v reason=%q len=%d", fromFull, reason, len(payload))
		}
		if _, err := LoadRawPayload(p, ByteSpan{Offset: 99999, Length: 10}); err == nil {
			t.Fatal("expected error for out-of-bounds ByteSpan")
		}
		if _, err := LoadRawPayload(p, ByteSpan{Offset: -1, Length: 10}); err == nil {
			t.Fatal("expected error for negative ByteSpan offset")
		}
	})

	t.Run("duplicate step_index in full transcript resolves by RecordID with ambiguity warning", func(t *testing.T) {
		dir := t.TempDir()
		tx := filepath.Join(dir, "transcript.jsonl")
		full := filepath.Join(dir, "transcript_full.jsonl")
		txData := "{\"step_index\":5,\"type\":\"GENERIC\",\"content\":\"<truncated 10 bytes>\",\"truncated_fields\":[\"content\"]}\n" +
			"{\"step_index\":5,\"type\":\"GENERIC\",\"content\":\"<truncated 20 bytes>\",\"truncated_fields\":[\"content\"]}\n"
		fullData := "{\"step_index\":5,\"type\":\"GENERIC\",\"content\":\"first-full-record\"}\n" +
			"{\"step_index\":5,\"type\":\"GENERIC\",\"content\":\"second-full-record\"}\n"
		if err := os.WriteFile(tx, []byte(txData), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(fullData), 0600); err != nil {
			t.Fatal(err)
		}
		summary, err := ParseFile(tx)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := BuildFullIndex(full)
		if err != nil {
			t.Fatal(err)
		}
		raw1, fromFull, reason, err := LoadStepPayloadWithFullIndex(tx, full, true, idx, summary.Steps[1])
		if err != nil || !fromFull {
			t.Fatalf("expected full resolution for second duplicate step, got fromFull=%v err=%v", fromFull, err)
		}
		if !strings.Contains(string(raw1), "second-full-record") {
			t.Fatalf("resolved wrong record for duplicate step_index: %s", string(raw1))
		}
		if !strings.Contains(reason, "duplicate step_index 5") {
			t.Fatalf("expected ambiguity warning, got %q", reason)
		}
	})
}

func BenchmarkParse200kTokens(b *testing.B) {
	// Generate a synthetic ~200,000-token (~800 KB) JSONL file in b.TempDir().
	// Each record has ~800 bytes of content (~200 tokens); 1,000 records ~= 200,000 tokens.
	tmpFile := filepath.Join(b.TempDir(), "bench_200k.jsonl")
	payload := strings.Repeat("abcdefghij", 80) // 800 bytes ~= 200 tokens

	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&sb,
			`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T04:00:34Z","model":"gemini-helium-high","input_tokens":200,"output_tokens":200,"content":%q}`+"\n",
			i, payload,
		)
	}
	if err := os.WriteFile(tmpFile, []byte(sb.String()), 0600); err != nil {
		b.Fatalf("write benchmark fixture: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		summary, err := ParseFile(tmpFile)
		if err != nil {
			b.Fatalf("ParseFile failed: %v", err)
		}
		if summary.TotalSteps != 1000 {
			b.Fatalf("expected 1000 steps, got %d", summary.TotalSteps)
		}
	}
}
