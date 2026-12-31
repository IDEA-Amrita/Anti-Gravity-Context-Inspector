package tui

import (
	"context"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

// WatcherEventMsg wraps an incremental UpdateEvent from internal/watcher.
type WatcherEventMsg struct {
	Event  watcher.UpdateEvent
	source <-chan watcher.UpdateEvent
}

func (m *Model) startWatcher() tea.Cmd {
	if m.recovery != nil || m.watcherActive || m.livePaused {
		return nil
	}
	if !m.liveEnabled || m.transcriptPath == "" {
		return nil
	}

	cfg := watcher.ConfigFromSummary(m.summary, m.fullPath)
	cfg.PollInterval = 300 * time.Millisecond
	w := watcher.New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan watcher.UpdateEvent, 16)
	m.watcherCancel = cancel
	m.watcherCh = ch
	m.watcherActive = true
	m.fullIndex = nil
	m.fullIndexReady = false
	go func() {
		defer close(ch)
		w.Run(ctx, ch)
	}()
	return waitForWatcherCmd(ch)
}

func (m *Model) stopWatcher() {
	if m.recovery != nil {
		m.recovery.cancel()
		m.recovery = nil
	}
	if m.watcherCancel != nil {
		m.watcherCancel()
		m.watcherCancel = nil
	}
	m.watcherActive = false
	m.watcherCh = nil
}

func waitForWatcherCmd(ch <-chan watcher.UpdateEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return WatcherEventMsg{Event: ev, source: ch}
	}
}

func manualRefreshCmd(cfg watcher.Config) tea.Cmd {
	return func() tea.Msg {
		w := watcher.New(cfg)
		ev, changed := w.PollOnce()
		if !changed {
			ev = watcher.UpdateEvent{At: time.Now()}
		}
		ev.FullReset = ev.HasFullUpdate
		return WatcherEventMsg{Event: ev}
	}
}

func (m *Model) applyWatcherEvent(ev watcher.UpdateEvent) tea.Cmd {
	if m.recovery != nil {
		return nil
	}
	m.lastRefreshAt = ev.At
	// Revocation is immediate. Rows, estimates, grid and deltas wait for
	// a validated compact candidate on this model owner.
	if ev.FullReset {
		m.summary.ObserveFull(true)
		m.inspectorErr = nil
		m.inspectorFallback = ""
		m.inspectorDisplayTruncated = false
		m.payloadSeq++
		m.cancelSearch()
		m.searchMatches = nil
		m.fullIndex = nil
		m.fullIndexReady = false
		m.hasFull = false
		m.inspectorCopyRaw = ""
		m.inspectorPlainRaw = ""
		m.inspectorRawLines = nil
		m.inspectorFromFull = false
		m.inspectorLoading = false
		m.inspectorVP.SetContent("")
		m.inspectorVP.SetYOffset(0)
	}
	if ev.Err != nil {
		m.statusMsg = fmt.Sprintf("Live error: %v", ev.Err)
		if !ev.FullReset {
			m.summary.RetireSelections()
			return nil
		}
	}
	if ev.Reset && ev.ResetSummary != nil {
		m.cancelSearch()
		m.searchMatches = nil
		m.summary.RetireSelections()
		m.summary = ev.ResetSummary
		m.compactEstimates = nil
		m.stepByRecordID = make(map[int]transcript.StepMetadata, len(m.summary.Steps))
		for _, s := range m.summary.Steps {
			m.stepByRecordID[s.RecordID] = s
		}
		if ev.FullReset {
			m.fullIndex = &transcript.FullIndex{
				ByStep:     make(map[int][]transcript.ByteSpan),
				ByRecordID: make(map[int]transcript.ByteSpan),
			}
		}
		if ev.Err == nil {
			m.mergeFullDeltas(ev.FullDeltas)
		}
		m.rebuildGrid()
		m.statusMsg = "Transcript reset/replaced; reloaded"
		return m.triggerPayloadLoad()
	}

	if ev.CompactInfo != nil || ev.CommittedEnd != 0 || ev.NextRecordID != 0 {
		candidate := *m.summary
		candidate.Steps = append(slices.Clone(candidate.Steps), ev.Appended...)
		candidate.ParsedBytes = ev.CommittedEnd
		var err error
		if ev.CompactInfo == nil || ev.NextRecordID != len(candidate.Steps) || ev.CommittedEnd <= m.summary.ParsedBytes {
			err = transcript.ErrSelection
		} else {
			err = candidate.AdvanceSnapshot(ev.CompactInfo)
		}
		if err != nil {
			m.statusMsg = fmt.Sprintf("Append rejected, reloading: %v", err)
			m.stopWatcher()
			return m.beginRecovery()
		}
		*m.summary = candidate
		for _, step := range candidate.Steps {
			m.stepByRecordID[step.RecordID] = step
		}
		ev.Appended = candidate.Steps[m.summary.TotalSteps:]
	}
	if ev.HasFullUpdate || ev.FullReset {
		if !ev.FullReset {
			m.summary.ObserveFull(false)
		}
		if ev.FullReset {
			m.restoreCompactEstimates()
		}
		if ev.Err == nil {
			m.fullPath, m.hasFull = transcript.ResolveCompanionFullPath(m.transcriptPath)
		}
		if ev.FullReset || m.fullIndex == nil {
			m.fullIndex = &transcript.FullIndex{
				ByStep:     make(map[int][]transcript.ByteSpan),
				ByRecordID: make(map[int]transcript.ByteSpan),
			}
		}
		if ev.Err == nil {
			m.mergeFullDeltas(ev.FullDeltas)
		}
		m.fullIndexReady = ev.Err == nil

	}

	if len(ev.Appended) == 0 {
		if ev.Err == nil && ev.HasFullUpdate && m.selectedRecordID >= 0 && len(m.stepByRecordID[m.selectedRecordID].TruncatedFields) > 0 {
			return m.triggerPayloadLoad()
		}
		return nil
	}

	prevSelected := m.selectedRecordID
	prevYOffset := m.inspectorVP.YOffset

	for _, s := range ev.Appended {
		if ev.CompactInfo == nil {
			m.summary.Steps = append(m.summary.Steps, s)
		}
		m.stepByRecordID[s.RecordID] = s
		m.summary.TotalSteps++
		if s.InputTokens > 0 || s.CacheReadTokens > 0 {
			m.summary.LatestObservedInput = s.InputTokens
			m.summary.LatestObservedCacheRead = s.CacheReadTokens
			m.summary.LatestObservedContextSize = s.InputTokens + s.CacheReadTokens
		}
		m.summary.TotalObservedOutputTokens += s.OutputTokens
		m.summary.TotalEstimated += s.EstimatedTokens
		m.summary.TokensByCategory[s.Category] += s.EstimatedTokens
		if len(s.TruncatedFields) > 0 {
			m.summary.TruncatedStepCount++
		}
		if s.Span.Offset+s.Span.Length > m.summary.ParsedBytes {
			m.summary.ParsedBytes = s.Span.Offset + s.Span.Length
		}
	}

	m.newRecordsCount += len(ev.Appended)

	if m.followLatest {
		newest := ev.Appended[len(ev.Appended)-1]
		m.selectedRecordID = newest.RecordID
		m.cellRecordPos = 0
	}

	m.rebuildGrid()
	if !m.followLatest && m.selectedRecordID == prevSelected {
		m.inspectorVP.SetYOffset(prevYOffset)
		return nil
	}
	return m.triggerPayloadLoad()
}

func (m *Model) mergeFullDeltas(deltas []watcher.FullSpanDelta) {
	if len(deltas) == 0 {
		return
	}
	if m.fullIndex == nil {
		m.fullIndex = &transcript.FullIndex{
			ByStep:     make(map[int][]transcript.ByteSpan),
			ByRecordID: make(map[int]transcript.ByteSpan),
		}
	}
	for _, d := range deltas {
		m.fullIndex.AddSpan(d.StepIndex, d.RecordID, d.Span)
	}
}

func (m *Model) restoreCompactEstimates() {
	if len(m.compactEstimates) == 0 {
		return
	}
	for i, step := range m.summary.Steps {
		if compact, ok := m.compactEstimates[step.RecordID]; ok {
			m.setEstimate(i, compact)
		}
	}
	m.compactEstimates = nil
	m.rebuildGrid()
}
