package transcript

import (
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
