package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestRound2Schema(t *testing.T) {
	for _, v := range []struct{ key, data string }{
		{"content", `"content":"ok","Truncated_Fields":["content"]`},
		{"content", `"content":"ok","truncated_fields":[],"TRUNCATED_FIELDS":["content"]`},
		{"content", `"Content":"ok"`},
		{"thinking", `"Thinking":"ok"`},
		{"tool_calls", `"Tool_Calls":[]`},
		{"tool_calls", `"tool_calls":[{"Name":"alias"}]`},
		{"tool_calls", `"tool_calls":[{"args":{},"args":123}]`},
		{"tool_calls", `"tool_calls":[{"name":"n","name":"m"}]`},
		{"tool_calls", `"tool_calls":[{"name":"n","name":"n"}]`},
		{"tool_calls", `"tool_calls":[{"name":"n","Name":"n"}]`},
		{"tool_calls", `"tool_calls":[{"args":null}]`},
		{"tool_calls", `"tool_calls":[{"args":{"v":1e999}}]`},
		{"tool_calls", `"tool_calls":[{"Name":12,"Args":false}]`},
		{"tool_calls", `"tool_calls":[{"args":123,"args":{}}]`},
	} {
		r, _ := setupResolver(t, strings.Replace(good, `"content":"ok"`, v.data, 1))
		writeLog(t, r.path, strings.ReplaceAll(preview, "content", v.key))
		s, e := ParseFile(r.path)
		if e != nil {
			t.Fatal(e)
		}
		next, e := OpenResolver(context.Background(), s, r.full, Limits{})
		if e != nil {
			t.Fatal(e)
		}
		next.matches = synthetic
		p, e := next.Resolve(context.Background(), s.Steps[0])
		if e == nil || len(p.Raw) != 0 || p.Status == VerifiedFull {
			t.Error("invalid authority", v.key)
		}
		var hook hookErrors
		next.boundary = func(stage string) {
			if stage == "fields" {
				hook.record(writeFileRaw(r.full, good+good))
			}
		}
		p, e = next.Resolve(context.Background(), s.Steps[0])
		hook.check(t)
		assertRejected(t, p, e, ErrFullSnapshotStale)
		if errors.Is(e, ErrFullFieldType) || errors.Is(e, ErrUnsupportedSelectionField) {
			t.Fatal(e)
		}
		next.Retire()
	}
}

func TestRound2Header(t *testing.T) {
	for _, line := range []string{good, strings.Replace(good, "step_index", "STEP_INDEX", 1), strings.Replace(good, "step_index", "Step_Index", 1), strings.Replace(good, "{", `{"STEP_INDEX":9,`, 1), strings.Replace(good, ":7", ":null", 1), strings.Replace(good, ":7", ":7.3", 1), strings.Replace(good, "source", "absent", 1), strings.Replace(good, `"M"`, "false", 1), strings.Replace(good, `"T"`, "null", 1), strings.Replace(good, "{", `{"step_index":2,`, 1)} {
		_, e := HeaderStep(context.Background(), []byte(line))
		if (e == nil) != (line == good || strings.Contains(line, "absent")) {
			t.Fatal(e)
		}
	}
}

func TestAuthorityDecoderAgreement(t *testing.T) {
	for _, calls := range []string{`[ { "name": "x", "args":{"key":1.00,"key":2,"nested":{"name":123}} } ]`, `[{},{"args":{}}]`, `[]`} {
		data := strings.Replace(good, `"content":"ok"`, `"tool_calls":`+calls, 1)
		r, _ := setupResolver(t, data)
		writeLog(t, r.path, strings.ReplaceAll(preview, "content", "tool_calls"))
		s, e := ParseFile(r.path)
		if e != nil {
			t.Fatal(e)
		}
		v, e := OpenResolver(context.Background(), s, r.full, Limits{})
		if e != nil {
			t.Fatal(e)
		}
		v.matches = synthetic
		p, e := v.Resolve(context.Background(), s.Steps[0])
		var typed struct {
			Calls []ToolCall `json:"tool_calls"`
		}
		if e != nil || p.Status != VerifiedFull || !bytes.Equal(p.Raw, bytes.TrimSpace([]byte(data))) || json.Unmarshal(p.Raw, &typed) != nil || typed.Calls == nil {
			t.Fatal("wire representation", e)
		}
		if _, ok := EstimateRecoveredStep(s.Steps[0], p.Raw); !ok {
			t.Fatal("decoder mismatch")
		}
		v.Retire()
	}
}
func FuzzSelectedCalls(f *testing.F) {
	f.Add([]byte(`[{"args":{"x":1}}]`))
	f.Add([]byte(`[{"args":12,"args":{}}]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 65536 {
			return
		}
		if validateCalls(context.Background(), b) == nil {
			var typed []ToolCall
			if json.Unmarshal(b, &typed) != nil || typed == nil {
				t.Fatal("typed decoder disagrees")
			}
		}
	})
}
