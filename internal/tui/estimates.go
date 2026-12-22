package tui

import (
	"slices"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

// reconcileEstimate replaces the previous weight, so revisiting the same
// record never adds its recovery delta twice.
func (m *Model) reconcileEstimate(recordID int, recovered *int) {
	step, ok := m.stepByRecordID[recordID]
	if !ok || len(step.TruncatedFields) == 0 {
		return
	}
	compact, alreadyRecovered := m.compactEstimates[recordID]
	if recovered == nil && !alreadyRecovered {
		return
	}
	index := slices.IndexFunc(m.summary.Steps, func(s transcript.StepMetadata) bool {
		return s.RecordID == recordID
	})
	if index < 0 {
		return
	}
	estimate := compact
	if recovered != nil {
		if !alreadyRecovered {
			if m.compactEstimates == nil {
				m.compactEstimates = make(map[int]int)
			}
			m.compactEstimates[recordID] = step.EstimatedTokens
		}
		estimate = *recovered
	} else {
		delete(m.compactEstimates, recordID)
	}
	if estimate != step.EstimatedTokens {
		m.setEstimate(index, estimate)
		m.rebuildGrid()
	}
}

func (m *Model) setEstimate(index, estimate int) {
	step := m.summary.Steps[index]
	delta := estimate - step.EstimatedTokens
	step.EstimatedTokens = estimate
	m.summary.Steps[index] = step
	m.stepByRecordID[step.RecordID] = step
	m.summary.TotalEstimated += delta
	m.summary.TokensByCategory[step.Category] += delta
}
