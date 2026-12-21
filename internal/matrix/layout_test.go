package matrix

import (
	"path/filepath"
	"testing"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

func TestBuildGridEmptySession(t *testing.T) {
	g := BuildGrid(&transcript.SessionSummary{}, Config{Width: 0, TokensPerCell: 0})
	if g.Cols != 1 || g.Rows != 0 || len(g.Cells) != 0 {
		t.Fatalf("unexpected empty grid: cols=%d rows=%d cells=%d", g.Cols, g.Rows, len(g.Cells))
	}
	if _, ok := g.CellAt(0, 0); ok {
		t.Fatal("expected CellAt(0,0) to return false on empty grid")
	}
}

func TestBuildGridReconcilesTokensAndZeroTokenSteps(t *testing.T) {
	summary := &transcript.SessionSummary{
		TotalEstimated: 260,
		Steps: []transcript.StepMetadata{
			{StepIndex: 0, Category: transcript.CategoryUserInput, EstimatedTokens: 0},
			{StepIndex: 1, Category: transcript.CategoryToolCall, EstimatedTokens: 210},
			{StepIndex: 2, Category: transcript.CategoryToolResult, EstimatedTokens: 25},
			{StepIndex: 3, Category: transcript.CategoryResponse, EstimatedTokens: 25},
		},
	}

	g := BuildGrid(summary, Config{Width: 3, TokensPerCell: 100})
	sum := 0
	for _, c := range g.Cells {
		sum += c.Tokens
	}
	if sum != summary.TotalEstimated {
		t.Fatalf("reconciled tokens = %d, want %d", sum, summary.TotalEstimated)
	}

	// Every step must be findable via FindCellForStep.
	for _, s := range summary.Steps {
		r, c, ok := g.FindCellForStep(s.StepIndex)
		if !ok {
			t.Fatalf("step %d not found in grid", s.StepIndex)
		}
		cell, ok := g.CellAt(r, c)
		if !ok {
			t.Fatalf("CellAt(%d,%d) failed for step %d", r, c, s.StepIndex)
		}
		found := false
		for _, si := range cell.StepIndices {
			if si == s.StepIndex {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("cell (%d,%d) StepIndices=%v does not contain %d", r, c, cell.StepIndices, s.StepIndex)
		}
	}
}

func TestBuildGridReflowPreservesSelection(t *testing.T) {
	path := filepath.Join("..", "..", "evidence", "E03-large", "transcript.jsonl")
	summary, err := transcript.ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	g := BuildGrid(summary, Config{Width: 40, TokensPerCell: 50})
	r1, c1, ok := g.FindCellForStep(7)
	if !ok {
		t.Fatal("step 7 not found")
	}
	cellBefore, _ := g.CellAt(r1, c1)
	if !cellBefore.HasTruncated {
		t.Errorf("expected step 7 cell to have HasTruncated=true")
	}

	// Reflow to narrow width 7 and verify step 7 is still resolvable.
	g.Reflow(7)
	if g.Cols != 7 {
		t.Fatalf("expected Cols=7 after Reflow, got %d", g.Cols)
	}
	r2, c2, ok := g.FindCellForStep(7)
	if !ok {
		t.Fatal("step 7 lost after Reflow")
	}
	cellAfter, ok := g.CellAt(r2, c2)
	if !ok || cellAfter.PrimaryStepIndex != 7 {
		t.Fatalf("unexpected cell after Reflow: %+v", cellAfter)
	}
}

func TestBuildGridAdaptive200kTokens(t *testing.T) {
	steps := make([]transcript.StepMetadata, 1000)
	for i := range steps {
		steps[i] = transcript.StepMetadata{
			StepIndex:       i,
			Category:        transcript.CategoryResponse,
			EstimatedTokens: 200,
		}
	}
	summary := &transcript.SessionSummary{
		TotalSteps:     1000,
		TotalEstimated: 200000,
		Steps:          steps,
	}

	g := BuildGrid(summary, Config{Width: 40, MaxCells: 1000})
	if g.TokensPerCell < 200 {
		t.Fatalf("expected adaptive TokensPerCell >= 200, got %d", g.TokensPerCell)
	}
	if len(g.Cells) > 1000 {
		t.Fatalf("expected <= 1000 cells, got %d", len(g.Cells))
	}
	sum := 0
	for _, c := range g.Cells {
		sum += c.Tokens
	}
	if sum != 200000 {
		t.Fatalf("token reconciliation failed: got %d, want 200000", sum)
	}
}

func TestDuplicateStepIndexUsesRecordID(t *testing.T) {
	summary := &transcript.SessionSummary{
		TotalEstimated: 200,
		Steps: []transcript.StepMetadata{
			{RecordID: 0, StepIndex: 5, Category: transcript.CategoryUserInput, EstimatedTokens: 100},
			{RecordID: 1, StepIndex: 5, Category: transcript.CategoryToolCall, EstimatedTokens: 100},
		},
	}
	g := BuildGrid(summary, Config{Width: 10, TokensPerCell: 100})
	r0, c0, ok0 := g.FindCellForRecord(0)
	r1, c1, ok1 := g.FindCellForRecord(1)
	if !ok0 || !ok1 || (r0 == r1 && c0 == c1) {
		t.Fatalf("expected distinct cells for duplicate step_index: (%d,%d,%v) vs (%d,%d,%v)", r0, c0, ok0, r1, c1, ok1)
	}
}

func TestMixedCategoryAggregatedCell(t *testing.T) {
	summary := &transcript.SessionSummary{
		TotalEstimated: 60,
		Steps: []transcript.StepMetadata{
			{RecordID: 0, StepIndex: 0, Category: transcript.CategoryUserInput, EstimatedTokens: 20},
			{RecordID: 1, StepIndex: 1, Category: transcript.CategoryToolCall, EstimatedTokens: 40},
		},
	}
	g := BuildGrid(summary, Config{Width: 10, TokensPerCell: 100})
	if len(g.Cells) != 1 {
		t.Fatalf("expected 1 aggregated cell, got %d", len(g.Cells))
	}
	c := g.Cells[0]
	if !c.IsAggregated() || !c.MixedCategory {
		t.Fatalf("expected aggregated mixed-category cell, got %+v", c)
	}
	if c.Category != transcript.CategoryToolCall || c.PrimaryRecordID != 1 {
		t.Fatalf("expected dominant category tool_call (record 1), got %+v", c)
	}
}

func BenchmarkBuildGrid200kTokens(b *testing.B) {
	steps := make([]transcript.StepMetadata, 1000)
	for i := range steps {
		steps[i] = transcript.StepMetadata{
			StepIndex:       i,
			Category:        transcript.CategoryResponse,
			EstimatedTokens: 200,
		}
	}
	summary := &transcript.SessionSummary{
		TotalSteps:     1000,
		TotalEstimated: 200000,
		Steps:          steps,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g := BuildGrid(summary, Config{Width: 40, MaxCells: 1000})
		if len(g.Cells) == 0 {
			b.Fatal("empty grid")
		}
	}
}
