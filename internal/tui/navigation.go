package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/matrix"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

var filterCycle = []transcript.Category{
	"",
	transcript.CategoryUserInput,
	transcript.CategoryThinking,
	transcript.CategoryResponse,
	transcript.CategoryToolCall,
	transcript.CategoryToolResult,
	transcript.CategoryOther,
}

func (m *Model) layoutDimensions() (leftW, rightW, bodyH int) {
	w := m.width
	if w < 24 {
		w = 24
	}
	h := m.height
	if h < 10 {
		h = 10
	}
	bodyH = h - 4 // header + footer + borders
	if bodyH < 4 {
		bodyH = 4
	}
	leftW = (w * 42) / 100
	if leftW < 16 {
		leftW = 16
	}
	rightW = w - leftW
	if rightW < 16 {
		rightW = 16
	}
	return leftW, rightW, bodyH
}

func (m *Model) matrixGridCols() int {
	leftW, _, _ := m.layoutDimensions()
	// Account for border (2), padding (2), and row prefix "000 | " (6).
	cols := leftW - 10
	if cols < 4 {
		cols = 4
	}
	return cols
}

func (m *Model) filteredSteps() []transcript.StepMetadata {
	if m.filterCategory == "" {
		return m.summary.Steps
	}
	out := make([]transcript.StepMetadata, 0, len(m.summary.Steps))
	for _, s := range m.summary.Steps {
		if s.Category == m.filterCategory {
			out = append(out, s)
		}
	}
	return out
}

func (m *Model) rebuildGrid() {
	steps := m.filteredSteps()
	cols := m.matrixGridCols()
	m.grid = matrix.BuildGridFromSteps(steps, 0, matrix.Config{
		Width:         cols,
		TokensPerCell: m.tokensPerCell,
	})

	if len(m.grid.Cells) == 0 {
		m.cursorRow = 0
		m.cursorCol = 0
		m.matrixScrollRow = 0
		m.selectedRecordID = -1
		return
	}

	if r, c, ok := m.grid.FindCellForRecord(m.selectedRecordID); ok {
		m.cursorRow = r
		m.cursorCol = c
	} else {
		m.cursorRow = 0
		m.cursorCol = 0
		m.selectedRecordID = m.grid.Cells[0].PrimaryRecordID
		m.cellRecordPos = 0
	}
	cell, _ := m.grid.CellAt(m.cursorRow, m.cursorCol)
	m.cellRecordPos = slices.Index(cell.RecordIDs, m.selectedRecordID)
	m.ensureCursorVisible()
}

func (m *Model) ensureCursorVisible() {
	_, _, bodyH := m.layoutDimensions()
	vpRows := bodyH - 5 // title, scale, legend, borders
	if vpRows < 1 {
		vpRows = 1
	}
	if m.cursorRow < m.matrixScrollRow {
		m.matrixScrollRow = m.cursorRow
	}
	if m.cursorRow >= m.matrixScrollRow+vpRows {
		m.matrixScrollRow = m.cursorRow - vpRows + 1
	}
	if m.matrixScrollRow < 0 {
		m.matrixScrollRow = 0
	}
}

func (m *Model) moveCursor(dr, dc int) tea.Cmd {
	if m.grid == nil || len(m.grid.Cells) == 0 {
		return nil
	}
	newRow := m.cursorRow + dr
	newCol := m.cursorCol + dc

	if newRow < 0 {
		newRow = 0
	}
	if newRow >= m.grid.Rows {
		newRow = m.grid.Rows - 1
	}
	if newCol < 0 {
		newCol = 0
	}
	if newCol >= m.grid.Cols {
		newCol = m.grid.Cols - 1
	}

	// Clamp to last valid cell on the final partial row.
	if _, ok := m.grid.CellAt(newRow, newCol); !ok {
		lastIdx := len(m.grid.Cells) - 1
		newRow = m.grid.Cells[lastIdx].Row
		newCol = m.grid.Cells[lastIdx].Col
	}

	if newRow == m.cursorRow && newCol == m.cursorCol {
		return nil
	}
	m.cursorRow = newRow
	m.cursorCol = newCol
	m.ensureCursorVisible()

	cell, ok := m.grid.CellAt(m.cursorRow, m.cursorCol)
	if !ok {
		return nil
	}
	if cell.PrimaryRecordID != m.selectedRecordID {
		m.selectedRecordID = cell.PrimaryRecordID
		m.cellRecordPos = 0
		return m.triggerPayloadLoad()
	}
	return nil
}

func (m *Model) cycleAggregatedRecord() tea.Cmd {
	if m.grid == nil {
		return nil
	}
	cell, ok := m.grid.CellAt(m.cursorRow, m.cursorCol)
	if !ok || len(cell.RecordIDs) <= 1 {
		return nil
	}
	m.cellRecordPos = (m.cellRecordPos + 1) % len(cell.RecordIDs)
	m.selectedRecordID = cell.RecordIDs[m.cellRecordPos]
	m.statusMsg = fmt.Sprintf("Aggregated cell: record %d/%d (step %d)",
		m.cellRecordPos+1, len(cell.RecordIDs), m.stepByRecordID[m.selectedRecordID].StepIndex)
	return m.triggerPayloadLoad()
}

func (m *Model) cycleFilter() tea.Cmd {
	prevID := m.selectedRecordID
	nextIdx := 0
	for i, c := range filterCycle {
		if c == m.filterCategory {
			nextIdx = (i + 1) % len(filterCycle)
			break
		}
	}
	m.filterCategory = filterCycle[nextIdx]
	m.rebuildGrid()
	if m.filterCategory == "" {
		m.statusMsg = "Filter: ALL"
	} else {
		m.statusMsg = fmt.Sprintf("Filter: %s (%d cells)", m.filterCategory, len(m.grid.Cells))
	}
	if m.selectedRecordID != prevID {
		return m.triggerPayloadLoad()
	}
	return nil
}

func (m *Model) adjustResolution(delta int) tea.Cmd {
	if m.grid == nil {
		return nil
	}
	cur := m.grid.TokensPerCell
	if m.tokensPerCell > 0 {
		cur = m.tokensPerCell
	}
	next := cur
	if delta > 0 {
		// Zoom in: smaller tokens/cell (higher detail)
		next = cur / 2
		if next < 1 {
			next = 1
		}
	} else {
		// Zoom out: larger tokens/cell (coarser overview)
		next = cur * 2
		if next > 10000 {
			next = 10000
		}
	}
	m.tokensPerCell = next
	prevID := m.selectedRecordID
	m.rebuildGrid()
	m.statusMsg = fmt.Sprintf("Resolution: %d tokens/cell (%d cells)", m.grid.TokensPerCell, len(m.grid.Cells))
	if m.selectedRecordID != prevID {
		return m.triggerPayloadLoad()
	}
	return nil
}

type searchFinishedMsg struct {
	seq        uint64
	matches    []int
	incomplete bool
}

func (m *Model) cancelSearch() {
	if m.searchCancel != nil {
		m.searchCancel()
		m.searchCancel = nil
	}
	m.searchSeq++
}

func (m *Model) executeSearch(query string) tea.Cmd {
	m.cancelSearch()
	m.searchQuery = strings.TrimSpace(query)
	m.searchMatches = nil
	m.searchMatchPos = 0
	if m.searchQuery == "" {
		m.statusMsg = "Search cleared"
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.searchCancel = cancel
	m.statusMsg = "Searching transcript..."
	seq := m.searchSeq
	q := strings.ToLower(m.searchQuery)
	steps := append([]transcript.StepMetadata(nil), m.filteredSteps()...)
	compact, full, hasFull := m.transcriptPath, m.fullPath, m.hasFull
	idx := m.fullIndex
	return func() tea.Msg {
		result := searchFinishedMsg{seq: seq}
		indexed := idx != nil
		for _, step := range steps {
			if ctx.Err() != nil {
				return nil
			}
			if len(step.TruncatedFields) > 0 && hasFull && !indexed {
				idx, _ = transcript.BuildFullIndex(full)
				indexed = true
			}
			raw, fromFull, _, err := transcript.LoadStepPayloadWithFullIndex(compact, full, hasFull, idx, step)
			if err != nil || (len(step.TruncatedFields) > 0 && !fromFull) {
				result.incomplete = true
			}
			metadata := fmt.Sprintf("%d %s %s %s %s %s", step.StepIndex, step.Type, step.Category, step.Model, step.Source, strings.Join(step.ToolNames, " "))
			if strings.Contains(strings.ToLower(metadata), q) || strings.Contains(strings.ToLower(string(raw)), q) {
				result.matches = append(result.matches, step.RecordID)
			}
		}
		return result
	}
}

func (m *Model) jumpToSearchMatch(delta int) tea.Cmd {
	if len(m.searchMatches) == 0 {
		m.statusMsg = "No active search matches"
		return nil
	}
	if delta != 0 {
		m.searchMatchPos = (m.searchMatchPos + delta + len(m.searchMatches)) % len(m.searchMatches)
	}
	targetID := m.searchMatches[m.searchMatchPos]
	if r, c, ok := m.grid.FindCellForRecord(targetID); ok {
		m.cursorRow = r
		m.cursorCol = c
		m.ensureCursorVisible()
		m.selectedRecordID = targetID
		m.cellRecordPos = 0
		m.statusMsg = fmt.Sprintf("Match %d/%d for %q (step %d)",
			m.searchMatchPos+1, len(m.searchMatches), m.searchQuery, m.stepByRecordID[targetID].StepIndex)
		return m.triggerPayloadLoad()
	}
	return nil
}
