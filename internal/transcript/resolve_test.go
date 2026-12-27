package transcript

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

const exactTool = `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[]}` + "\n"

func TestLazyFields(t *testing.T) {
	compact := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","truncated_fields":["content","thinking","tool_calls"]}` + "\n"
	const calls = `[ { "args": {"x":1.00} } ]`
	full := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","content":"FULL_ONLY\n🚀","thinking":"\u263a","tool_calls":` + calls + "}\n"
	r := newSyntheticReaderForFull(t, full, Options{})
	reader, err := newSyntheticCompositeFileReader(context.Background(), writeSyntheticCompact(t, compact), r.fullPath, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"FULL_ONLY\n🚀", "☺", calls} {
		got, err := reader.Resolve(context.Background(), reader.Blocks()[i].Key)
		if err != nil || got.Text != want {
			t.Fatalf("field %d: %q %v", i, got.Text, err)
		}
	}
	results := make(chan error, 12)
	for i := 0; i < 12; i++ {
		go func(index int) {
			got, err := reader.Resolve(context.Background(), reader.Blocks()[index].Key)
			if err == nil && got.Text != []string{"FULL_ONLY\n🚀", "☺", calls}[index] {
				err = errors.New("wrong concurrent payload")
			}
			results <- err
		}(i % 3)
	}
	for i := 0; i < 12; i++ {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestLazyFailures(t *testing.T) {
	for _, tt := range []struct {
		name, full string
		want       error
	}{
		{"missing field", strings.Replace(exactTool, "tool_calls", "other", 1), ErrFullFieldMissing},
		{"still truncated", strings.Replace(exactTool, `"tool_calls":[]`, `"tool_calls":[],"truncated_fields":["tool_calls"]`, 1), ErrFullFieldTruncated},
		{"bad before", "bad\n" + exactTool, ErrFullIndexIncomplete},
		{"bad after", exactTool + "bad\n", ErrFullIndexIncomplete},
		{"wrong type", exactTool + `{"step_index":8,"source":"M","type":"X","content":1}` + "\n", ErrUnsupportedFieldType},
		{"identical late", exactTool + strings.Replace(exactTool, "MODEL", "OTHER", 1) + exactTool, ErrFullMatchAmbiguous},
		{"pending", exactTool + "{", ErrFullIndexIncomplete},
		{"provisional", exactTool + strings.TrimSpace(exactTool), ErrFullIndexIncomplete},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, tt.full, Options{})
			if p, err := r.Resolve(context.Background(), r.Blocks()[0].Key); !errors.Is(err, tt.want) || p.Text != "" {
				t.Fatalf("%q %v want %v", p.Text, err, tt.want)
			}
		})
	}
}

func TestLazySnapshot(t *testing.T) {
	for _, mode := range []string{"append", "truncate", "replace", "fingerprint", "cancel read", "cancel return", "missing", "compact"} {
		t.Run(mode, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, exactTool, Options{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			resolve := func(want error) {
				t.Helper()
				p, err := r.Resolve(ctx, r.Blocks()[0].Key)
				if !errors.Is(err, want) || (want == nil && p.Text != "[]") || (want != nil && p.Text != "") {
					t.Fatalf("%q %v want %v", p.Text, err, want)
				}
			}
			if mode == "missing" {
				r.fullPath += ".absent"
				resolve(ErrFullLogUnavailable)
				return
			}
			resolve(nil)
			switch mode {
			case "cancel read":
				r.beforeFullRead = cancel
				resolve(context.Canceled)
				return
			case "cancel return":
				r.beforeFullReturn = cancel
				resolve(context.Canceled)
				return
			case "compact":
				if err := os.WriteFile(r.compactPath, nil, 0600); err != nil {
					t.Fatal(err)
				}
				resolve(ErrStaleBlockKey)
				return
			case "append":
				if err := os.WriteFile(r.fullPath, []byte(exactTool+exactTool), 0600); err != nil {
					t.Fatal(err)
				}
			case "truncate":
				if err := os.Truncate(r.fullPath, 0); err != nil {
					t.Fatal(err)
				}
			case "replace":
				if err := os.Rename(writeSyntheticCompact(t, exactTool), r.fullPath); err != nil {
					t.Fatal(err)
				}
			case "fingerprint":
				stamp := r.fullIndexSnapshot().info.ModTime()
				if err := os.WriteFile(r.fullPath, []byte(strings.Replace(exactTool, "MODEL", "OTHER", 1)), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(r.fullPath, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			resolve(ErrFullSnapshotStale)
			if mode == "append" {
				resolve(ErrFullMatchAmbiguous)
			} else {
				resolve(ErrFullSnapshotStale)
			}
		})
	}
}

func FuzzSyntheticIdentity(f *testing.F) {
	f.Add([]byte(exactTool))
	f.Fuzz(func(t *testing.T, data []byte) {
		obj, err := parseRecordObject(data)
		if err != nil {
			return
		}
		_, _ = syntheticCompositeProfile{}.fullIdentity(data, obj)
		_ = validateFullFields(data, obj)
	})
}
