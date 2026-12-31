package tui

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

func rejectedReload(t *testing.T) (Model, tea.Cmd, string) {
	t.Helper()
	p := t.TempDir() + "/compact"
	row := `{"step_index":9,"content":"abcd","truncated_fields":["content"]}` + "\n"
	if err := os.WriteFile(p, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := transcript.ParseFile(p)
	if err != nil {
		t.Fatal(err)
	}
	m := NewModelWithOptions(p, s, Options{Live: true})
	weight := 51
	m.reconcileEstimate(0, &weight)
	m.inspectorCopyRaw = "revoked"
	m.inspectorFromFull = true
	m.hasFull = true
	seq := m.payloadSeq
	if err := os.WriteFile(p, []byte(row+row), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.applyWatcherEvent(watcher.UpdateEvent{CompactInfo: info, CommittedEnd: info.Size(), NextRecordID: 2, FullReset: true, HasFullUpdate: true})
	if cmd == nil || s.TotalEstimated != 51 || m.inspectorCopyRaw != "" || m.hasFull || m.inspectorFromFull || m.payloadSeq <= seq || m.watcherActive {
		t.Fatal("mixed rejection")
	}
	return m, cmd, row
}

// The second cancellation checkpoint is inside ReadFrame, after opening
// the descriptor. Block there so retirement races with an actual parse.
type parseGate struct {
	context.Context
	started chan struct{}
	checks  int
}

func (g *parseGate) Err() error {
	g.checks++
	if g.checks == 2 {
		close(g.started)
		<-g.Done()
	}
	return g.Context.Err()
}

func TestCompactRecovery(t *testing.T) {
	m, cmd, row := rejectedReload(t)
	defer func() { m.stopWatcher() }()
	path := m.transcriptPath
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	failed := cmd()
	next, retry := m.Update(failed)
	m = next.(Model)
	if retry == nil || m.summary.TotalEstimated != 1 || m.grid.TotalTokens != 1 || m.stepByRecordID[0].EstimatedTokens != 1 || m.selectedRecordID != 0 || m.summary.TotalSteps != 1 || m.watcherActive || m.compactEstimates != nil {
		t.Fatal("failure accounting")
	}
	grid := m.grid
	if m.applyWatcherEvent(watcher.UpdateEvent{FullReset: true}) != nil {
		t.Fatal("duplicate reset")
	}
	if _, dup := m.Update(failed); dup != nil {
		t.Fatal("duplicate retry")
	}
	if _, dup := m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")}); dup != nil {
		t.Fatal("overlap")
	}
	for i := 1; i <= 3; i++ {
		a := m.recovery
		if a.attempt != i {
			t.Fatal(i)
		}
		msg := a.command(path, 0, transcript.ParseFileContext)()
		next, retry = m.Update(msg)
		m = next.(Model)
		if m.grid != grid || m.summary.TotalEstimated != 1 || (retry == nil) != (i == 3) {
			t.Fatal("retry budget", i)
		}
	}
	if !strings.Contains(m.statusMsg, "r to retry") {
		t.Fatal(m.statusMsg)
	}
	next, cmd = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	m = next.(Model)
	next, retry = m.Update(cmd())
	m = next.(Model)
	if err := os.WriteFile(path, []byte(row+row), 0600); err != nil {
		t.Fatal(err)
	}
	result := retry()
	next, _ = m.Update(result)
	m = next.(Model)
	if !m.watcherActive || m.recovery != nil || m.summary.TotalSteps != 2 || m.summary.TotalEstimated != 2 || m.grid.TotalTokens != 2 || m.selectedRecordID != 0 || m.stepByRecordID[1].Span.Offset != int64(len(row)) || len(m.stepByRecordID) != 2 {
		t.Fatal("restart")
	}
	ch := m.watcherCh
	if m.startWatcher() != nil || ch != m.watcherCh {
		t.Fatal("duplicate watcher")
	}
	if _, cmd = m.Update(result); cmd != nil {
		t.Fatal("duplicate success")
	}
	m.stopWatcher()
	for range ch {
	}
}

// Gate the cancellation arm of the timer select without waiting for wall time.
type waitGate struct {
	context.Context
	started chan struct{}
	once    sync.Once
}

func (g *waitGate) Done() <-chan struct{} {
	g.once.Do(func() { close(g.started) })
	return g.Context.Done()
}

func TestRecoveryCancellation(t *testing.T) {
	for _, mode := range []string{"switch", "wait", "quit", "retire", "runtime"} {
		t.Run(mode, func(t *testing.T) {
			m, cmd, _ := rejectedReload(t)
			success := cmd()
			m.hasPicker = true
			a := m.recovery
			var shutdown context.CancelFunc
			if mode == "runtime" {
				a.cancel()
				ctx, cancel := context.WithCancel(context.Background())
				m.opts.Runtime = ctx
				shutdown = cancel
				m.reloadAttempt(0)
				a = m.recovery
			}
			started := make(chan struct{})
			done := make(chan tea.Msg, 1)
			delay := time.Duration(0)
			if mode == "wait" {
				delay = time.Hour
				a.ctx = &waitGate{Context: a.ctx, started: started}
			}
			work := a.command(m.transcriptPath, delay, func(ctx context.Context, p string, l transcript.Limits) (*transcript.SessionSummary, error) {
				return transcript.ParseFileContext(&parseGate{Context: ctx, started: started}, p, l)
			})
			go func() { done <- work() }()
			select {
			case <-started:
			case <-done:
				t.Fatal("attempt did not enter its wait or parse")
			}
			var next tea.Model
			switch mode {
			case "retire":
				m.summary.RetireSelections()
				next = m
			case "runtime":
				shutdown()
				next = m
			case "quit":
				next, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlC})
			default:
				next, _ = m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
			}
			if <-done != nil || a.ctx.Err() == nil {
				t.Fatal("late parser")
			}
			for _, late := range []tea.Msg{success, reloadResult{attempt: a, err: os.ErrNotExist}} {
				got, c := next.(Model).Update(late)
				if c != nil || got.(Model).summary != next.(Model).summary {
					t.Fatal("late result")
				}
			}
		})
	}
}

func TestAutomaticReplay(t *testing.T) {
	m, cmd, row := rejectedReload(t)
	path := m.transcriptPath
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	next, retry := m.Update(cmd())
	m = next.(Model)
	if retry == nil {
		t.Fatal("no automatic retry")
	}
	if err := os.WriteFile(path, []byte(row+row), 0600); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual delayed command returned by Update.
	result := retry()
	next, _ = m.Update(result)
	m = next.(Model)
	if m.summary.TotalEstimated != 2 || m.summary.TotalSteps != 2 || !m.watcherActive || m.recovery != nil || m.grid.TotalTokens != 2 {
		t.Fatal("automatic recovery")
	}
	ch := m.watcherCh
	m.stopWatcher()
	for range ch {
	}
}

func TestRetiredSnapshotRepair(t *testing.T) {
	m, _, _ := rejectedReload(t)
	m.stopWatcher()
	m.summary.RetireSelections()
	cmd := m.beginRecovery()
	next, _ := m.Update(cmd())
	m = next.(Model)
	defer m.stopWatcher()
	if m.recovery != nil || m.summary.TotalSteps != 2 || m.summary.SelectionContext().Err() != nil {
		t.Fatal("retired snapshot prevented fresh parse")
	}
}

// The full event may have queued before a writer changed the file. Its hints
// cannot upgrade an unsupported production match. A later reset must revoke
// even an already completed legacy load before the UI accepts the result.
func TestQueuedCompanionHint(t *testing.T) {
	dir := t.TempDir()
	compact, full := dir+"/transcript.jsonl", dir+"/transcript_full.jsonl"
	row := `{"step_index":7,"source":"M","type":"T","content":"...","truncated_fields":["content"]}` + "\n"
	fullRow := `{"step_index":7,"source":"M","type":"T","content":"old"}` + "\n"
	save := func(path, data string) {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(compact, row)
	save(full, fullRow)
	s, e := transcript.ParseFile(compact)
	if e != nil {
		t.Fatal(e)
	}
	m := NewModel(compact, s)
	w := watcher.New(watcher.Config{TranscriptPath: compact, FullPath: full, InitialOffset: s.ParsedBytes, InitialNextID: 1})
	hint, ok := w.PollOnce()
	if !ok || len(hint.FullDeltas) != 1 {
		t.Fatal(hint)
	}
	save(full, strings.Replace(fullRow, "old", "new", 1)+fullRow)
	load := m.applyWatcherEvent(hint)
	if load == nil {
		t.Fatal("expected legacy reader")
	}
	pending := load()
	r, e := transcript.OpenResolver(context.Background(), s, full, transcript.Limits{})
	if e != nil {
		t.Fatal(e)
	}
	defer r.Retire()
	p, e := r.Resolve(context.Background(), s.Steps[0])
	if e != nil || p.Status == transcript.VerifiedFull || !errors.Is(p.Fallback, transcript.ErrMatchingUnsupported) || string(p.Raw) != strings.TrimSpace(row) {
		t.Fatal("hint promoted", e)
	}
	reset, ok := w.PollOnce()
	if !ok || !reset.FullReset || len(reset.FullDeltas) != 2 {
		t.Fatal(reset)
	}
	m.applyWatcherEvent(reset)
	next, _ := m.Update(pending)
	if next.(Model).inspectorCopyRaw != "" || next.(Model).inspectorFromFull {
		t.Fatal("obsolete payload")
	}
}

// Linux exposes the live descriptor set. On other systems the same cancellation
// and command-join checks still run in TestRecoveryCancellation.
func TestReloadDescriptorClosure(t *testing.T) {
	if _, e := os.Stat("/proc/self/fd"); e != nil {
		t.Skip("descriptor inventory unavailable")
	}
	for i := 0; i < 8; i++ {
		m, cmd, _ := rejectedReload(t)
		info, e := os.Stat(m.transcriptPath)
		if e != nil {
			t.Fatal(e)
		}
		next, _ := m.Update(cmd())
		m = next.(Model)
		ch := m.watcherCh
		m.stopWatcher()
		for range ch {
		}
		entries, e := os.ReadDir("/proc/self/fd")
		if e != nil {
			t.Fatal(e)
		}
		for _, entry := range entries {
			fd, e := os.Stat("/proc/self/fd/" + entry.Name())
			if e == nil && os.SameFile(fd, info) {
				t.Fatal("compact handle survived recovery", i)
			}
		}
	}
}
