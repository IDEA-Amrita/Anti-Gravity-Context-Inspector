package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func requireConsumer(t testing.TB, b []byte, selected string) {
	t.Helper()
	var wire rawStep
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	var calls []ToolCall
	if len(wire.ToolCalls) > 0 {
		if err := json.Unmarshal(wire.ToolCalls, &calls); err != nil {
			t.Fatal(err)
		}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || len(fields[selected]) == 0 || string(fields[selected]) == "null" || len(wire.TruncatedFields) != 0 {
		t.Fatal("incomplete recovery")
	}
}

func TestReturnedRecord(t *testing.T) {
	valid := map[string]string{"content": `"ok"`, "thinking": `"detail"`, "tool_calls": `[{"name":"f","args":{"a":1,"a":2}},{}]`}
	for selected, value := range valid {
		t.Run(selected, func(t *testing.T) {
			check := func(extra string, want error) {
				t.Helper()
				data := strings.Replace(good, `"content":"ok"`, `"`+selected+`":`+value+extra, 1)
				if value == "" {
					data = strings.Replace(good, `,"content":"ok"`, "", 1)
				}
				r, _ := setupResolver(t, data)
				writeLog(t, r.path, strings.ReplaceAll(preview, "content", selected))
				s, e := ParseFile(r.path)
				if e != nil {
					t.Fatal(e)
				}
				v, e := OpenResolver(context.Background(), s, r.full, Limits{})
				if e != nil {
					t.Fatal(e)
				}
				defer v.Retire()
				v.matches = synthetic
				p, e := v.Resolve(context.Background(), s.Steps[0])

				if want != nil {
					if !errors.Is(e, want) || len(p.Raw) != 0 || p.Status == VerifiedFull {
						t.Fatalf("%s got %v want %v", extra, e, want)
					}
					return
				}
				if e != nil || p.Status != VerifiedFull || !bytes.Equal(p.Raw, bytes.TrimSpace([]byte(data))) {
					t.Fatal(extra, e)
				}
				requireConsumer(t, p.Raw, selected)
				if _, ok := EstimateRecoveredStep(s.Steps[0], p.Raw); !ok {
					t.Fatal("consumer")
				}
			}
			check("", nil)
			original := value
			value = ""
			check("", ErrFullFieldMissing)
			value = "null"
			check("", ErrFullFieldMissing)
			value = original
			check(`,"truncated_fields":["content"]`, ErrFullFieldTruncated)
			for k, v := range valid {
				if k == selected {
					continue
				}
				prefix := `,"` + k + `":`
				check(prefix+v, nil)
				check(prefix+"null", nil)
				check(prefix+v+`,"`+strings.ToUpper(k)+`":`+v, ErrFullFieldType)
				if k == "tool_calls" {
					check(prefix+`"bad"`, ErrFullFieldType)
				}
				for _, bad := range []string{"123", "{}", "[1]", "false"} {
					check(prefix+bad, ErrFullFieldType)
					check(prefix+bad+prefix+v, ErrFullIndexIncomplete)
					check(prefix+v+prefix+bad, ErrFullIndexIncomplete)
				}
			}
			for _, bad := range []string{`[{"args":false}]`, `[{"args":1,"args":{}}]`, `[{"args":{},"args":1}]`, `[{"Name":"x"}]`, `[{"name":"x","name":false}]`, `[{"args":{"value":1e999}}]`} {
				if selected != "tool_calls" {
					check(`,"tool_calls":`+bad, ErrFullFieldType)
				}
			}
			for _, k := range []string{"input_tokens", "cache_read_tokens", "output_tokens", "exit_code", "status", "model", "created_at"} {
				prefix := `,"` + k + `":`
				check(prefix+"null", nil)
				check(prefix+"false", ErrFullFieldType)
				check(prefix+"{}", ErrFullFieldType)
				check(prefix+"[]", ErrFullFieldType)
				check(prefix+"{}", ErrFullFieldType)
				check(prefix+"[]", ErrFullFieldType)
				check(`,"`+strings.ToUpper(k)+`":null`, ErrFullFieldType)
			}
			check(`,"model":"x","status":"ok","created_at":"t","exit_code":0,"input_tokens":1,"cache_read_tokens":2,"output_tokens":3`, nil)
		})
	}
}

func TestReturnedRecordStale(t *testing.T) {
	r, m := setupResolver(t, strings.Replace(good, `"content":"ok"`, `"content":"ok","thinking":123`, 1))
	r.matches = synthetic
	var hook hookErrors
	r.boundary = func(stage string) {
		if stage == "fields" {
			hook.record(writeFileRaw(r.full, good+good))
		}
	}
	p, e := r.Resolve(context.Background(), m)
	hook.check(t)
	assertRejected(t, p, e, ErrFullSnapshotStale)
	if errors.Is(e, ErrFullFieldType) {
		t.Fatal("stale candidate")
	}
}

func FuzzReturnedRecord(f *testing.F) {
	f.Add([]byte(good))
	f.Add([]byte(`{"content":"ok","thinking":123}`))
	f.Add([]byte(`{"content":"ok","tool_calls":[{"args":1,"args":{}}]}`))
	f.Add([]byte(`{"tool_calls":[{"name":"ok","args":{"k":1,"k":2}}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 65536 {
			return
		}
		for _, k := range []string{"content", "thinking", "tool_calls"} {
			if fieldsAvailable(context.Background(), StepMetadata{TruncatedFields: []string{k}}, b) == nil {
				requireConsumer(t, b, k)
			}
		}
	})
}

// A hint never substitutes for a selected row digest, even on a filesystem
// where a writer can restore the stat information after changing the bytes.
func TestSelectedBytesAfterObservation(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	var hook hookErrors
	r.boundary = func(stage string) {
		if stage != "selected" {
			return
		}
		info, e := os.Stat(r.full)
		if e != nil {
			hook.record(e)
			return
		}
		if e = writeFileRaw(r.full, strings.Replace(good, "ok", "NO", 1)); e != nil {
			hook.record(e)
			return
		}
		hook.record(os.Chtimes(r.full, info.ModTime(), info.ModTime()))
	}
	p, e := r.Resolve(context.Background(), m)
	hook.check(t)
	assertRejected(t, p, e, ErrFullSnapshotStale)
}
