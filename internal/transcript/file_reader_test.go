package transcript

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func TestFileReaderBuildsBlocksAndPreviewsPayloads(t *testing.T) {
	path := writeSyntheticCompact(t, `{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","content":"hello\nworld","thinking":"","tool_calls":[{"name":"read","args":{"path":"a.go"}}]}`+"\n")

	r, err := NewFileReader(context.Background(), path, filepath.Join(t.TempDir(), "missing-full.jsonl"), Options{})
	if err != nil {
		t.Fatal(err)
	}

	want := []Block{
		{Key: BlockKey{Offset: 0, Field: "content"}, Step: 7, Source: "MODEL", Type: "PLANNER_RESPONSE"},
		{Key: BlockKey{Offset: 0, Field: "thinking"}, Step: 7, Source: "MODEL", Type: "PLANNER_RESPONSE"},
		{Key: BlockKey{Offset: 0, Field: "tool_calls"}, Step: 7, Source: "MODEL", Type: "PLANNER_RESPONSE"},
	}
	if got := r.Blocks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocks() = %#v, want %#v", got, want)
	}

	previews := map[string]string{
		"content":    "hello\nworld",
		"thinking":   "",
		"tool_calls": `[{"name":"read","args":{"path":"a.go"}}]`,
	}
	for _, block := range want {
		got, err := r.Preview(context.Background(), block.Key)
		if err != nil {
			t.Fatalf("Preview(%+v): %v", block.Key, err)
		}
		if got.Text != previews[block.Key.Field] {
			t.Fatalf("Preview(%+v) = %q, want %q", block.Key, got.Text, previews[block.Key.Field])
		}
	}
}

func TestDocumentedSyntheticFixture(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "transcript", "compact-basic.jsonl")
	r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	blocks := r.Blocks()
	if len(blocks) != 4 {
		t.Fatalf("fixture blocks = %#v, want 4", blocks)
	}
	if blocks[3].Key.Field != "tool_calls" || !blocks[3].Truncated {
		t.Fatalf("fixture tool_calls block = %+v", blocks[3])
	}
}

func TestFileReaderFramesJSONL(t *testing.T) {
	record1 := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"one"}`
	record2 := `{"step_index":2,"source":"NEW_SOURCE","type":"NEW_TYPE","content":"two"}`
	tests := []struct {
		name     string
		contents string
		want     []Block
	}{
		{name: "empty"},
		{name: "LF", contents: record1 + "\n" + record2 + "\n", want: []Block{
			{Key: BlockKey{Offset: 0, Field: "content"}, Step: 1, Source: "USER_EXPLICIT", Type: "USER_INPUT"},
			{Key: BlockKey{Offset: int64(len(record1) + 1), Field: "content"}, Step: 2, Source: "NEW_SOURCE", Type: "NEW_TYPE"},
		}},
		{name: "CRLF", contents: record1 + "\r\n" + record2 + "\r\n", want: []Block{
			{Key: BlockKey{Offset: 0, Field: "content"}, Step: 1, Source: "USER_EXPLICIT", Type: "USER_INPUT"},
			{Key: BlockKey{Offset: int64(len(record1) + 2), Field: "content"}, Step: 2, Source: "NEW_SOURCE", Type: "NEW_TYPE"},
		}},
		{name: "valid final without newline", contents: record1, want: []Block{
			{Key: BlockKey{Offset: 0, Field: "content"}, Step: 1, Source: "USER_EXPLICIT", Type: "USER_INPUT"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, tt.contents), "unused-full", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Blocks(); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Blocks() = %#v, want %#v", got, tt.want)
			}
			if tt.name == "valid final without newline" && !r.Stats().ProvisionalTail {
				t.Fatal("valid unterminated record was not marked provisional")
			}
		})
	}
}

func TestFileReaderSkipsMalformedRecordsAndIncompleteTail(t *testing.T) {
	valid1 := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	malformed := `{"step_index":2,"source":"MODEL","type":]}`
	valid2 := `{"step_index":3,"source":"MODEL","type":"B","content":"three"}`
	incomplete := `{"step_index":4,"source":"MODEL"`
	contents := strings.Join([]string{valid1, "", malformed, valid2, incomplete}, "\n")

	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, contents), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	blocks := r.Blocks()
	if len(blocks) != 2 || blocks[0].Step != 1 || blocks[1].Step != 3 {
		t.Fatalf("valid neighboring blocks not preserved: %#v", blocks)
	}
	stats := r.Stats()
	if stats.CompactComplete || !stats.PendingTail {
		t.Fatalf("Stats() = %+v, want incomplete snapshot with pending tail", stats)
	}
	diagnostics := r.Diagnostics()
	if len(diagnostics) != 2 || diagnostics[0].Kind != DiagnosticBlankLine || diagnostics[1].Kind != DiagnosticMalformedJSON {
		t.Fatalf("Diagnostics() = %#v", diagnostics)
	}
}

func TestFileReaderRejectsBOMAndStrictJSONProblems(t *testing.T) {
	base := `{"step_index":1,"source":"USER","type":"A","content":"ok"}`
	tests := []struct {
		name string
		data []byte
		kind DiagnosticKind
	}{
		{name: "BOM", data: append([]byte{0xef, 0xbb, 0xbf}, []byte(base+"\n")...), kind: DiagnosticBOM},
		{name: "duplicate top-level key", data: []byte(`{"step_index":1,"source":"USER","type":"A","content":"a","content":"b"}` + "\n"), kind: DiagnosticDuplicateKey},
		{name: "escaped duplicate top-level key", data: []byte(`{"step_index":1,"source":"USER","type":"A","content":"a","\u0063ontent":"b"}` + "\n"), kind: DiagnosticDuplicateKey},
		{name: "invalid UTF-8", data: append([]byte(`{"step_index":1,"source":"USER","type":"A","content":"`), append([]byte{0xff}, []byte(`"}`+"\n")...)...), kind: DiagnosticInvalidUTF8},
		{name: "unpaired high surrogate", data: []byte(`{"step_index":1,"source":"USER","type":"A","content":"\uD800"}` + "\n"), kind: DiagnosticInvalidUnicode},
		{name: "unpaired low surrogate", data: []byte(`{"step_index":1,"source":"USER","type":"A","content":"\uDC00"}` + "\n"), kind: DiagnosticInvalidUnicode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeSyntheticCompactBytes(t, tt.data)
			r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Blocks(); len(got) != 0 {
				t.Fatalf("Blocks() = %#v, want none", got)
			}
			if got := r.Diagnostics(); len(got) != 1 || got[0].Kind != tt.kind {
				t.Fatalf("Diagnostics() = %#v, want %q", got, tt.kind)
			}
		})
	}
}

func TestFileReaderDistinguishesMalformedFromIncompleteFinalRecord(t *testing.T) {
	malformed := `{"step_index":1,"source":"USER","type":]}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, malformed), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Stats().PendingTail {
		t.Fatal("complete malformed terminal record was classified as incomplete")
	}
	if got := r.Diagnostics(); len(got) != 1 || got[0].Kind != DiagnosticMalformedJSON {
		t.Fatalf("Diagnostics() = %#v", got)
	}
}

func TestFileReaderValidSurrogatePairAndNullPayload(t *testing.T) {
	record := `{"step_index":1,"source":"MODEL","type":"A","content":"\uD83D\uDE80","thinking":null}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	content, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "content"})
	if err != nil || content.Text != "🚀" {
		t.Fatalf("surrogate pair preview = %q, %v", content.Text, err)
	}
	thinking, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "thinking"})
	if err != nil || thinking.Text != "null" {
		t.Fatalf("null preview = %q, %v", thinking.Text, err)
	}
}

func TestFileReaderClassifiesIncompleteLowSurrogateTail(t *testing.T) {
	incomplete := `{"step_index":1,"source":"MODEL","type":"A","content":"\uD800\u`
	t.Run("unterminated final record remains pending", func(t *testing.T) {
		r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, incomplete), "unused-full", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if !r.Stats().PendingTail || len(r.Diagnostics()) != 0 || len(r.Blocks()) != 0 {
			t.Fatalf("stats=%+v diagnostics=%#v blocks=%#v", r.Stats(), r.Diagnostics(), r.Blocks())
		}
	})

	t.Run("newline terminated record is malformed", func(t *testing.T) {
		r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, incomplete+"\n"), "unused-full", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Stats().PendingTail {
			t.Fatal("newline-terminated invalid Unicode was treated as a pending tail")
		}
		if got := r.Diagnostics(); len(got) != 1 || got[0].Kind != DiagnosticInvalidUnicode {
			t.Fatalf("diagnostics=%#v, want invalid Unicode", got)
		}
	})

	t.Run("completed non-low surrogate is definitively malformed", func(t *testing.T) {
		record := `{"step_index":1,"source":"MODEL","type":"A","content":"\uD800\u0041"}`
		r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record), "unused-full", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Stats().PendingTail {
			t.Fatal("definitively malformed Unicode was treated as a pending tail")
		}
		if got := r.Diagnostics(); len(got) != 1 || got[0].Kind != DiagnosticInvalidUnicode {
			t.Fatalf("diagnostics=%#v, want invalid Unicode", got)
		}
	})
}

func TestFileReaderValidatesRequiredMetadataTypes(t *testing.T) {
	tests := []struct {
		name   string
		record string
		valid  bool
	}{
		{name: "missing step", record: `{"source":"USER","type":"A","content":"x"}`},
		{name: "null step", record: `{"step_index":null,"source":"USER","type":"A","content":"x"}`},
		{name: "string step", record: `{"step_index":"0","source":"USER","type":"A","content":"x"}`},
		{name: "missing source", record: `{"step_index":0,"type":"A","content":"x"}`},
		{name: "null source", record: `{"step_index":0,"source":null,"type":"A","content":"x"}`},
		{name: "object source", record: `{"step_index":0,"source":{},"type":"A","content":"x"}`},
		{name: "missing type", record: `{"step_index":0,"source":"USER","content":"x"}`},
		{name: "null type", record: `{"step_index":0,"source":"USER","type":null,"content":"x"}`},
		{name: "array type", record: `{"step_index":0,"source":"USER","type":[],"content":"x"}`},
		{name: "zero step with string metadata", record: `{"step_index":0,"source":"USER","type":"A","content":"x"}`, valid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, tt.record+"\n"), "unused-full", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if tt.valid {
				if blocks := r.Blocks(); len(blocks) != 1 || blocks[0].Step != 0 || blocks[0].Source != "USER" || blocks[0].Type != "A" {
					t.Fatalf("valid metadata blocks=%#v", blocks)
				}
				return
			}
			if len(r.Blocks()) != 0 {
				t.Fatalf("invalid metadata produced blocks=%#v", r.Blocks())
			}
			if diagnostics := r.Diagnostics(); len(diagnostics) != 1 || diagnostics[0].Kind != DiagnosticUnsupportedData {
				t.Fatalf("diagnostics=%#v, want unsupported data", diagnostics)
			}
		})
	}
}

func TestFileReaderValidatesJSONGrammarWithoutNormalizingToolCalls(t *testing.T) {
	valid := `[true,false,null,-12,0,1.25,6.02e+23,{"nested":[1,2,3]}]`
	record := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":` + valid + `}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "tool_calls"})
	if err != nil || got.Text != valid {
		t.Fatalf("tool_calls = %q, %v; want %q", got.Text, err, valid)
	}

	invalidValues := []string{"truex", "01", "-", "1.", "1e", "[1,]", `{"a":1,}`}
	for _, value := range invalidValues {
		t.Run(value, func(t *testing.T) {
			bad := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":` + value + `}`
			r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, bad+"\n"), "unused-full", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Blocks()) != 0 || len(r.Diagnostics()) != 1 {
				t.Fatalf("invalid JSON accepted: blocks=%#v diagnostics=%#v", r.Blocks(), r.Diagnostics())
			}
		})
	}
}

func TestPreviewRejectsUnsupportedTextType(t *testing.T) {
	record := `{"step_index":1,"source":"MODEL","type":"A","content":42}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Preview(context.Background(), r.Blocks()[0].Key); !errors.Is(err, ErrUnsupportedFieldType) {
		t.Fatalf("Preview error = %v", err)
	}
}

func TestConstructorValidationAndNoFullLogAccess(t *testing.T) {
	if _, err := NewFileReader(context.Background(), "missing-compact", "unused-full", Options{}); err == nil {
		t.Fatal("missing compact transcript unexpectedly succeeded")
	}
	path := writeSyntheticCompact(t, `{"step_index":1,"source":"USER","type":"A","content":"one"}`+"\n")
	if _, err := NewFileReader(context.Background(), path, string([]byte{'i', 'n', 'v', 'a', 'l', 'i', 'd', 0, 'p', 'a', 't', 'h'}), Options{}); err != nil {
		t.Fatalf("constructor accessed or rejected unused full path: %v", err)
	}
	if _, err := NewFileReader(context.Background(), path, "unused-full", Options{MaxBlocks: -1}); err == nil {
		t.Fatal("negative option unexpectedly succeeded")
	}
}

func TestPreviewReportsRemovedOrTruncatedCompactFile(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	for _, mutate := range []struct {
		name string
		fn   func(string) error
	}{
		{name: "removed", fn: os.Remove},
		{name: "truncated", fn: func(path string) error { return os.WriteFile(path, nil, 0o600) }},
	} {
		t.Run(mutate.name, func(t *testing.T) {
			path := writeSyntheticCompact(t, record+"\n")
			r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if err := mutate.fn(path); err != nil {
				t.Fatal(err)
			}
			_, err = r.Preview(context.Background(), r.Blocks()[0].Key)
			if mutate.name == "removed" {
				if err == nil || errors.Is(err, ErrStaleBlockKey) {
					t.Fatalf("removed file error = %v", err)
				}
			} else if !errors.Is(err, ErrStaleBlockKey) {
				t.Fatalf("truncated file error = %v", err)
			}
		})
	}
}

func TestFileReaderPreservesEscapesAndNestedToolCallBytes(t *testing.T) {
	toolCalls := `[ {"name":"x","args":{"dup":1,"dup":2,"quote":"\\\"","slash":"\\\\"}} ]`
	record := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"A\u263A \\\"quoted\\\" \\\\ path","tool_calls":` + toolCalls + `}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	content, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "content"})
	if err != nil || content.Text != "A☺ \\\"quoted\\\" \\\\ path" {
		t.Fatalf("content preview = %q, %v", content.Text, err)
	}
	tools, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "tool_calls"})
	if err != nil || tools.Text != toolCalls {
		t.Fatalf("tool_calls preview = %q, %v; want exact %q", tools.Text, err, toolCalls)
	}
}

func TestFileReaderPreservesTruncatedAndMissingFields(t *testing.T) {
	record := `{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","content":"","tool_calls":[],"truncated_fields":["thinking","thinking","tool_calls"]}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []Block{
		{Key: BlockKey{Offset: 0, Field: "content"}, Step: 9, Source: "MODEL", Type: "PLANNER_RESPONSE"},
		{Key: BlockKey{Offset: 0, Field: "thinking"}, Step: 9, Source: "MODEL", Type: "PLANNER_RESPONSE", Truncated: true},
		{Key: BlockKey{Offset: 0, Field: "tool_calls"}, Step: 9, Source: "MODEL", Type: "PLANNER_RESPONSE", Truncated: true},
	}
	if got := r.Blocks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocks() = %#v, want %#v", got, want)
	}
	if got, err := r.Preview(context.Background(), want[0].Key); err != nil || got.Text != "" {
		t.Fatalf("empty content = %q, %v", got.Text, err)
	}
	if _, err := r.Preview(context.Background(), want[1].Key); !errors.Is(err, ErrCompactFieldMissing) {
		t.Fatalf("missing truncated preview error = %v", err)
	}
	if got, err := r.Preview(context.Background(), want[2].Key); err != nil || got.Text != "[]" {
		t.Fatalf("empty tool_calls = %q, %v", got.Text, err)
	}
	if _, err := r.Resolve(context.Background(), want[2].Key); !errors.Is(err, ErrResolutionUnsupported) {
		t.Fatalf("truncated Resolve error = %v", err)
	}
	if got, err := r.Resolve(context.Background(), want[0].Key); err != nil || got.Text != "" {
		t.Fatalf("nontruncated Resolve = %q, %v", got.Text, err)
	}
}

func TestBlocksReturnsDefensiveCopyAndRejectsInvalidKeys(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	first := r.Blocks()
	first[0].Step = 999
	if got := r.Blocks()[0].Step; got != 1 {
		t.Fatalf("caller mutated reader blocks: step = %d", got)
	}
	for _, key := range []BlockKey{{Offset: 1, Field: "content"}, {Offset: 0, Field: "unknown"}} {
		if _, err := r.Preview(context.Background(), key); !errors.Is(err, ErrBlockNotFound) {
			t.Fatalf("Preview(%+v) error = %v", key, err)
		}
	}
}

func TestFileReaderCrossesBufferBoundaryAndEnforcesRecordLimit(t *testing.T) {
	content := strings.Repeat("x", framingBufferBytes+100)
	record := fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"A","content":%q}`, content)
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{MaxRecordBytes: int64(len(record))})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "content"})
	if err != nil || got.Text != content {
		t.Fatalf("large preview length = %d, err = %v", len(got.Text), err)
	}
	_, err = NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{MaxRecordBytes: int64(len(record) - 1)})
	if !errors.Is(err, ErrRecordTooLarge) {
		t.Fatalf("oversized constructor error = %v", err)
	}
}

func TestFileReaderLimitsAreFatalAndDiagnosticsAreBounded(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	tests := []struct {
		name string
		opts Options
		data string
		want error
	}{
		{name: "record count", opts: Options{MaxCompactRecords: 1}, data: record + "\n" + record + "\n", want: ErrCompactRecordLimit},
		{name: "block count", opts: Options{MaxBlocks: 1}, data: `{"step_index":1,"source":"USER","type":"A","content":"","thinking":""}` + "\n", want: ErrCompactBlockLimit},
		{name: "index bytes", opts: Options{MaxIndexBytes: 1}, data: record + "\n", want: ErrCompactIndexLimit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewFileReader(context.Background(), writeSyntheticCompact(t, tt.data), "unused-full", tt.opts); !errors.Is(err, tt.want) {
				t.Fatalf("constructor error = %v, want %v", err, tt.want)
			}
		})
	}
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, "\n\n\n"), "unused-full", Options{MaxDiagnostics: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Diagnostics()) != 1 || r.Stats().DiagnosticsDropped != 2 {
		t.Fatalf("diagnostic bounds: diagnostics=%d stats=%+v", len(r.Diagnostics()), r.Stats())
	}
}

func TestDiagnosticIndexBudgetExhaustionIsFatal(t *testing.T) {
	t.Run("first diagnostic", func(t *testing.T) {
		reader, err := NewFileReader(context.Background(), writeSyntheticCompact(t, "\n"), "unused-full", Options{MaxIndexBytes: 1})
		if !errors.Is(err, ErrCompactIndexLimit) {
			t.Fatalf("constructor reader=%v error=%v, want %v", reader, err, ErrCompactIndexLimit)
		}
		if reader != nil {
			t.Fatal("hard index-budget failure returned a partially constructed reader")
		}
	})

	t.Run("diagnostic capacity growth", func(t *testing.T) {
		budget := int64(unsafe.Sizeof(Diagnostic{})) * 8
		reader, err := NewFileReader(context.Background(), writeSyntheticCompact(t, strings.Repeat("\n", 9)), "unused-full", Options{
			MaxDiagnostics: 16,
			MaxIndexBytes:  budget,
		})
		if !errors.Is(err, ErrCompactIndexLimit) {
			t.Fatalf("constructor reader=%v error=%v, want %v", reader, err, ErrCompactIndexLimit)
		}
		if reader != nil {
			t.Fatal("hard index-budget failure returned a partially constructed reader")
		}
	})

	t.Run("mixed valid and malformed records", func(t *testing.T) {
		valid := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
		r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, valid+"\n\n"+valid+"\n"), "unused-full", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Blocks()) != 2 || len(r.Diagnostics()) != 1 || r.Stats().DiagnosticsDropped != 0 {
			t.Fatalf("mixed records: blocks=%d diagnostics=%d stats=%+v", len(r.Blocks()), len(r.Diagnostics()), r.Stats())
		}
	})
}

func TestFileReaderCancellationAndStaleRecordDetection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewFileReader(ctx, writeSyntheticCompact(t, `{}`+"\n"), "unused-full", Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled constructor error = %v", err)
	}
	pathForPreview := writeSyntheticCompact(t, `{"step_index":1,"source":"USER","type":"A","content":"one"}`+"\n")
	previewReader, err := NewFileReader(context.Background(), pathForPreview, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := previewReader.Preview(ctx, previewReader.Blocks()[0].Key); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Preview error = %v", err)
	}
	if _, err := previewReader.Resolve(ctx, previewReader.Blocks()[0].Key); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Resolve error = %v", err)
	}

	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	path := writeSyntheticCompact(t, record+"\n")
	r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(record, "one", "two", 1)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "content"}); !errors.Is(err, ErrStaleBlockKey) {
		t.Fatalf("stale preview error = %v", err)
	}
}

func TestFileReaderEnforcesJSONNestingLimit(t *testing.T) {
	for _, tt := range []struct {
		name       string
		containers int
		wantBlocks int
		wantKind   DiagnosticKind
	}{
		{name: "below limit", containers: 126, wantBlocks: 1},
		{name: "at limit", containers: 127, wantBlocks: 1},
		{name: "above limit", containers: 128, wantKind: DiagnosticKind("json_nesting_limit")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			value := strings.Repeat("[", tt.containers) + "0" + strings.Repeat("]", tt.containers)
			record := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":` + value + `}`
			r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(r.Blocks()); got != tt.wantBlocks {
				t.Fatalf("blocks=%d, want %d; diagnostics=%#v", got, tt.wantBlocks, r.Diagnostics())
			}
			if tt.wantKind != "" {
				if diagnostics := r.Diagnostics(); len(diagnostics) != 1 || diagnostics[0].Kind != tt.wantKind {
					t.Fatalf("diagnostics=%#v, want one %q", diagnostics, tt.wantKind)
				}
			}
		})
	}

	t.Run("mixed arrays and objects", func(t *testing.T) {
		value := "0"
		for i := 0; i < 127; i++ {
			if i%2 == 0 {
				value = "[" + value + "]"
			} else {
				value = `{"v":` + value + `}`
			}
		}
		record := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":` + value + `}`
		r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
		if err != nil || len(r.Blocks()) != 1 {
			t.Fatalf("mixed nesting reader=%v blocks=%v diagnostics=%v", err, r.Blocks(), r.Diagnostics())
		}
	})

	t.Run("original 300000 level adversarial input", func(t *testing.T) {
		value := strings.Repeat("[", 300_000) + "0" + strings.Repeat("]", 300_000)
		record := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":` + value + `}`
		r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if diagnostics := r.Diagnostics(); len(diagnostics) != 1 || diagnostics[0].Kind != DiagnosticKind("json_nesting_limit") {
			t.Fatalf("diagnostics=%#v, want nesting-limit diagnostic", diagnostics)
		}
	})
}

func TestFileReaderCancelsDuringLongParsing(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "string", value: `"` + strings.Repeat("x", 1<<20) + `"`},
		{name: "whitespace", value: strings.Repeat(" ", 1<<20) + `[]`},
		{name: "flat array", value: `[` + strings.Repeat("0,", 250_000) + `0]`},
		{name: "long number", value: `1` + strings.Repeat("0", 1<<20)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":` + tt.value + `}`
			// Account for framing and the complete UTF-8 validation pass. This
			// threshold forces cancellation during syntactic parser checkpoints.
			threshold := int64(len(record)/parserContextCheckBytes + len(record)/framingBufferBytes + 20)
			ctx := newCancelAfterChecksContext(threshold)
			reader, err := NewFileReader(ctx, writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("constructor reader=%v error=%v checks=%d, want context cancellation", reader, err, ctx.checks.Load())
			}
		})
	}
}

func TestPreviewCancelsDuringParsing(t *testing.T) {
	content := strings.Repeat("x", 1<<20)
	record := fmt.Sprintf(`{"step_index":1,"source":"MODEL","type":"A","content":%q}`, content)
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Force cancellation after the UTF-8 validation pass, during JSON parsing.
	ctx := newCancelAfterChecksContext(int64(len(record)/parserContextCheckBytes + 20))
	payload, err := r.Preview(ctx, r.Blocks()[0].Key)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Preview payload bytes=%d error=%v checks=%d, want context cancellation", len(payload.Text), err, ctx.checks.Load())
	}
}

func TestCancellationBeforePublishingSuccessfulResults(t *testing.T) {
	record := `{"step_index":0,"source":"USER","type":"A","content":"one"}` + "\n"
	path := writeSyntheticCompact(t, record)

	t.Run("constructor", func(t *testing.T) {
		counter := &countingContext{}
		if _, err := NewFileReader(counter, path, "unused-full", Options{}); err != nil {
			t.Fatal(err)
		}
		ctx := newCancelAfterChecksContext(counter.checks.Load())
		reader, err := NewFileReader(ctx, path, "unused-full", Options{})
		if !errors.Is(err, context.Canceled) || reader != nil {
			t.Fatalf("constructor reader=%v error=%v checks=%d, want nil/context canceled", reader, err, ctx.checks.Load())
		}
	})

	t.Run("preview after payload decoding", func(t *testing.T) {
		r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
		if err != nil {
			t.Fatal(err)
		}
		counter := &countingContext{}
		if _, err := r.Preview(counter, r.Blocks()[0].Key); err != nil {
			t.Fatal(err)
		}
		ctx := newCancelAfterChecksContext(counter.checks.Load())
		payload, err := r.Preview(ctx, r.Blocks()[0].Key)
		if !errors.Is(err, context.Canceled) || payload != (Payload{}) {
			t.Fatalf("Preview payload=%#v error=%v checks=%d, want empty/context canceled", payload, err, ctx.checks.Load())
		}
	})
}

func TestCompactAppendPreservesSnapshotAndIntegrity(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	path := writeSyntheticCompact(t, record+"\n")
	r, err := NewFileReader(context.Background(), path, filepath.Join(t.TempDir(), "never-accessed", "full.jsonl"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(`{"step_index":2,"source":"MODEL","type":"B","content":"two"}` + "\n")
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("append errors: write=%v close=%v", writeErr, closeErr)
	}
	if got := len(r.Blocks()); got != 1 {
		t.Fatalf("immutable Blocks length = %d, want 1", got)
	}
	if got, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "content"}); err != nil || got.Text != "one" {
		t.Fatalf("preview after append = %q, %v", got.Text, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after[:len(before)], before) {
		t.Fatal("reader or append changed the original compact prefix")
	}
}

func TestFileReaderEnforcesCapturedSnapshotBoundary(t *testing.T) {
	first := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	second := `{"step_index":2,"source":"MODEL","type":"B","content":"two"}`
	path := writeSyntheticCompact(t, first+"\n")
	captured := int64(-1)
	setSnapshotCapturedTestHook(t, func(size int64) {
		captured = size
		f, openErr := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if openErr != nil {
			t.Fatal(openErr)
		}
		_, writeErr := f.WriteString(second + "\n")
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append errors: write=%v close=%v", writeErr, closeErr)
		}
	})
	r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if captured != int64(len(first)+1) {
		t.Fatalf("captured boundary=%d, want %d", captured, len(first)+1)
	}
	if blocks := r.Blocks(); len(blocks) != 1 || blocks[0].Step != 1 {
		t.Fatalf("original snapshot included appended record: %#v", blocks)
	}
	reopened, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if blocks := reopened.Blocks(); len(blocks) != 2 || blocks[1].Step != 2 {
		t.Fatalf("reopened snapshot did not include append: %#v", blocks)
	}
}

func TestFileReaderAppendCompletingIncompleteTailRequiresReopen(t *testing.T) {
	first := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	partial := `{"step_index":2,"source":"MODEL"`
	completion := `,"type":"B","content":"two"}` + "\n"
	path := writeSyntheticCompact(t, first+"\n"+partial)
	setSnapshotCapturedTestHook(t, func(int64) {
		f, openErr := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if openErr != nil {
			t.Fatal(openErr)
		}
		_, writeErr := f.WriteString(completion)
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append errors: write=%v close=%v", writeErr, closeErr)
		}
	})
	r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if blocks := r.Blocks(); len(blocks) != 1 || !r.Stats().PendingTail {
		t.Fatalf("captured snapshot blocks=%#v stats=%+v, want one block and pending tail", blocks, r.Stats())
	}
	reopened, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if blocks := reopened.Blocks(); len(blocks) != 2 || blocks[1].Step != 2 {
		t.Fatalf("reopened completed tail blocks=%#v", blocks)
	}
}

func TestFileReaderFailsWhenCapturedSnapshotIsTruncated(t *testing.T) {
	path := writeSyntheticCompact(t, `{"step_index":1,"source":"USER","type":"A","content":"one"}`+"\n")
	setSnapshotCapturedTestHook(t, func(int64) {
		if truncateErr := os.Truncate(path, 0); truncateErr != nil {
			t.Fatal(truncateErr)
		}
	})
	reader, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if !errors.Is(err, ErrCompactSnapshotChanged) {
		t.Fatalf("constructor reader=%v error=%v, want %v", reader, err, ErrCompactSnapshotChanged)
	}
	if reader != nil {
		t.Fatal("truncated snapshot returned a partially constructed reader")
	}
}

func TestPreviewDoesNotLeakFileDescriptors(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/proc descriptor accounting is Linux-specific")
	}
	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	countFDs := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := countFDs()
	for i := 0; i < 50; i++ {
		if _, err := r.Preview(context.Background(), BlockKey{Offset: 0, Field: "content"}); err != nil {
			t.Fatal(err)
		}
	}
	if after := countFDs(); after > before+1 {
		t.Fatalf("file descriptors grew from %d to %d", before, after)
	}
}

func TestConcurrentBlocksPreviewAndResolve(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"A","content":"one","thinking":"two","tool_calls":[]}`
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record+"\n"), "unused-full", Options{MaxConcurrentPayloadReads: 2})
	if err != nil {
		t.Fatal(err)
	}
	blocks := r.Blocks()
	var wg sync.WaitGroup
	errs := make(chan error, 48)
	for i := 0; i < 48; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			block := blocks[i%len(blocks)]
			if _, err := r.Preview(context.Background(), block.Key); err != nil {
				errs <- err
				return
			}
			if _, err := r.Resolve(context.Background(), block.Key); err != nil {
				errs <- err
				return
			}
			_ = r.Blocks()
			_ = r.Stats()
			_ = r.Diagnostics()
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestReadOnlyTranscriptIntegrity(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"A","content":"one"}` + "\n"
	path := writeSyntheticCompact(t, record)
	before := sha256.Sum256([]byte(record))
	r, err := NewFileReader(context.Background(), path, "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Preview(context.Background(), r.Blocks()[0].Key); err != nil {
		t.Fatal(err)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if after := sha256.Sum256(afterBytes); after != before {
		t.Fatalf("compact transcript hash changed: %x -> %x", before, after)
	}
}

func writeSyntheticCompact(t *testing.T, contents string) string {
	t.Helper()
	return writeSyntheticCompactBytes(t, []byte(contents))
}

func writeSyntheticCompactBytes(t *testing.T, contents []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic-transcript.jsonl")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func setSnapshotCapturedTestHook(t *testing.T, hook func(int64)) {
	t.Helper()
	if snapshotCapturedTestHook != nil {
		t.Fatal("snapshot capture test hook already installed")
	}
	snapshotCapturedTestHook = hook
	t.Cleanup(func() { snapshotCapturedTestHook = nil })
}

type cancelAfterChecksContext struct {
	threshold int64
	checks    atomic.Int64
	done      chan struct{}
	once      sync.Once
}

type countingContext struct {
	checks atomic.Int64
}

func (c *countingContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *countingContext) Done() <-chan struct{}       { return nil }
func (c *countingContext) Err() error {
	c.checks.Add(1)
	return nil
}
func (c *countingContext) Value(any) any { return nil }

func newCancelAfterChecksContext(threshold int64) *cancelAfterChecksContext {
	return &cancelAfterChecksContext{threshold: threshold, done: make(chan struct{})}
}

func (c *cancelAfterChecksContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *cancelAfterChecksContext) Done() <-chan struct{}       { return c.done }
func (c *cancelAfterChecksContext) Value(any) any               { return nil }

func (c *cancelAfterChecksContext) Err() error {
	if c.checks.Add(1) >= c.threshold {
		c.once.Do(func() { close(c.done) })
	}
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}
