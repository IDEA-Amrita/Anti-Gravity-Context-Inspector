package transcript

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func appendReviewRecord(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(data)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
}

func TestCorrectiveCompact(t *testing.T) {
	for _, mode := range []string{"append", "rewrite", "replacement", "truncate", "tail", "during"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			r := newSyntheticReaderForFull(t, exactTool, Options{})
			path := r.compactPath
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "tail" {
				path = writeSyntheticCompact(t, strings.TrimSpace(string(data)))
				r, err = newSyntheticCompositeFileReader(ctx, path, r.fullPath, Options{})
				if err != nil {
					t.Fatal(err)
				}
			}
			blocks := r.Blocks()
			key := blocks[0].Key
			mutate := func() {
				if err := os.WriteFile(path, []byte(strings.Replace(string(data), "MODEL", "OTHER", 1)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "append":
				appendReviewRecord(t, path, strings.Replace(exactTool, "MODEL", "OTHER", 1))
			case "rewrite":
				mutate()
			case "replacement":
				if err := os.Rename(writeSyntheticCompact(t, string(data)), path); err != nil {
					t.Fatal(err)
				}
			case "truncate":
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
			case "tail":
				appendReviewRecord(t, path, "x\n")
			case "during":
				r.beforeFullReturn = mutate
			}
			got, err := r.Resolve(ctx, key)
			preview, pe := r.Preview(ctx, key)
			if mode == "append" {
				if err != nil || pe != nil || got.Text != "[]" || preview.Text != "[]" || !reflect.DeepEqual(blocks, r.Blocks()) {
					t.Fatalf("resolve %q %v preview %q %v blocks %v", got.Text, err, preview.Text, pe, r.Blocks())
				}
			} else if !errors.Is(err, ErrStaleBlockKey) || !errors.Is(pe, ErrStaleBlockKey) || got.Text != "" {
				t.Fatalf("resolve %q %v preview %v", got.Text, err, pe)
			}
		})
	}
}

func TestCorrectiveFieldSnapshot(t *testing.T) {
	for _, full := range []string{strings.Replace(exactTool, "tool_calls", "other", 1), strings.Replace(exactTool, `"tool_calls":[]`, `"tool_calls":[],"truncated_fields":["tool_calls"]`, 1), exactTool} {
		r := newSyntheticReaderForFull(t, full, Options{})
		info, statErr := os.Stat(r.fullPath)
		if statErr != nil {
			t.Fatal(statErr)
		}
		r.beforeFullRead = func() { appendReviewRecord(t, r.fullPath, exactTool) }
		_, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
		if !errors.Is(err, ErrFullSnapshotStale) {
			t.Errorf("first %v", err)
		}
		state := r.fullIndexSnapshot()
		if state == nil || !errors.Is(state.err, ErrFullSnapshotStale) {
			t.Error("generation still usable")
		}
		r.beforeFullRead = nil
		if err := os.Truncate(r.fullPath, int64(len(full))); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(r.fullPath, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Resolve(context.Background(), r.Blocks()[0].Key); !errors.Is(err, ErrFullSnapshotStale) {
			t.Errorf("retry %v", err)
		}
	}
}

func TestCorrectiveNonregularFull(t *testing.T) {
	for _, cached := range []bool{false, true} {
		r := newSyntheticReaderForFull(t, exactTool, Options{})
		key := r.Blocks()[0].Key
		want := ErrFullLogUnavailable
		if cached {
			if _, err := r.Resolve(context.Background(), key); err != nil {
				t.Fatal(err)
			}
			want = ErrFullSnapshotStale
		}
		if err := os.Rename(r.fullPath, r.fullPath+".original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(r.fullPath, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Resolve(context.Background(), key); !errors.Is(err, want) {
			t.Fatalf("cached=%v got %v want %v", cached, err, want)
		}
	}
}
