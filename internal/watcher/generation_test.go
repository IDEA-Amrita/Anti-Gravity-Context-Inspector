package watcher

import (
	"context"
	"errors"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"os"
	"strings"
	"testing"
)

func TestObservationGeneration(t *testing.T) {
	d := t.TempDir()
	c, f := d+"/transcript.jsonl", d+"/transcript_full.jsonl"
	save := func(path, data string) {
		if e := os.WriteFile(path, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	line := `{"step_index":7}` + string([]byte{13, 10})
	save(c, line)
	s, e := transcript.ParseFile(c)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	old, e := transcript.OpenResolver(ctx, s, f, transcript.Limits{})
	if e != nil {
		t.Fatal(e)
	}
	defer old.Retire()
	m := s.Steps[0]
	w := New(Config{TranscriptPath: c, FullPath: f, InitialOffset: s.ParsedBytes, InitialNextID: 1})
	save(c, line+line[:len(line)-1])
	if _, changed := w.PollOnce(); changed {
		t.Fatal("partial record published")
	}
	save(c, line+line)
	ev, changed := w.PollOnce()
	if !changed || len(ev.Appended) != 1 || ev.Appended[0].RecordID != 1 {
		t.Fatal("compact append failed")
	}
	s.Steps = append(s.Steps, ev.Appended...)
	s.ParsedBytes += int64(len(line))
	if e = s.AdvanceSnapshot(ev.CompactInfo); e != nil {
		t.Fatal(e)
	}
	if _, e = old.Resolve(ctx, m); !errors.Is(e, transcript.ErrRetired) {
		t.Fatal(e)
	}
	next, e := transcript.OpenResolver(ctx, s, f, transcript.Limits{})
	if e != nil {
		t.Fatal(e)
	}
	defer next.Retire()
	if p, e := next.Resolve(ctx, s.Steps[1]); e != nil || string(p.Raw) != line[:len(line)-2] {
		t.Fatal("wrong compact record")
	}
	for i := 1; i <= 2; i++ {
		data := strings.Repeat(line, i)
		save(f, data[:len(data)-1])
		if _, ok := w.PollOnce(); ok {
			t.Fatal("uncommitted delta")
		}
		save(f, data)
		ev, ok := w.PollOnce()
		if !ok || len(ev.FullDeltas) != 1 || ev.FullDeltas[0].RecordID != i-1 {
			t.Fatal("lost full delta")
		}
		s.ObserveFull(ev.FullReset)
	}
	if e = os.Remove(f); e != nil {
		t.Fatal(e)
	}
	if ev, ok := w.PollOnce(); !ok || !ev.FullReset {
		t.Fatal("lost disappearance")
	}
}

func TestRejectedFullBatch(t *testing.T) {
	for _, bad := range []string{strings.Repeat("x", 4<<20) + "x\n", strings.Repeat("x", 4<<20) + "x", "bad\n", "{}\n"} {
		d := t.TempDir()
		c, f := d+"/c", d+"/f"
		line := `{"step_index":7}` + string([]byte{10})
		save := func(path, data string) {
			if e := os.WriteFile(path, []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
		}
		save(c, line)
		save(f, line+bad)
		w := New(Config{TranscriptPath: c, FullPath: f, InitialOffset: int64(len(line)), InitialNextID: 1})
		ev, ok := w.PollOnce()
		if !ok || ev.Err == nil || !ev.FullReset || len(ev.FullDeltas) != 0 || w.fullOffset != 0 || w.fullNextRec != 0 {
			t.Errorf("rejected batch offset=%d err=%v", w.fullOffset, ev.Err)
		}
		save(f+"2", line+line)
		if e := os.Rename(f+"2", f); e != nil {
			t.Fatal(e)
		}
		ev, ok = w.PollOnce()
		if !ok || ev.Err != nil || !ev.FullReset || len(ev.FullDeltas) != 2 || ev.FullDeltas[1].RecordID != 1 {
			t.Error("bad replay")
		}
		if _, ok = w.PollOnce(); ok {
			t.Error("duplicate replay")
		}
	}
}

func TestRejectedCompactOrderingAndRecovery(t *testing.T) {
	d := t.TempDir()
	c, f := d+"/c", d+"/f"
	save := func(path, data string) {
		if e := os.WriteFile(path, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	line := `{"step_index":7}` + string([]byte{10})
	save(c, line)
	w := New(Config{TranscriptPath: c, FullPath: f, InitialOffset: int64(len(line)), InitialNextID: 1})
	save(c, line+line+"bad\n")
	if ev, ok := w.PollOnce(); !ok || ev.Err == nil || len(ev.Appended) > 0 || w.offset != int64(len(line)) || w.nextRecordID != 1 {
		t.Fatal("compact rollback")
	}
	save(c, line+line+line)
	ev, ok := w.PollOnce()
	if !ok || len(ev.Appended) != 2 || ev.Appended[0].RecordID != 1 || ev.Appended[1].RecordID != 2 {
		t.Fatal("bad retry")
	}
	save(f, line)
	if ev, ok := w.PollOnce(); !ok || len(ev.FullDeltas) != 1 {
		t.Fatal("arrival")
	}
	if e := os.Remove(f); e != nil {
		t.Fatal(e)
	}
	if ev, ok := w.PollOnce(); !ok || !ev.FullReset || len(ev.FullDeltas) != 0 {
		t.Fatal("disappearance")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ev, ok := w.poll(ctx); !ok || !errors.Is(ev.Err, context.Canceled) {
		t.Fatal(ev.Err)
	}
}

func TestFullRejectAndRepairInPlace(t *testing.T) {
	p := t.TempDir() + "/transcript.jsonl"
	f := p + ".full"
	save := func(path, data string) {
		if e := os.WriteFile(path, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	line := `{"step_index":2}` + "\n"
	save(p, line)
	save(f, line+"broken\n"+line)
	w := New(Config{TranscriptPath: p, FullPath: f, InitialOffset: int64(len(line)), InitialNextID: 1})
	ev, ok := w.PollOnce()
	if !ok || !errors.Is(ev.Err, transcript.ErrMalformedRecord) || len(ev.FullDeltas) != 0 {
		t.Fatal("failure hidden")
	}
	if _, ok = w.PollOnce(); ok {
		t.Fatal("reprocessed unchanged invalid generation")
	}
	save(f, line+line+line)
	ev, ok = w.PollOnce()
	if !ok || !ev.FullReset || ev.Err != nil || len(ev.FullDeltas) != 3 {
		t.Fatal("failed replay")
	}
	for i, span := range ev.FullDeltas {
		if span.RecordID != i || span.Span.Offset != int64(i*len(line)) {
			t.Fatal(i)
		}
	}
	if e := os.Remove(f); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(f, 0700); e != nil {
		t.Fatal(e)
	}
	if ev, ok = w.PollOnce(); !ok || !ev.FullReset || ev.Err == nil {
		t.Fatal("missing filesystem failure")
	}
}
