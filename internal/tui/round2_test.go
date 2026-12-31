package tui

import (
	"context"
	"errors"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
	"os"
	"strings"
	"testing"
)

func TestResetRollbackOnce(t *testing.T) {
	p := t.TempDir() + "/c"
	if e := os.WriteFile(p, []byte(`{"step_index":9,"content":"abcd","truncated_fields":["content"]}`), 0600); e != nil {
		t.Fatal(e)
	}
	s, e := transcript.ParseFile(p)
	if e != nil {
		t.Fatal(e)
	}
	m := NewModel(p, s)
	weight := 51
	for cycle := 0; cycle < 2; cycle++ {
		m.reconcileEstimate(0, &weight)
		m.reconcileEstimate(0, &weight)
		if s.TotalEstimated != 51 {
			t.Fatal("reconciliation")
		}
		seq := m.payloadSeq
		m.inspectorCopyRaw = "old"
		for i := 0; i < 2; i++ {
			m.applyWatcherEvent(watcher.UpdateEvent{FullReset: true, HasFullUpdate: true, Err: os.ErrNotExist})
			if s.TotalEstimated != 1 || m.stepByRecordID[0].EstimatedTokens != 1 || m.grid.TotalTokens != 1 || m.inspectorCopyRaw != "" || m.payloadSeq <= seq || m.hasFull || m.fullIndexReady {
				t.Fatal("rollback failed")
			}
		}
	}
}
func TestRound2Transaction(t *testing.T) {
	for _, mode := range []string{"end", "ordinal", "suffix", "middle", "all", "reverse", "duplicate", "offset", "weight", "mixed", "mixedDrop", "mixedBudget", "mixedReplace", "mixedValid", "valid"} {
		t.Run(mode, func(t *testing.T) {
			p := t.TempDir() + "/c"
			line := `{"step_index":1,"content":"abcd"}` + "\n"
			save := func(b string) {
				if e := os.WriteFile(p, []byte(b), 0600); e != nil {
					t.Fatal(e)
				}
			}
			save(line)
			l := transcript.Limits{}
			if mode == "mixedBudget" {
				l.Records = 2
			}
			s, e := transcript.ParseFileContext(context.Background(), p, l)
			if e != nil {
				t.Fatal(e)
			}
			m := NewModel(p, s)
			v, e := transcript.OpenResolver(context.Background(), s, "", transcript.Limits{})
			if e != nil {
				t.Fatal(e)
			}
			defer v.Retire()
			w := watcher.New(watcher.Config{TranscriptPath: p, InitialOffset: s.ParsedBytes, InitialNextID: 1})
			save(strings.Repeat(line, 4))
			ev, ok := w.PollOnce()
			if !ok || len(ev.Appended) != 3 {
				t.Fatal("poll")
			}
			old := s.Steps[0]
			switch mode {
			case "end":
				ev.CommittedEnd--
			case "ordinal":
				ev.NextRecordID--
			case "suffix":
				ev.Appended = ev.Appended[:2]
			case "middle":
				ev.Appended = append(ev.Appended[:1], ev.Appended[2])
			case "all":
				ev.Appended = nil
			case "duplicate":
				ev.Appended[1] = ev.Appended[0]
			case "reverse":
				ev.Appended[0], ev.Appended[1] = ev.Appended[1], ev.Appended[0]
			case "offset":
				ev.Appended[0].Span.Offset++
			case "weight":
				ev.Appended[0].EstimatedTokens++
			case "mixed", "mixedDrop", "mixedReplace", "mixedBudget", "mixedValid":
				ev.HasFullUpdate = true
				ev.FullReset = true
				m.compactEstimates = map[int]int{0: 1}
				m.setEstimate(0, 51)
				m.rebuildGrid()
				m.inspectorCopyRaw = "authority"
				m.inspectorPlainRaw = "authority"
				m.inspectorFromFull = true
				switch mode {
				case "mixed":
					ev.Appended[0].Span.Offset++
				case "mixedDrop":
					ev.Appended = ev.Appended[:2]
				case "mixedReplace":
					if e := os.Rename(p, p+"2"); e != nil {
						t.Fatal(e)
					}
					save(strings.Repeat(line, 4))
				}
			}
			before := s.TotalEstimated
			seq, selected := m.payloadSeq, m.selectedRecordID
			grid := m.grid
			cmd := m.applyWatcherEvent(ev)
			_, e = v.Resolve(context.Background(), old)
			if ev.FullReset && (m.payloadSeq <= seq || m.inspectorCopyRaw != "" || m.inspectorPlainRaw != "" || m.inspectorFromFull) {
				t.Fatal("old authority survived")
			}
			if mode == "mixedValid" && (s.TotalEstimated != 4 || len(m.compactEstimates) != 0) {
				t.Fatal("mixed rollback", s.TotalEstimated)
			}
			if mode == "valid" || mode == "mixedValid" {
				if s.TotalSteps != 4 || !errors.Is(e, transcript.ErrRetired) || s.ParsedBytes != int64(len(line)*4) || len(m.stepByRecordID) != 4 || s.TotalEstimated != 4 {
					t.Fatal("invalid publication", e)
				}
				for i, row := range s.Steps {
					raw, err := transcript.LoadRawPayload(p, row.Span)
					if err != nil || string(raw) != strings.TrimSpace(line) || row.RecordID != i || row.Span.Offset != int64(len(line)*i) {
						t.Fatal("record drift")
					}
				}

				return
			}
			if m.selectedRecordID != selected || cmd == nil || s.TotalSteps != 1 || s.TotalEstimated != before || m.grid != grid || (mode != "mixedReplace" && e != nil) || (mode == "mixedReplace" && !errors.Is(e, transcript.ErrCompactSnapshotChanged)) || len(m.stepByRecordID) != 1 {
				t.Fatalf("steps %d tokens %d reload %v old %v", s.TotalSteps, s.TotalEstimated, cmd != nil, e)
				return
			}
			msg := cmd()
			other, err := transcript.ParseFile(p)
			if err != nil {
				t.Fatal(err)
			}
			second := NewModel(p, other)
			stale, _ := second.Update(msg)
			if stale.(Model).summary != other {
				t.Fatal("foreign reload accepted")
			}
			next, _ := m.Update(msg)
			if next.(Model).summary.TotalSteps != 4 {
				t.Fatal("replay")
			}
		})
	}
}

func TestCompactBoundaryReplay(t *testing.T) {
	for _, mode := range []string{"pending", "later", "shrink"} {
		t.Run(mode, func(t *testing.T) {
			p := t.TempDir() + "/c"
			row := "{\"step_index\":1}\r\n"
			save := func(data string) {
				if err := os.WriteFile(p, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			save(row)
			s, e := transcript.ParseFile(p)
			if e != nil {
				t.Fatal(e)
			}
			m := NewModel(p, s)
			w := watcher.New(watcher.Config{TranscriptPath: p, InitialOffset: s.ParsedBytes, InitialNextID: 1})
			batch := row + " \n" + row + "\r\n"
			save(batch + row[:len(row)-1])
			ev, ok := w.PollOnce()
			if !ok || ev.CommittedEnd != int64(len(batch)) || ev.NextRecordID != 2 || len(ev.Appended) != 1 {
				t.Fatal(ev)
			}
			if mode == "shrink" {
				save(row)
			} else if mode == "later" {
				save(batch + row)
			}
			cmd := m.applyWatcherEvent(ev)
			if mode != "pending" {
				if cmd == nil || s.TotalSteps != 1 {
					t.Fatal("missing recovery")
				}
				next, _ := m.Update(cmd())
				want := 3
				if mode == "shrink" {
					want = 1
				}
				if next.(Model).summary.TotalSteps != want {
					t.Fatal("lost replay")
				}
				return
			}
			if s.TotalSteps != 2 || s.ParsedBytes != int64(len(batch)) || s.Steps[1].Span.Offset != int64(len(row)+2) {
				t.Fatal("blank drift")
			}
			save(batch + row)
			ev, ok = w.PollOnce()
			if !ok || len(ev.Appended) != 1 {
				t.Fatal("pending")
			}
			m.applyWatcherEvent(ev)
			if s.TotalSteps != 3 || s.Steps[2].RecordID != 2 || s.Steps[2].Span.Offset != int64(len(batch)) {
				t.Fatal("completion")
			}
		})
	}
}
