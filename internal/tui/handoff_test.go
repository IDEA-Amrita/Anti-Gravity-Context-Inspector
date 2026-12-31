package tui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

// Use a fresh inode even when the replacement has exactly the same size
// and modification time. Replacing an existing path is atomic on Linux.
func replaceCompact(t *testing.T, path, body string) {
	t.Helper()
	info, e := os.Stat(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path+".next", []byte(body), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Chtimes(path+".next", info.ModTime(), info.ModTime()); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(path+".next", path); e != nil {
		t.Fatal(e)
	}
}

func awaitHandoffEvent(t *testing.T, m *Model) watcher.UpdateEvent {
	t.Helper()
	select {
	case ev, ok := <-m.watcherCh:
		if !ok {
			t.Fatal("watcher exited before first observation")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("watcher missed compact change")
	}
	return watcher.UpdateEvent{}
}

func TestCompactHandoff(t *testing.T) {
	for _, mode := range []string{"same", "larger", "shrink", "rewrite", "unchanged", "append", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			m, parse, row := rejectedReload(t)
			defer func() {
				ch := m.watcherCh
				m.stopWatcher()
				if ch != nil {
					for range ch {
					}
				}
			}()
			path := m.transcriptPath
			prior := m.summary
			done := parse().(reloadResult)
			if done.err != nil {
				t.Fatal(done.err)
			}
			observed := done.summary
			updated := strings.ReplaceAll(row, "abcd", "wxyz")
			data := row + row
			save := func(data string) {
				if e := os.WriteFile(path, []byte(data), 0600); e != nil {
					t.Fatal(e)
				}
			}
			switch mode {
			case "same":
				data = updated + updated
				replaceCompact(t, path, data)
			case "larger":
				data = updated + updated + updated
				replaceCompact(t, path, data)
			case "shrink":
				data = updated
				save(data)
			case "rewrite":
				data = updated + updated
				save(data)
				stamp := observed.CompactObservation().ModTime().Add(2 * time.Hour)
				if e := os.Chtimes(path, stamp, stamp); e != nil {
					t.Fatal(e)
				}
			case "append":
				data += updated
				f, e := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
				if e != nil {
					t.Fatal(e)
				}
				_, err := f.WriteString(updated)
				if e = f.Close(); e != nil || err != nil {
					t.Fatal(e, err)
				}
			case "cancel":
				prior.RetireSelections()
			}
			next, retry := m.Update(done)
			m = next.(Model)
			if mode == "cancel" {
				if retry != nil || m.summary != prior || m.watcherActive {
					t.Fatal("cancelled command published")
				}
				return
			}
			if mode == "unchanged" || mode == "append" {
				if m.summary != observed || !m.watcherActive || m.recovery != nil {
					t.Fatal("valid publication")
				}
				if mode == "append" {
					// Consume the real watcher's first delta. No polling sleeps.
					ev := awaitHandoffEvent(t, &m)
					if ev.Reset || len(ev.Appended) != 1 || ev.Appended[0].RecordID != 2 {
						t.Fatal("append lost", ev)
					}
					m.applyWatcherEvent(ev)
				}
			} else {
				if m.summary != prior || retry == nil || m.watcherActive || m.recovery == nil || m.recovery.attempt != 1 || observed.SelectionContext().Err() == nil || m.summary.TotalEstimated != 1 || m.grid.TotalTokens != 1 || m.selectedRecordID != 0 {
					t.Fatal("incompatible result published")
				}
				if _, again := m.Update(done); again != nil {
					t.Fatal("second recovery")
				}
				a := m.recovery
				replay := a.command(path, 0, transcript.ParseFileContext)()
				next, _ = m.Update(replay)
				m = next.(Model)
				if m.recovery != nil || !m.watcherActive || m.summary == observed || m.summary == prior {
					t.Fatal("no fresh session")
				}
				if _, dup := m.Update(replay); dup != nil || m.startWatcher() != nil {
					t.Fatal("duplicate restart")
				}
			}
			n := strings.Count(data, "step_index")
			if len(m.stepByRecordID) != n || len(m.summary.Steps) != n || m.summary.TotalSteps != n || m.summary.ParsedBytes != int64(len(data)) || m.summary.TotalEstimated != n || m.grid.TotalTokens != n {
				t.Fatal("replay accounting")
			}
			for i, step := range m.summary.Steps {
				raw, e := transcript.LoadRawPayload(path, step.Span)
				if e != nil || step.RecordID != i || step.Span.Offset != int64(i*len(row)) || m.stepByRecordID[i].Span != step.Span || string(raw) != strings.TrimSpace(data[i*len(row):(i+1)*len(row)]) {
					t.Fatal("stale row", i, e)
				}
			}
		})
	}
}

func TestWatcherCursorAcrossStartup(t *testing.T) {
	m, parse, row := rejectedReload(t)
	defer m.stopWatcher()
	result := parse().(reloadResult)
	cfg := watcher.ConfigFromSummary(result.summary, "")
	if err := cfg.CheckHandoff(); err != nil {
		t.Fatal(err)
	}
	file := m.transcriptPath
	changed := strings.ReplaceAll(row+row, "abcd", "wxyz")
	// Publication check has completed. Neither deferred refresh nor live
	// startup may adopt the replacement as the parsed cursor's identity.
	refresh := m.manualRefreshCmd(cfg)
	replaceCompact(t, file, changed)
	assertReplay := func(ev watcher.UpdateEvent) {
		t.Helper()
		if ev.Err != nil || !ev.Reset || ev.ResetSummary == nil || ev.ResetSummary.TotalSteps != 2 {
			t.Fatal("replacement missed", ev.Err)
		}
		info, e := os.Stat(file)
		if e != nil || !os.SameFile(info, ev.ResetSummary.CompactObservation()) {
			t.Fatal("wrong identity", e)
		}
	}
	assertReplay(refresh().(WatcherEventMsg).Event)
	w := watcher.New(cfg)
	ev, ok := w.PollOnce()
	if !ok {
		t.Fatal("silent baseline")
	}
	assertReplay(ev)
	if _, changed := w.PollOnce(); changed {
		t.Fatal("duplicate replay")
	}
	m.stopWatcher()
	m.summary = result.summary
	cmd := m.startWatcher()
	if cmd == nil {
		t.Fatal("live start")
	}
	assertReplay(awaitHandoffEvent(t, &m))
}

func TestHandoffBudgetAndVisibility(t *testing.T) {
	m, cmd, row := rejectedReload(t)
	defer func() { m.stopWatcher() }()
	p := m.transcriptPath
	for i := 0; i <= 3; i++ {
		result := cmd()
		replaceCompact(t, p, row+row)
		next, retry := m.Update(result)
		m = next.(Model)
		if m.watcherActive || m.recovery == nil || m.summary.TotalEstimated != 1 || m.recovery.exhausted != (i == 3) || (retry == nil) != (i == 3) {
			t.Fatal("budget", i)
		}
		for _, width := range []int{80, 120, 160} {
			m.width = width
			m.height = 30
			m.statusMsg = m.recovery.notice() + " | " + strings.Repeat("/some/very/long/path", 30)
			want := "r to retry"
			if i < 3 {
				want = fmt.Sprintf("retry %d/3", i+1)
			}
			rendered := m.View()
			if !strings.Contains(rendered, want) || !strings.Contains(rendered, "Reload failed") {
				t.Fatalf("%d: %q", width, m.renderFooter())
			}
		}
		if i < 3 {
			cmd = m.recovery.command(p, 0, transcript.ParseFileContext)
		}
	}
	if !strings.Contains(m.renderHelpOverlay(), "retry failed reload") {
		t.Fatal("help")
	}
	key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}
	next, manual := m.handleKey(key)
	if manual == nil || next.(Model).recovery.attempt != 0 {
		t.Fatal("manual retry")
	}
	m = next.(Model)
	if _, dup := m.handleKey(key); dup != nil {
		t.Fatal("overlapping retry")
	}
}
