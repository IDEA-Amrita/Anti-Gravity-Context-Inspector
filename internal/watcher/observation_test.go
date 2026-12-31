package watcher

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

func TestPublicationWindow(t *testing.T) {
	for _, phase := range []string{"before", "after", "delivered", "replace", "shrink", "tail"} {
		t.Run(phase, func(t *testing.T) {
			path := t.TempDir() + "/full"
			row := func(step byte) string { return `{"step_index":` + string(step) + "}" + string(byte(10)) }
			one, two, three := row('1'), row('2'), row('3')
			save := func(data string) {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			w := New(Config{FullPath: path})
			var err error
			ctx := context.Background()
			save(one)
			first, _ := w.pollFullTranscript(ctx, &err)
			if err != nil || len(first) != 1 {
				t.Fatal(err)
			}
			if phase == "tail" {
				save(one + two[:5])
				if d, reset := w.pollFullTranscript(ctx, &err); len(d) != 0 || reset || err != nil {
					t.Fatal("pending", err)
				}
			}
			save(one + two)
			mutate := func() { save(three + two + one) }
			rows, reset := w.observeFull(ctx, &err, func(f *os.File, p string, info os.FileInfo) error {
				if phase == "before" {
					mutate()
				}
				e := validateObservation(f, p, info)
				if phase == "after" {
					mutate()
				}
				return e
			})
			if phase == "before" {
				if !reset || len(rows) != 0 || !errors.Is(err, transcript.ErrFullSnapshotStale) || w.fullOffset != 0 {
					t.Fatal("unpublished range", err)
				}
				err = nil
			} else {
				if err != nil || reset || len(rows) != 1 || rows[0].RecordID != 1 || rows[0].StepIndex != 2 || rows[0].Span.Offset != int64(len(one)) {
					t.Fatal("bad suffix", rows, err)
				}
			}
			switch phase {
			case "delivered":
				mutate()
			case "replace":
				if e := os.Rename(path, path+".old"); e != nil {
					t.Fatal(e)
				}
				mutate()
			case "shrink":
				save(three)
			case "tail":
				return
			}
			replay, reset := w.pollFullTranscript(ctx, &err)
			count := 3
			if phase == "shrink" {
				count = 1
			}
			if err != nil || len(replay) != count || replay[0].StepIndex != 3 || (!reset && phase != "before") {
				t.Fatal("replay", err, replay, reset)
			}
			for i, r := range replay {
				if r.RecordID != i || r.Span.Offset != int64(i*len(one)) {
					t.Fatal("offset drift")
				}
			}
			if d, reset := w.pollFullTranscript(ctx, &err); len(d) != 0 || reset || err != nil {
				t.Fatal("duplicate delta")
			}
		})
	}
}
