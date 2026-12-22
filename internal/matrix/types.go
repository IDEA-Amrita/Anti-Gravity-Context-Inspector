package matrix

import "github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"

// Config controls how a SessionSummary is projected onto a 2D logical grid.
type Config struct {
	// Width is the number of columns in the grid. Values < 1 are clamped to 1.
	Width int
	// TokensPerCell sets the fixed token capacity per cell. If <= 0, an
	// adaptive scale is chosen using MaxCells.
	TokensPerCell int
	// MaxCells bounds the target cell count when TokensPerCell <= 0.
	// Defaults to 1000 when <= 0.
	MaxCells int
}

// Cell represents one selectable dot in the token matrix.
type Cell struct {
	Row              int
	Col              int
	Category         transcript.Category
	Tokens           int
	PrimaryRecordID  int
	PrimaryStepIndex int
	RecordIDs        []int
	StepIndices      []int
	HasTruncated     bool
	MixedCategory    bool
}

// IsAggregated reports whether multiple transcript steps were packed into this cell.
func (c Cell) IsAggregated() bool {
	return len(c.RecordIDs) > 1
}

// Grid is a terminal-independent 2D logical representation of a transcript's
// token usage. Cells are stored in row-major order for O(1) coordinate lookup
// and O(N) terminal width reflow without re-parsing the transcript.
type Grid struct {
	Rows          int
	Cols          int
	TokensPerCell int
	TotalTokens   int
	Cells         []Cell
	stepToCell    map[int]int
	recordToCell  map[int]int
}
