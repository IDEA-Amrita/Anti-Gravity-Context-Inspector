package tui

import (
	"context"
	"fmt"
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
	m.stopWatcher()
	if !m.liveEnabled || m.transcriptPath == "" {
		return nil
	}

	w := watcher.New(watcher.Config{
		TranscriptPath: m.transcriptPath,
		FullPath:       m.fullPath,
		InitialOffset:  m.summary.ParsedBytes,
		InitialNextID:  m.summary.TotalSteps,
		PollInterval:   300 * time.Millisecond,
	})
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

func manualRefreshCmd(transcriptPath, fullPath string, offset int64, nextID int) tea.Cmd {
	return func() tea.Msg {
		w := watcher.New(watcher.Config{
			TranscriptPath: transcriptPath,
			FullPath:       fullPath,
			InitialOffset:  offset,
			InitialNextID:  nextID,
		})
		ev, changed := w.PollOnce()
		if !changed {
			ev = watcher.UpdateEvent{At: time.Now()}
		}
		ev.FullReset = ev.HasFullUpdate
		return WatcherEventMsg{Event: ev}
	}
}

func (m *Model) applyWatcherEvent(ev watcher.UpdateEvent) tea.Cmd {
	m.lastRefreshAt = ev.At
	if ev.Err != nil {
		m.statusMsg = fmt.Sprintf("Live error: %v", ev.Err)
		return nil
	}

	if ev.Reset && ev.ResetSummary != nil {
		m.cancelSearch()
		m.searchMatches = nil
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
		m.mergeFullDeltas(ev.FullDeltas)
		m.rebuildGrid()
		m.statusMsg = "Transcript reset/replaced; reloaded"
		return m.triggerPayloadLoad()
	}

	if ev.HasFullUpdate {
		if ev.FullReset && len(m.compactEstimates) > 0 {
			for i, step := range m.summary.Steps {
				if compact, ok := m.compactEstimates[step.RecordID]; ok {
					m.setEstimate(i, compact)
				}
			}
			m.compactEstimates = nil
			m.rebuildGrid()
		}
		m.fullPath, m.hasFull = transcript.ResolveCompanionFullPath(m.transcriptPath)
		if ev.FullReset || m.fullIndex == nil {
			m.fullIndex = &transcript.FullIndex{
				ByStep:     make(map[int][]transcript.ByteSpan),
				ByRecordID: make(map[int]transcript.ByteSpan),
			}
		}
		m.mergeFullDeltas(ev.FullDeltas)
		m.fullIndexReady = true

	}

	if len(ev.Appended) == 0 {
		if ev.HasFullUpdate && m.selectedRecordID >= 0 && len(m.stepByRecordID[m.selectedRecordID].TruncatedFields) > 0 {
			return m.triggerPayloadLoad()
		}
		return nil
	}

	prevSelected := m.selectedRecordID
	prevYOffset := m.inspectorVP.YOffset

	for _, s := range ev.Appended {
		m.summary.Steps = append(m.summary.Steps, s)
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
