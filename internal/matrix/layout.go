package matrix

import "github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"

const defaultMaxCells = 1000

var adaptiveScales = []int{
	1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000,
}

// ChooseTokensPerCell selects a clean tokens-per-cell scale for totalTokens
// bounded by maxCells.
func ChooseTokensPerCell(totalTokens, maxCells int) int {
	if maxCells <= 0 {
		maxCells = defaultMaxCells
	}
	if totalTokens <= maxCells {
		return 1
	}
	raw := (totalTokens + maxCells - 1) / maxCells
	for _, s := range adaptiveScales {
		if s >= raw {
			return s
		}
	}
	// Fallback for extraordinarily large sessions: round up to nearest 10,000.
	return ((raw + 9999) / 10000) * 10000
}

// BuildGrid converts a parsed SessionSummary into a 2D logical token matrix.
func BuildGrid(summary *transcript.SessionSummary, cfg Config) *Grid {
	if summary == nil || len(summary.Steps) == 0 {
		cols := cfg.Width
		if cols < 1 {
			cols = 1
		}
		return &Grid{
			Rows:          0,
			Cols:          cols,
			TokensPerCell: maxInt(cfg.TokensPerCell, 1),
			stepToCell:    make(map[int]int),
			recordToCell:  make(map[int]int),
		}
	}
	return BuildGridFromSteps(summary.Steps, summary.TotalEstimated, cfg)
}

// BuildGridFromSteps converts a slice of StepMetadata (full or filtered) into a
// 2D logical token matrix.
func BuildGridFromSteps(steps []transcript.StepMetadata, totalEstimated int, cfg Config) *Grid {
	cols := cfg.Width
	if cols < 1 {
		cols = 1
	}

	if len(steps) == 0 {
		return &Grid{
			Rows:          0,
			Cols:          cols,
			TokensPerCell: maxInt(cfg.TokensPerCell, 1),
			stepToCell:    make(map[int]int),
			recordToCell:  make(map[int]int),
		}
	}

	if totalEstimated <= 0 {
		for _, s := range steps {
			totalEstimated += s.EstimatedTokens
		}
	}

	tpc := cfg.TokensPerCell
	if tpc <= 0 {
		tpc = ChooseTokensPerCell(totalEstimated, cfg.MaxCells)
	}

	estCap := len(steps)
	if totalEstimated/tpc > estCap {
		estCap = totalEstimated/tpc + 1
	}
	cells := make([]Cell, 0, estCap)
	stepToCell := make(map[int]int, len(steps))
	recordToCell := make(map[int]int, len(steps))

	var partial *Cell
	partialDomTokens := 0

	flushPartial := func() {
		if partial == nil {
			return
		}
		idx := len(cells)
		for _, rid := range partial.RecordIDs {
			if _, exists := recordToCell[rid]; !exists {
				recordToCell[rid] = idx
			}
		}
		for _, si := range partial.StepIndices {
			if _, exists := stepToCell[si]; !exists {
				stepToCell[si] = idx
			}
		}
		cells = append(cells, *partial)
		partial = nil
		partialDomTokens = 0
	}

	for i, step := range steps {
		// Ensure RecordID is usable even in synthetic tests that omit RecordID.
		rid := step.RecordID
		if rid == 0 && i > 0 && steps[0].RecordID == 0 && steps[1].RecordID == 0 {
			rid = i
		}
		toks := step.EstimatedTokens
		trunc := len(step.TruncatedFields) > 0

		// Large step: flush any open partial cell and emit dedicated cells.
		if toks > tpc {
			flushPartial()
			sharedRecords := []int{rid}
			sharedSteps := []int{step.StepIndex}
			remaining := toks
			for remaining > 0 {
				chunk := tpc
				if remaining < chunk {
					chunk = remaining
				}
				idx := len(cells)
				if _, exists := recordToCell[rid]; !exists {
					recordToCell[rid] = idx
				}
				if _, exists := stepToCell[step.StepIndex]; !exists {
					stepToCell[step.StepIndex] = idx
				}
				cells = append(cells, Cell{
					Category:         step.Category,
					Tokens:           chunk,
					PrimaryRecordID:  rid,
					PrimaryStepIndex: step.StepIndex,
					RecordIDs:        sharedRecords,
					StepIndices:      sharedSteps,
					HasTruncated:     trunc,
				})
				remaining -= chunk
			}
			continue
		}

		// Small or zero-token step: pack into partial cell if it fits.
		if partial != nil && partial.Tokens+toks <= tpc {
			partial.Tokens += toks
			partial.RecordIDs = append(partial.RecordIDs, rid)
			partial.StepIndices = append(partial.StepIndices, step.StepIndex)
			if trunc {
				partial.HasTruncated = true
			}
			if step.Category != partial.Category {
				partial.MixedCategory = true
			}
			if toks > partialDomTokens {
				partial.Category = step.Category
				partial.PrimaryRecordID = rid
				partial.PrimaryStepIndex = step.StepIndex
				partialDomTokens = toks
			}
			continue
		}

		flushPartial()
		partial = &Cell{
			Category:         step.Category,
			Tokens:           toks,
			PrimaryRecordID:  rid,
			PrimaryStepIndex: step.StepIndex,
			RecordIDs:        []int{rid},
			StepIndices:      []int{step.StepIndex},
			HasTruncated:     trunc,
		}
		partialDomTokens = toks
	}
	flushPartial()

	g := &Grid{
		Cols:          cols,
		TokensPerCell: tpc,
		TotalTokens:   totalEstimated,
		Cells:         cells,
		stepToCell:    stepToCell,
		recordToCell:  recordToCell,
	}
	g.assignCoordinates()
	return g
}

func (g *Grid) assignCoordinates() {
	if len(g.Cells) == 0 {
		g.Rows = 0
		return
	}
	for i := range g.Cells {
		g.Cells[i].Row = i / g.Cols
		g.Cells[i].Col = i % g.Cols
	}
	g.Rows = (len(g.Cells) + g.Cols - 1) / g.Cols
}

// Reflow updates the grid width in-place without re-parsing the transcript,
// preserving all cell contents and step mappings.
func (g *Grid) Reflow(newWidth int) {
	if newWidth < 1 {
		newWidth = 1
	}
	g.Cols = newWidth
	g.assignCoordinates()
}

// CellAt returns the cell at (row, col) in O(1) time.
func (g *Grid) CellAt(row, col int) (Cell, bool) {
	if row < 0 || col < 0 || col >= g.Cols {
		return Cell{}, false
	}
	idx := row*g.Cols + col
	if idx < 0 || idx >= len(g.Cells) {
		return Cell{}, false
	}
	return g.Cells[idx], true
}

// FindCellForRecord returns the first (row, col) representing recordID in O(1) time.
// Unlike FindCellForStep, this remains unambiguous even when step_index values duplicate.
func (g *Grid) FindCellForRecord(recordID int) (row, col int, ok bool) {
	idx, exists := g.recordToCell[recordID]
	if !exists || idx < 0 || idx >= len(g.Cells) {
		return 0, 0, false
	}
	c := g.Cells[idx]
	return c.Row, c.Col, true
}

// FindCellForStep returns the first (row, col) representing stepIndex in O(1) time.
// This preserves selection across terminal width changes.
func (g *Grid) FindCellForStep(stepIndex int) (row, col int, ok bool) {
	idx, exists := g.stepToCell[stepIndex]
	if !exists || idx < 0 || idx >= len(g.Cells) {
		return 0, 0, false
	}
	c := g.Cells[idx]
	return c.Row, c.Col, true
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
