package transcript

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseRecordObjectNestingErrorIsDistinguishable(t *testing.T) {
	value := strings.Repeat("[", maxJSONNestingDepth) + "0" + strings.Repeat("]", maxJSONNestingDepth)
	_, err := parseRecordObject([]byte(`{"tool_calls":` + value + `}`))
	if !errors.Is(err, ErrJSONNestingLimit) {
		t.Fatalf("parse error = %v, want %v", err, ErrJSONNestingLimit)
	}
}

func FuzzStreamJSONLRange(f *testing.F) {
	f.Add([]byte("one\r\ntwo\nthree"), int64(17))
	f.Add([]byte("\n{}\n"), int64(0))
	f.Fuzz(func(t *testing.T, data []byte, base int64) {
		if len(data) > 4096 || base < 0 || base > 1<<40 {
			return
		}
		lastOffset := base - 1
		err := streamJSONLRange(context.Background(), bytes.NewReader(data), base, 4096, ErrFullRecordTooLarge, "fuzz transcript", func(frame framedRecord) error {
			if frame.offset < base || frame.offset <= lastOffset {
				t.Fatalf("nonmonotonic frame offset %d after %d with base %d", frame.offset, lastOffset, base)
			}
			if frame.offset > base+int64(len(data)) {
				t.Fatalf("frame offset %d outside %d-byte input at base %d", frame.offset, len(data), base)
			}
			lastOffset = frame.offset
			return nil
		})
		if err != nil && !errors.Is(err, ErrFullRecordTooLarge) {
			t.Fatalf("unexpected framing error: %v", err)
		}
	})
}

func FuzzParseRecordObject(f *testing.F) {
	f.Add([]byte(`{"step_index":1,"source":"MODEL","type":"A","content":"ok"}`))
	f.Add([]byte(`{"tool_calls":[{"dup":1,"dup":2}]}`))
	f.Add([]byte(`{"content":"\uD83D\uDE80"}`))
	f.Add([]byte{0xff, '{', '}'})
	f.Fuzz(func(t *testing.T, data []byte) {
		obj, err := parseRecordObject(data)
		if err != nil {
			return
		}
		for name, span := range obj {
			if name == "" && len(data) == 0 {
				t.Fatal("empty input produced an object")
			}
			if span.start < 0 || span.start > span.end || span.end > len(data) {
				t.Fatalf("invalid span for %q: %+v in %d bytes", name, span, len(data))
			}
		}
	})
}
