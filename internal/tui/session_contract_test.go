package tui

import (
	"context"
	"errors"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/session"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
	"os"
	"path/filepath"
	"testing"
)

func TestSessionSwitchRejectsPreviousRecordZero(t *testing.T) {
	m := NewPickerModel(Options{})
	var old PayloadLoadedMsg
	for _, dir := range []string{"E01-basic", "E03-large"} {
		path := filepath.Join("..", "..", "evidence", dir, "transcript.jsonl")
		summary, err := transcript.ParseFile(path)
		if err != nil {
			t.Fatal("fixture parse failed")
		}
		next, _ := m.Update(SessionOpenedMsg{Info: session.SessionInfo{TranscriptPath: path}, Summary: summary})
		m = next.(Model)
		if m.selectedRecordID != 0 || m.summary != summary {
			t.Fatal("wrong session selection")
		}
		if dir == "E01-basic" {
			old = PayloadLoadedMsg{Seq: m.payloadSeq, RecordID: 0, Raw: "old"}
		}
	}
	next, _ := m.Update(old)
	if next.(Model).inspectorCopyRaw != "" || !next.(Model).inspectorLoading {
		t.Fatal("old session result accepted")
	}
}

func TestRejectedAppendReloadsExactlyOnce(t *testing.T) {
	for _, mode := range []string{"swap", "shrink", "forge", "prefix", "success"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			line := `{"step_index":7,"type":"USER_INPUT","content":"one"}` + "\n"
			other := `{"step_index":7,"type":"USER_INPUT","content":"two"}` + "\n"
			save := func(p, data string) {
				if e := os.WriteFile(p, []byte(data), 0600); e != nil {
					t.Fatal(e)
				}
			}
			save(path, line)
			s, e := transcript.ParseFile(path)
			if e != nil {
				t.Fatal(e)
			}
			m := NewModel(path, s)
			r, e := transcript.OpenResolver(context.Background(), s, "", transcript.Limits{})
			if e != nil {
				t.Fatal(e)
			}
			defer r.Retire()
			old := s.Steps[0]
			w := watcher.New(watcher.Config{TranscriptPath: path, InitialOffset: s.ParsedBytes, InitialNextID: 1})
			if mode == "prefix" {
				save(path, other+other)
			} else {
				save(path, line+other)
			}
			ev, ok := w.PollOnce()
			if !ok || len(ev.Appended) != 1 {
				t.Fatal("append")
			}
			want := 2
			switch mode {
			case "swap":
				save(path+"2", other+line)
				if e = os.Rename(path+"2", path); e != nil {
					t.Fatal(e)
				}
			case "shrink":
				save(path, other)
				want = 1
			case "forge":
				ev.Appended[0].Source = "bad"
			}
			total := s.TotalEstimated
			cmd := m.applyWatcherEvent(ev)
			if mode != "success" {
				if cmd == nil || s.TotalSteps != 1 || len(m.stepByRecordID) != 1 || s.TotalEstimated != total || len(s.Steps) != 1 {
					t.Fatal("partial publication")
				}
				next, _ := m.Update(cmd())
				m = next.(Model)
			}
			if m.summary.TotalSteps != want || len(m.summary.Steps) != want || len(m.stepByRecordID) != want {
				t.Fatal("incorrect replay")
			}
			if _, e = r.Resolve(context.Background(), old); !errors.Is(e, transcript.ErrRetired) {
				t.Fatal(e)
			}
			for i, row := range m.summary.Steps {
				if row.RecordID != i || m.stepByRecordID[i].Span != row.Span {
					t.Fatal("selection drift")
				}
			}
		})
	}
}
