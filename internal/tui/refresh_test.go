package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

const (
	previewRow  = `{"step_index":1,"type":"PLANNER_RESPONSE","content":"tiny","truncated_fields":["content"]}` + "\n"
	completeRow = `{"step_index":1,"type":"PLANNER_RESPONSE","content":"complete payload"}` + "\n"
	localRow    = `{"step_index":1,"type":"PLANNER_RESPONSE","content":"local record"}` + "\n"
)

func refreshFixture(t *testing.T, row string) Model {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	for file, data := range map[string]string{path: row, filepath.Join(dir, "transcript_full.jsonl"): completeRow} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(path, s)
	finishInspector(t, &m, m.triggerPayloadLoad())
	return m
}

func finishInspector(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("no inspector reload scheduled")
	}
	msg := cmd().(PayloadLoadedMsg)
	if msg.Err != nil {
		t.Fatal(msg.Err)
	}
	next, _ := m.Update(msg)
	*m = next.(Model)
}

func TestInspectorAfterRotation(t *testing.T) {
	for _, mode := range []string{"compact", "full", "full+append", "rejected", "deleted", "new-full+append"} {
		t.Run(mode, func(t *testing.T) {
			row := localRow
			if mode == "compact" || mode == "rejected" || mode == "deleted" || mode == "new-full+append" {
				row = previewRow
			}
			m := refreshFixture(t, row)
			w := watcher.New(watcher.ConfigFromSummary(m.summary, m.fullPath))
			first, ok := w.PollOnce()
			if !ok || first.Err != nil {
				t.Fatalf("initial poll: %+v", first)
			}
			if load := m.applyWatcherEvent(first); load != nil {
				finishInspector(t, &m, load)
			}
			want := row
			switch mode {
			case "compact":
				replaceCompact(t, m.transcriptPath, row)
				want = completeRow
			case "rejected":
				replaceCompact(t, m.fullPath, "invalid\n")
			case "deleted":
				if err := os.Remove(m.fullPath); err != nil {
					t.Fatal(err)
				}
			default:
				replaceCompact(t, m.fullPath, completeRow)
				if strings.HasSuffix(mode, "+append") {
					if err := os.WriteFile(m.transcriptPath, []byte(row+`{"step_index":2,"content":"later"}`+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
					if row == previewRow {
						want = completeRow
					}
				}
			}
			ev, ok := w.PollOnce()
			if !ok || !ev.FullReset || (ev.Err != nil) != (mode == "rejected") {
				t.Fatalf("unexpected reset: %+v", ev)
			}
			finishInspector(t, &m, m.applyWatcherEvent(ev))
			if m.selectedRecordID != 0 || m.inspectorCopyRaw != strings.TrimSpace(want) || m.inspectorPlainRaw != m.inspectorCopyRaw || m.inspectorFromFull != (want == completeRow) {
				t.Fatalf("selected %d, got %q (fallback %q), want %q", m.selectedRecordID, m.inspectorCopyRaw, m.inspectorFallback, want)
			}
			if want == completeRow && (!m.hasFull || !m.fullIndexReady || m.summary.TotalEstimated <= 1) {
				t.Fatal("full index or estimate lost")
			}
			if _, changed := w.PollOnce(); changed {
				t.Fatal("unexpected replay")
			}
		})
	}
}

func TestManualRefreshRevokesCompanion(t *testing.T) {
	for _, mode := range []string{"deleted", "paused", "empty", "compact-replaced"} {
		t.Run(mode, func(t *testing.T) {
			m := refreshFixture(t, previewRow)
			if !m.inspectorFromFull || m.summary.TotalEstimated <= 1 {
				t.Fatal("missing initial recovery")
			}
			fullPath := m.fullPath
			m.livePaused = mode == "paused"
			if mode == "empty" {
				if err := os.Truncate(m.fullPath, 0); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(m.fullPath); err != nil {
				t.Fatal(err)
			}
			if mode == "compact-replaced" {
				replaceCompact(t, m.transcriptPath, previewRow)
			}
			next, refresh := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
			next, load := next.Update(refresh())
			m = next.(Model)
			finishInspector(t, &m, load)
			if m.inspectorFromFull || m.inspectorCopyRaw != strings.TrimSpace(previewRow) ||
				m.summary.TotalEstimated != 1 || m.grid.TotalTokens != 1 ||
				(mode != "empty" && m.hasFull) || m.livePaused != (mode == "paused") {
				t.Fatalf("stale refresh: full=%v raw=%q tokens=%d", m.hasFull, m.inspectorCopyRaw, m.summary.TotalEstimated)
			}

			if err := os.WriteFile(fullPath, []byte(completeRow), 0600); err != nil {
				t.Fatal(err)
			}
			next, refresh = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
			next, load = next.Update(refresh())
			m = next.(Model)
			finishInspector(t, &m, load)
			if !m.inspectorFromFull || m.inspectorCopyRaw != strings.TrimSpace(completeRow) ||
				m.summary.TotalEstimated != 4 || m.grid.TotalTokens != 4 || m.livePaused != (mode == "paused") {
				t.Fatal("refresh did not restore repaired companion and estimate")
			}
		})
	}
}

func TestLateManualRefreshIgnored(t *testing.T) {
	m := refreshFixture(t, previewRow)
	key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}
	next, cmd := m.Update(key)
	stale := cmd()
	other := refreshFixture(t, localRow)
	newer, _ := next.Update(key)
	for _, model := range []tea.Model{other, newer} {
		before := model.(Model)
		after, load := model.Update(stale)
		if load != nil || after.(Model).payloadSeq != before.payloadSeq || after.(Model).inspectorCopyRaw != before.inspectorCopyRaw {
			t.Fatal("obsolete manual refresh changed the selection")
		}
	}
}

func TestManualRecoveryReindexesCompanion(t *testing.T) {
	m := refreshFixture(t, previewRow)
	m.liveEnabled, m.livePaused = true, true
	reload := m.beginRecovery()
	next, cmd := m.Update(reload())
	m = next.(Model)
	// A stale compact reply may arrive after the fresh full reply.
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatal("missing companion check after recovery")
	}
	for i := len(batch) - 1; i >= 0; i-- {
		next, load := m.Update(batch[i]())
		m = next.(Model)
		if load != nil {
			finishInspector(t, &m, load)
		}
	}
	if !m.livePaused || m.watcherActive || !m.inspectorFromFull || m.inspectorCopyRaw != strings.TrimSpace(completeRow) {
		t.Fatal("paused recovery lost the companion or resumed live monitoring")
	}
}
