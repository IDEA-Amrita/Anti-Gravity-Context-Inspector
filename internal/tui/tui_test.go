package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/session"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

func TestEmptySessionAndNarrowTerminal(t *testing.T) {
	m := NewModel("empty.jsonl", &transcript.SessionSummary{
		FilePath:         "empty.jsonl",
		TokensByCategory: make(map[transcript.Category]int),
	})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 30, Height: 12})
	nm := next.(Model)
	view := nm.View()
	if !strings.Contains(view, "TOKEN MATRIX") || !strings.Contains(view, "PAYLOAD") || !strings.Contains(view, "INSPECTOR") {
		t.Fatalf("expected both panes in narrow view, got:\n%s", view)
	}
	if !strings.Contains(view, "(empty") || !strings.Contains(view, "session)") {
		t.Fatalf("expected empty session indicator, got:\n%s", view)
	}
}

func TestNavigationSyncAndAggregatedCell(t *testing.T) {
	path := filepath.Join("..", "..", "evidence", "E03-large", "transcript.jsonl")
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	m := NewModel(path, summary)
	// Set wide resolution so multiple small steps pack into an aggregated cell.
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = next.(Model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'-'}})
	m = next.(Model)

	// Navigate right and down.
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	m = next.(Model)
	if cmd != nil {
		msg := cmd()
		next, _ = m.Update(msg)
		m = next.(Model)
	}

	// Find an aggregated cell if present, or test Enter on any cell.
	for r := 0; r < m.grid.Rows; r++ {
		foundAgg := false
		for c := 0; c < m.grid.Cols; c++ {
			cell, ok := m.grid.CellAt(r, c)
			if ok && cell.IsAggregated() {
				m.cursorRow = r
				m.cursorCol = c
				m.selectedRecordID = cell.PrimaryRecordID
				firstID := m.selectedRecordID
				next, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
				m = next.(Model)
				if m.selectedRecordID == firstID {
					t.Errorf("expected Enter to cycle aggregated cell record, stayed on %d", firstID)
				}
				if cmd != nil {
					next, _ = m.Update(cmd())
					m = next.(Model)
				}
				foundAgg = true
				break
			}
		}
		if foundAgg {
			break
		}
	}
}

func TestStaleAsyncPayloadIgnored(t *testing.T) {
	path := filepath.Join("..", "..", "evidence", "E01-basic", "transcript.jsonl")
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m := NewModel(path, summary)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = next.(Model)

	// Trigger load for record 0 -> payloadSeq becomes 1.
	_ = m.triggerPayloadLoad()
	staleSeq := m.payloadSeq

	// Advance selection -> payloadSeq becomes 2.
	m.selectedRecordID = summary.Steps[1].RecordID
	_ = m.triggerPayloadLoad()

	// Deliver stale response from seq 1.
	next, _ = m.Update(PayloadLoadedMsg{
		Seq:          staleSeq,
		RecordID:     summary.Steps[0].RecordID,
		SanitizedRaw: "STALE_DATA_SHOULD_NOT_APPEAR",
	})
	m = next.(Model)

	if strings.Contains(strings.Join(m.inspectorRawLines, "\n"), "STALE_DATA") {
		t.Fatal("stale async payload overwrote inspector")
	}
	if !m.inspectorLoading {
		t.Fatal("expected inspectorLoading to remain true while waiting for current seq")
	}
}

func TestSearchFilterResizeAndResolutionPreservesSelection(t *testing.T) {
	path := filepath.Join("..", "..", "evidence", "E03-large", "transcript.jsonl")
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m := NewModel(path, summary)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = next.(Model)

	// Search for "write_file".
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = next.(Model)
	for _, r := range "write_file" {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(Model)
	}
	next, search := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	next, _ = m.Update(search())
	m = next.(Model)

	if len(m.searchMatches) == 0 {
		t.Fatal("expected search matches for write_file")
	}
	selectedBefore := m.selectedRecordID

	// Next match with 'n', then previous with 'N' returns to same record.
	if len(m.searchMatches) > 1 {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
		m = next.(Model)
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'N'}})
		m = next.(Model)
		if m.selectedRecordID != selectedBefore {
			t.Errorf("n/N roundtrip changed record: %d -> %d", selectedBefore, m.selectedRecordID)
		}
	}

	// Resize terminal and verify selectedRecordID is preserved.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = next.(Model)
	if m.selectedRecordID != selectedBefore {
		t.Errorf("resize lost selectedRecordID: got %d, want %d", m.selectedRecordID, selectedBefore)
	}

	// Change resolution (+/-) and verify selectedRecordID is preserved.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	m = next.(Model)
	if m.selectedRecordID != selectedBefore {
		t.Errorf("resolution change lost selectedRecordID: got %d, want %d", m.selectedRecordID, selectedBefore)
	}

	// Cycle filter ('f') and verify help overlay ('?').
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = next.(Model)
	if m.filterCategory == "" {
		t.Error("expected filterCategory to advance on 'f'")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	m = next.(Model)
	if !strings.Contains(m.View(), "Keyboard Shortcuts") {
		t.Error("expected help overlay on '?'")
	}
}

func TestMissingFullTranscriptFallbackAndLargePayloadCap(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "transcript.jsonl")
	huge := strings.Repeat("X", 90*1024)
	line := fmt.Sprintf("{\"step_index\":0,\"type\":\"GENERIC\",\"content\":%q,\"truncated_fields\":[\"content\"]}\n", huge)
	if err := os.WriteFile(p, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}

	summary, err := transcript.ParseFile(p)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(p, summary)
	cmd := m.Init()
	// Execute batch/init load.
	if cmd != nil {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					next, _ := m.Update(sub())
					m = next.(Model)
				}
			}
		} else {
			next, _ := m.Update(msg)
			m = next.(Model)
		}
	}

	if m.inspectorFallback == "" {
		t.Error("expected fallback reason when transcript_full.jsonl is missing")
	}
	if !m.inspectorDisplayTruncated {
		t.Error("expected display truncation cap for >64KiB payload")
	}
}

func TestLiveUpdatePreservesSelectionAndFollowMode(t *testing.T) {
	path := filepath.Join("..", "..", "evidence", "E01-basic", "transcript.jsonl")
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m := NewModelWithOptions(path, summary, Options{Live: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = next.(Model)

	// Select step 0 (RecordID 0), then receive a live append without followLatest.
	m.selectedRecordID = 0
	m.applyWatcherEvent(watcher.UpdateEvent{
		At: time.Now(),
		Appended: []transcript.StepMetadata{
			{RecordID: 6, StepIndex: 6, Category: transcript.CategoryResponse, EstimatedTokens: 50},
		},
	})
	if m.selectedRecordID != 0 {
		t.Fatalf("expected selectedRecordID=0 preserved, got %d", m.selectedRecordID)
	}
	if m.newRecordsCount != 1 || m.summary.TotalSteps != 7 {
		t.Fatalf("expected newRecordsCount=1 and TotalSteps=7, got %d and %d", m.newRecordsCount, m.summary.TotalSteps)
	}

	// Enable follow-latest ('F') and receive another append -> selection jumps to newest.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'F'}})
	m = next.(Model)
	m.applyWatcherEvent(watcher.UpdateEvent{
		At: time.Now(),
		Appended: []transcript.StepMetadata{
			{RecordID: 7, StepIndex: 7, Category: transcript.CategoryToolCall, EstimatedTokens: 80},
		},
	})
	if m.selectedRecordID != 7 {
		t.Fatalf("expected follow-latest to jump to RecordID=7, got %d", m.selectedRecordID)
	}
}

func TestSessionPickerNavigationAndFilter(t *testing.T) {
	m := NewPickerModel(Options{})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m = next.(Model)

	next, _ = m.Update(SessionsLoadedMsg{
		Sessions: []session.SessionInfo{
			{ID: "alpha-session", SizeBytes: 1024, HasFull: true, ModTime: time.Now()},
			{ID: "beta-session", SizeBytes: 512, HasFull: false, ModTime: time.Now().Add(-time.Minute)},
		},
	})
	m = next.(Model)

	view := m.View()
	if !strings.Contains(view, "alpha-session") || !strings.Contains(view, "beta-session") {
		t.Fatalf("expected both sessions in picker view:\n%s", view)
	}

	// Filter for "beta".
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = next.(Model)
	for _, r := range "beta" {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(Model)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if len(m.filteredSessions) != 1 || m.filteredSessions[0].ID != "beta-session" {
		t.Fatalf("expected filteredSessions=[beta-session], got %+v", m.filteredSessions)
	}
}

func TestSanitizeAndInspectorToggles(t *testing.T) {
	dirty := "hello\x1b[31mRED\x1b[0m\x1b]0;evil-title\x07\x00world\n\tok"
	clean := SanitizeTerminalText(dirty)
	if strings.Contains(clean, "\x1b") || strings.Contains(clean, "\x00") {
		t.Fatalf("expected control sequences stripped, got %q", clean)
	}
	if clean != "helloREDworld\n\tok" {
		t.Fatalf("unexpected sanitized output: %q", clean)
	}

	path := filepath.Join("..", "..", "evidence", "E01-basic", "transcript.jsonl")
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m := NewModelWithOptions(path, summary, Options{ASCII: true})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = next.(Model)
	if !strings.Contains(m.View(), "U:user") {
		t.Fatalf("expected ASCII legend in ASCII mode")
	}

	// Load initial payload, then toggle word-wrap ('w') and raw JSON ('J').
	m.inspectorPlainRaw = "{\"a\":1,\"b\":\"long text\"}"
	m.inspectorRawLines = formatPayloadLines(m.inspectorPlainRaw, false)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	m = next.(Model)
	if !m.wordWrap || !strings.Contains(m.View(), "[WRAP]") {
		t.Fatalf("expected [WRAP] badge after 'w'")
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'J'}})
	m = next.(Model)
	if !m.rawJSONMode || !strings.Contains(m.View(), "[RAW]") {
		t.Fatalf("expected [RAW] badge after 'J'")
	}
}

func TestSearchFullPayloadWithPartialTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")
	compactJSON := "{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"preview\",\"truncated_fields\":[\"content\"]}\n"
	fullJSON := "{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"unique fixture text\"}\n{\"step_index\":"
	if err := os.WriteFile(path, []byte(compactJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(fullJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(path, summary)
	msg := m.executeSearch("unique fixture text")().(searchFinishedMsg)
	if len(msg.matches) != 1 || msg.incomplete {
		t.Fatalf("full-only search result: %+v", msg)
	}
	payload := m.triggerPayloadLoad()().(PayloadLoadedMsg)
	if !payload.FromFull || !strings.Contains(payload.Raw, "unique fixture text") {
		t.Fatalf("expected the indexed full payload, got %+v", payload)
	}
}

func TestCopySourceSurvivesInspectorDisplayCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	raw := "{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"" +
		strings.Repeat("a", maxInspectorDisplayBytes) + "tail marker\"}\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(path, summary)
	next, _ := m.Update(m.triggerPayloadLoad()())
	loaded := next.(Model)
	if !loaded.inspectorDisplayTruncated || strings.Contains(loaded.inspectorPlainRaw, "tail marker") {
		t.Fatal("expected the renderer to cap the displayed payload")
	}
	if strings.TrimSpace(loaded.inspectorCopyRaw) != strings.TrimSpace(raw) {
		t.Fatal("clipboard source differs from the full record")
	}
}

func TestRecoveredEstimateUpdatesGridAndTotalsOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")
	compactJSON := "{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"ask!\"}\n" +
		"{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"tiny\",\"truncated_fields\":[\"content\"]}\n"
	fullJSON := "{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"" + strings.Repeat("0123", 40) + "\"}\n"
	if err := os.WriteFile(path, []byte(compactJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(fullJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(path, summary)
	m.selectedRecordID = 1
	m.rebuildGrid()
	assertWeight := func(want int) {
		t.Helper()
		if m.selectedRecordID != 1 || m.stepByRecordID[1].EstimatedTokens != want ||
			m.summary.Steps[1].EstimatedTokens != want || m.summary.TokensByCategory[transcript.CategoryResponse] != want ||
			m.summary.TotalEstimated != 1+want || m.grid.TotalTokens != 1+want {
			t.Fatalf("want selected record 1 with weight %d and total %d; got record %d, weight %d, categories %v, total %d, grid %d",
				want, 1+want, m.selectedRecordID, m.stepByRecordID[1].EstimatedTokens, m.summary.TokensByCategory, m.summary.TotalEstimated, m.grid.TotalTokens)
		}
		cell, ok := m.grid.CellAt(m.cursorRow, m.cursorCol)
		if !ok || m.cellRecordPos < 0 || m.cellRecordPos >= len(cell.RecordIDs) || cell.RecordIDs[m.cellRecordPos] != 1 {
			t.Fatalf("cursor lost the selected record: %+v", cell)
		}
	}
	assertWeight(1)
	msg := m.triggerPayloadLoad()().(PayloadLoadedMsg)
	if msg.RecoveredEstimate == nil || *msg.RecoveredEstimate != 40 {
		t.Fatalf("expected full payload estimate of 40, got %+v", msg.RecoveredEstimate)
	}
	stale := msg
	stale.Seq--
	next, _ := m.Update(stale)
	m = next.(Model)
	assertWeight(1)
	for i := 0; i < 2; i++ {
		next, _ = m.Update(msg)
		m = next.(Model)
		assertWeight(40)
	}
	next, _ = m.Update(tea.WindowSizeMsg{Width: 65, Height: 20})
	m = next.(Model)
	assertWeight(40)

	next, _ = m.Update(WatcherEventMsg{Event: watcher.UpdateEvent{HasFullUpdate: true, FullReset: true}})
	m = next.(Model)
	assertWeight(1)
	next, _ = m.Update(msg)
	m = next.(Model)
	assertWeight(1)
}

func TestRecoveredEstimateRequiresAllTruncatedFields(t *testing.T) {
	compact := transcript.StepMetadata{StepIndex: 1, Type: "PLANNER_RESPONSE", TruncatedFields: []string{"content", "thinking"}}
	for _, payload := range []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"found"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"found","thinking":null}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","content":"found","thinking":"found"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"found","thinking":"found","truncated_fields":["thinking"]}`,
	} {
		if _, ok := transcript.EstimateRecoveredStep(compact, []byte(payload)); ok {
			t.Errorf("unexpected recovery for %s", payload)
		}
	}
}

func TestInspectorFitsAfterTerminalResize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	record := fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","content":%q}`, strings.Repeat("界🙂", 60)) + "\n"
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(path, summary)
	m.wordWrap = true
	next, _ := m.Update(m.triggerPayloadLoad()())
	m = next.(Model)
	for _, size := range []tea.WindowSizeMsg{{Width: 100, Height: 30}, {Width: 35, Height: 14}, {Width: 30, Height: 12}, {Width: 24, Height: 8}} {
		next, _ := m.Update(size)
		m = next.(Model)
		if m.layout().inspectorHeight == 0 {
			next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
			m = next.(Model)
		}
		m.inspectorVP.GotoBottom()
		view := m.View()
		if w, h := lipgloss.Size(view); w > size.Width || h > size.Height {
			t.Fatalf("view is %dx%d in a %dx%d terminal:\n%s", w, h, size.Width, size.Height, view)
		}
		if m.selectedRecordID != 0 || !strings.Contains(view, "PAYLOAD INSPECTOR") || !strings.Contains(view, "}") {
			t.Fatalf("inspector selection or bottom of payload lost after resizing to %+v:\n%s", size, view)
		}
		for m.inspectorVP.YOffset > 0 && !strings.Contains(m.View(), "\u754c") {
			m.inspectorVP.LineUp(1)
		}
		if !strings.Contains(m.View(), "\u754c") {
			t.Fatalf("wide-character payload was lost after resizing to %+v", size)
		}
	}
}

func TestNavigateBeforeColdPayloadCompletes(t *testing.T) {
	dir := t.TempDir()
	compact := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")
	data := `{"step_index":0,"type":"PLANNER_RESPONSE","content":"a","truncated_fields":["content"]}` + "\n" +
		`{"step_index":1,"type":"USER_INPUT","content":"second record"}` + "\n"
	if err := os.WriteFile(compact, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(`{"step_index":0,"type":"PLANNER_RESPONSE","content":"cold full payload"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, err := transcript.ParseFile(compact)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(compact, summary)
	pending := m.triggerPayloadLoad()
	next, current := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = next.(Model)
	if m.selectedRecordID != 1 || current == nil || !m.inspectorLoading {
		t.Fatalf("navigation did not start the second load: selected=%d loading=%v", m.selectedRecordID, m.inspectorLoading)
	}
	next, _ = m.Update(tea.WindowSizeMsg{Width: 32, Height: 12})
	m = next.(Model)
	next, _ = m.Update(current())
	m = next.(Model)
	late := pending().(PayloadLoadedMsg)
	if !late.FromFull {
		t.Fatal("expected the deferred request to read the full log")
	}
	next, _ = m.Update(late)
	m = next.(Model)
	if m.selectedRecordID != 1 || m.inspectorLoading || !strings.Contains(m.inspectorPlainRaw, "second record") ||
		strings.Contains(m.inspectorPlainRaw, "cold full payload") {
		t.Fatalf("deferred request overwrote the selected payload: %q", m.inspectorPlainRaw)
	}
}
