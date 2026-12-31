package tui

import (
	"context"
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

// The model owns one attempt at a time. Each command owns its wait and
// parse, so a retry never needs a background loop or a second watcher.
type compactRecovery struct {
	ctx       context.Context
	cancel    context.CancelFunc
	attempt   int
	exhausted bool
}

const maxReloadRetries = 3

func (a *compactRecovery) notice() string {
	switch {
	case a.exhausted:
		return "Reload failed | r to retry"
	case a.attempt > 0:
		return fmt.Sprintf("Reload failed | retry %d/%d", a.attempt, maxReloadRetries)
	default:
		return "Reloading compact transcript..."
	}
}

type reloadResult struct {
	attempt *compactRecovery
	summary *transcript.SessionSummary
	err     error
}

func (m *Model) beginRecovery() tea.Cmd {
	m.cancelSearch()
	m.searchMatches = nil
	m.payloadSeq++
	m.inspectorLoading = false
	return m.reloadAttempt(0)
}

func (m *Model) reloadAttempt(n int) tea.Cmd {
	// A previous compact I/O error can already have retired the selection
	// snapshot. In that case the recovery repairs it and stopWatcher owns
	// cancellation at every session exit.
	parent := m.summary.SelectionContext()
	if parent.Err() != nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	cancelAttempt := cancel
	if m.opts.Runtime != nil {
		stop := context.AfterFunc(m.opts.Runtime, cancel)
		cancelAttempt = func() {
			stop()
			cancel()
		}
	}
	a := &compactRecovery{ctx: ctx, attempt: n, cancel: cancelAttempt}
	m.recovery = a
	m.statusMsg = a.notice()
	return a.command(m.transcriptPath, time.Duration(n*n)*time.Second, transcript.ParseFileContext)
}

type compactParser func(context.Context, string, transcript.Limits) (*transcript.SessionSummary, error)

func (a *compactRecovery) command(path string, delay time.Duration, parse compactParser) tea.Cmd {
	return func() tea.Msg {
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-a.ctx.Done():
				return nil
			case <-timer.C:
			}
		}
		if a.ctx.Err() != nil {
			return nil
		}
		s, err := parse(a.ctx, path, transcript.Limits{})
		if a.ctx.Err() != nil {
			s.RetireSelections()
			return nil
		}
		return reloadResult{a, s, err}
	}
}

func (m *Model) finishRecovery(msg reloadResult) tea.Cmd {
	a := msg.attempt
	if a == nil || m.recovery != a || a.exhausted || a.ctx.Err() != nil || m.screen != ScreenInspector {
		return nil
	}
	a.cancel()
	if msg.err == nil {
		cfg := watcher.ConfigFromSummary(msg.summary, m.fullPath)
		if msg.err = cfg.CheckHandoff(); msg.err != nil {
			msg.summary.RetireSelections()
		}
	}
	if msg.err != nil {
		if !m.hasFull {
			m.restoreCompactEstimates()
		}
		var retry tea.Cmd
		if a.attempt >= maxReloadRetries {
			a.exhausted = true
		} else {
			retry = m.reloadAttempt(a.attempt + 1)
		}
		m.statusMsg = fmt.Sprintf("%s | %v", m.recovery.notice(), msg.err)
		return retry
	}
	m.recovery = nil
	load := m.applyWatcherEvent(watcher.UpdateEvent{Reset: true, ResetSummary: msg.summary, FullReset: true})
	// Live monitoring replays the companion on its first poll. A paused
	// or offline inspector needs one equivalent observation after recovery.
	observe := m.startWatcher()
	if observe == nil && (m.fullPath != "" || msg.summary.TruncatedStepCount > 0) {
		observe = m.manualRefreshCmd(watcher.ConfigFromSummary(msg.summary, m.fullPath))
	}
	return tea.Batch(load, observe)
}
