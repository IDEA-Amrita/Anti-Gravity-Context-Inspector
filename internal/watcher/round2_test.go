package watcher

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

type breakHeader struct {
	context.Context
	calls  int
	cancel context.CancelFunc
}

func (b *breakHeader) Err() error {
	b.calls++
	if b.calls == 2 {
		b.cancel()
	}
	return b.Context.Err()
}
func TestRound2Watch(t *testing.T) {
	line := `{"step_index":1}` + "\n"
	for _, mode := range []string{"growth", "cancel", "alias"} {
		t.Run(mode, func(t *testing.T) {
			d := t.TempDir()
			f := d + "/f"
			p := d + "/c"
			save := func(path, data string) {
				if e := os.WriteFile(path, []byte(data), 0600); e != nil {
					t.Fatal(e)
				}
			}
			save(p, line)
			save(f, line+line)
			w := New(Config{TranscriptPath: p, FullPath: f, InitialOffset: int64(len(line)), InitialNextID: 1})
			if mode == "cancel" {
				ctx, c := context.WithCancel(context.Background())
				defer c()
				var e error
				w.pollFullTranscript(&breakHeader{ctx, 0, c}, &e)
				if !errors.Is(e, context.Canceled) || w.rejected != nil {
					t.Error(e)
				}
				if ev, ok := w.PollOnce(); !ok || len(ev.FullDeltas) != 2 {
					t.Error("retry failed")
				}
				return
			}
			if mode == "growth" {
				w.PollOnce()
				save(f, line+"\v"+line)
				if e := os.Chtimes(f, time.Unix(6000, 0), time.Unix(6000, 0)); e != nil {
					t.Fatal(e)
				}
			} else {
				save(f, `{"STEP_INDEX":3}`+"\n")
			}
			ev, ok := w.PollOnce()
			if !ok || !ev.FullReset || ev.Err == nil || len(ev.FullDeltas) != 0 || w.fullOffset != 0 {
				t.Error("bad batch", ok, ev.Err, w.fullOffset)
			}
		})
	}
}

type checkpointContext struct {
	context.Context
	action func() error
}

func (c *checkpointContext) Err() error {
	if c.action != nil {
		action := c.action
		c.action = nil
		return action()
	}
	return c.Context.Err()
}

func TestFullPrefixReplay(t *testing.T) {
	p := t.TempDir() + "/full"
	save := func(data string) {
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	one := "{\"step_index\":1}\n"
	two := "{\"step_index\":2}\n"
	w := New(Config{FullPath: p})
	poll := func(data string, reset bool, first, count int) {
		t.Helper()
		save(data)
		var err error
		rows, r := w.pollFullTranscript(context.Background(), &err)
		if err != nil || r != reset || len(rows) != count || w.fullOffset != int64(len(data)) {
			t.Fatal(err, r, len(rows), w.fullOffset)
		}
		for i, row := range rows {
			if row.RecordID != first+i || row.Span.Offset != int64((first+i)*len(one)) {
				t.Fatal(row)
			}
		}
	}
	poll(one, false, 0, 1)
	poll(one+two, false, 1, 1)
	poll(two+one+two, true, 0, 3)
	poll(one, true, 0, 1)
	poll(one+two, false, 1, 1)
	save(one + two + one)
	var err error
	ctx := &checkpointContext{context.Background(), func() error { save(one + two + one + two); return nil }}
	if rows, reset := w.pollFullTranscript(ctx, &err); !reset || err == nil || len(rows) != 0 || w.fullOffset != 0 {
		t.Fatal(err, reset, rows)
	}
	rows, _ := w.pollFullTranscript(context.Background(), new(error))
	if len(rows) != 4 || rows[3].RecordID != 3 {
		t.Fatal(rows)
	}
}
func TestDeadlineRetry(t *testing.T) {
	p := t.TempDir() + "/full"
	if err := os.WriteFile(p, []byte("{\"step_index\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w := New(Config{FullPath: p})
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	var failure error
	w.pollFullTranscript(ctx, &failure)
	if !errors.Is(failure, context.DeadlineExceeded) || w.rejected != nil {
		t.Fatal(failure)
	}
	rows, _ := w.pollFullTranscript(context.Background(), new(error))
	if len(rows) != 1 {
		t.Fatal(rows)
	}
}
