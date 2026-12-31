package transcript

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Use physical lines and wire values independently of the span index.
func TestEvidenceRecordContract(t *testing.T) {
	for _, tc := range []struct {
		dir   string
		count int
	}{{"E01-basic", 6}, {"E03-large", 15}} {
		t.Run(tc.dir, func(t *testing.T) {
			dir := filepath.Join("..", "..", "evidence", tc.dir)
			read := func(name string) [][]byte {
				b, e := os.ReadFile(filepath.Join(dir, name))
				if e != nil {
					t.Fatal("fixture unavailable")
				}
				lines := bytes.SplitAfter(bytes.TrimSuffix(b, []byte{10}), []byte{10})
				if len(lines) != tc.count {
					t.Fatalf("got %d records, want %d", len(lines), tc.count)
				}
				return bytes.SplitAfter(b, []byte{10})[:tc.count]
			}
			path := filepath.Join(dir, "transcript.jsonl")
			compact, full := read("transcript.jsonl"), read("transcript_full.jsonl")
			summary, e := ParseFile(path)
			if e != nil || len(summary.Steps) != tc.count {
				t.Fatal("compact count or parse failure")
			}
			type wire struct {
				Content, Thinking string
				Calls             json.RawMessage `json:"tool_calls"`
			}
			weight := func(line []byte) int {
				var w wire
				if json.Unmarshal(line, &w) != nil {
					t.Fatal("invalid fixture")
				}
				return (len(w.Content) + len(w.Thinking) + len(w.Calls) + 3) / 4
			}
			var offset int64
			total := 0
			for i, s := range summary.Steps {
				line := compact[i]
				source, kind, cat := "MODEL", "PLANNER_RESPONSE", CategoryResponse
				var names, fields []string
				switch i {
				case 0, 6:
					source, kind, cat = "USER_EXPLICIT", "USER_INPUT", CategoryUserInput
				case 2, 4, 8, 9, 11, 13:
					kind, cat = "GENERIC", CategoryToolResult
				case 1, 3, 7, 10, 12:
					cat = CategoryToolCall
					names = []string{"run_command"}
					if i == 1 {
						names = []string{"write_file"}
					}
					if i == 7 {
						names = append(names, "write_file")
					}
				}
				if i == 7 {
					fields = []string{"tool_calls"}
				}
				if i == 8 {
					fields = []string{"content"}
				}
				if s.RecordID != i || s.StepIndex != i || s.Source != source || s.Type != kind || s.Category != cat || !slices.Equal(names, s.ToolNames) || !slices.Equal(fields, s.TruncatedFields) || s.Span != (ByteSpan{offset, int64(len(line))}) || s.EstimatedTokens != weight(line) {
					t.Errorf("record %d metadata mismatch", i)
				}
				offset += int64(len(line))
				total += weight(line)
				preview, err := LoadRawPayload(path, s.Span)
				if err != nil || !bytes.Equal(preview, bytes.TrimSpace(line)) {
					t.Errorf("record %d preview mismatch", i)
				}
				raw, recovered, reason, err := LoadStepPayload(path, s)
				want := line
				if len(fields) > 0 {
					// The stored full record may itself contain an abbreviated tool result.
					want = full[i]
					estimate, ok := EstimateRecoveredStep(s, raw)
					if !ok || estimate != weight(want) {
						t.Errorf("record %d recovered weight mismatch", i)
					}
				}
				if err != nil || reason != "" || recovered != (len(fields) > 0) || !bytes.Equal(raw, bytes.TrimSpace(want)) {
					t.Errorf("record %d raw payload mismatch", i)
				}
			}
			if summary.TotalEstimated != total {
				t.Error("matrix input total mismatch")
			}
		})
	}
}
