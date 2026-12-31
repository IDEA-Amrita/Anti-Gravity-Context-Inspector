package transcript

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestWorkerGoexitUnblocksCallerAndRecovers(t *testing.T) {
	for _, stage := range []string{"compact", "fields"} {
		t.Run(stage, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			var exited atomic.Bool
			r.boundary = func(at string) {
				if at == stage && exited.CompareAndSwap(false, true) {
					runtime.Goexit()
				}
			}
			res, err := resolveWithTimeout(t, r, context.Background(), m)
			if !exited.Load() {
				t.Fatalf("expected worker to reach stage %q", stage)
			}
			if !errors.Is(err, errWorkerTerminated) || len(res.Raw) != 0 || res.Status != Compact {
				t.Fatalf("unexpected outcome after Goexit: status=%v len=%d err=%v", res.Status, len(res.Raw), err)
			}
			if stats := r.PayloadStats(); stats.Entries != 0 || stats.Bytes != 0 {
				t.Fatalf("failed worker published cache entry: %+v", stats)
			}
			if len(r.active) != 0 {
				t.Fatalf("active request leaked: %d", len(r.active))
			}
			// Subsequent valid request must succeed (verifies r.writer and capacity released).
			r.boundary = nil
			res, err = resolveWithTimeout(t, r, context.Background(), m)
			if err != nil || res.Status != VerifiedFull || string(res.Raw) != strings.TrimSpace(good) {
				t.Fatalf("subsequent valid request failed: status=%v err=%v", res.Status, err)
			}
		})
	}
}

func TestWorkerGoexitWithCancelPreservesError(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.boundary = func(stage string) {
		if stage == "fields" {
			cancel()
			runtime.Goexit()
		}
	}
	res, err := resolveWithTimeout(t, r, ctx, m)
	if !errors.Is(err, errWorkerTerminated) || !errors.Is(err, context.Canceled) || len(res.Raw) != 0 || res.Status == VerifiedFull {
		t.Fatalf("unexpected outcome: status=%v len=%d err=%v", res.Status, len(res.Raw), err)
	}
	if stats := r.PayloadStats(); stats.Entries != 0 || len(r.active) != 0 {
		t.Fatalf("unexpected leftover state: stats=%+v active=%d", stats, len(r.active))
	}
	r.boundary = nil
	res, err = resolveWithTimeout(t, r, context.Background(), m)
	if err != nil || res.Status != VerifiedFull {
		t.Fatalf("recovery request failed: %v", err)
	}
}

func TestWorkerGoexitMultipleWaitersAndCapacity(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	r.limits.Reads = 1

	entered, release := make(chan struct{}), make(chan struct{})
	var exited atomic.Bool
	r.boundary = func(stage string) {
		if stage == "publish" && exited.CompareAndSwap(false, true) {
			close(entered)
			<-release
			runtime.Goexit()
		}
	}

	ctx := context.Background()
	leader := asyncStage4(r, ctx, m)
	<-entered

	joinerGate := &waitingStage4{Context: ctx, ready: make(chan struct{})}
	joiner := asyncStage4(r, joinerGate, m)
	<-joinerGate.ready

	// Waiter for a distinct ordinal blocks on r.space (Reads == 1).
	waiterGate := &waitingStage4{Context: ctx, ready: make(chan struct{})}
	waiter := asyncStage4(r, waiterGate, r.steps[0])
	<-waiterGate.ready

	close(release)

	for _, tc := range []struct {
		name string
		ch   <-chan readOutcome
	}{{"leader", leader}, {"joiner", joiner}} {
		select {
		case out := <-tc.ch:
			if !errors.Is(out.e, errWorkerTerminated) || len(out.p.Raw) != 0 || out.p.Status == VerifiedFull {
				t.Fatalf("%s: unexpected outcome status=%v len=%d err=%v", tc.name, out.p.Status, len(out.p.Raw), out.e)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s timed out after worker Goexit", tc.name)
		}
	}

	select {
	case out := <-waiter:
		if out.e != nil || out.p.Status != VerifiedFull || string(out.p.Raw) != strings.TrimSpace(good) {
			t.Fatalf("capacity waiter failed: status=%v err=%v", out.p.Status, out.e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("capacity waiter on r.space was not woken after worker Goexit")
	}

	if len(r.active) != 0 {
		t.Fatalf("leaked active requests: %d", len(r.active))
	}
	if stats := r.PayloadStats(); stats.Entries != 1 {
		t.Fatalf("expected only waiter's valid result cached, got %+v", stats)
	}
}

func TestWorkerFinishDoesNotDeleteNewerActiveRequest(t *testing.T) {
	r, _ := setupResolver(t, good)
	key := requestKey{id: 0, hint: r.owner.fullEpoch.Load()}
	oldReq := &request{key: key, done: make(chan struct{})}
	newReq := &request{key: key, done: make(chan struct{})}
	r.owner.mu.Lock()
	r.active[key] = newReq
	r.finishRequestLocked(oldReq, errWorkerTerminated)
	stillOwned := r.active[key] == newReq
	r.owner.mu.Unlock()
	if !stillOwned {
		t.Fatal("finishRequestLocked removed newer request occupying the same key")
	}
	select {
	case <-oldReq.done:
	default:
		t.Fatal("oldReq.done was not closed")
	}
	if !errors.Is(oldReq.err, errWorkerTerminated) {
		t.Fatalf("unexpected error: %v", oldReq.err)
	}
	r.owner.mu.Lock()
	r.finishRequestLocked(newReq, nil)
	r.owner.mu.Unlock()
}

func TestWorkerGoexitConcurrentRetireAndStats(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.boundary = func(stage string) {
		if stage == "fields" {
			once.Do(func() { close(entered) })
			<-release
			runtime.Goexit()
		}
	}
	ch := asyncStage4(r, context.Background(), m)
	<-entered
	_ = r.PayloadStats()
	r.Retire()
	close(release)
	select {
	case out := <-ch:
		if !errors.Is(out.e, errWorkerTerminated) || !errors.Is(out.e, ErrRetired) || len(out.p.Raw) != 0 {
			t.Fatalf("unexpected outcome: status=%v len=%d err=%v", out.p.Status, len(out.p.Raw), out.e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Resolve timed out during concurrent Retire + worker Goexit")
	}
	if stats := r.PayloadStats(); stats.Entries != 0 || len(r.active) != 0 {
		t.Fatalf("unexpected leftover state: stats=%+v active=%d", stats, len(r.active))
	}
}

func TestWorkerPanicPropagates(t *testing.T) {
	if os.Getenv("AGCI_TEST_WORKER_PANIC") == "1" {
		r, m := setupResolver(t, good)
		r.matches = synthetic
		r.boundary = func(stage string) {
			if stage == "fields" {
				panic("agci-sentinel-worker-panic")
			}
		}
		_, _ = r.Resolve(context.Background(), m)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerPanicPropagates$")
	cmd.Env = append(os.Environ(), "AGCI_TEST_WORKER_PANIC=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("expected subprocess to crash with unrecovered panic")
	}
	if !strings.Contains(string(out), "panic: agci-sentinel-worker-panic") {
		t.Fatalf("expected original panic preserved in stderr, got:\n%s", string(out))
	}
}

func TestWorkerAbnormalFinalizationCommitEpoch(t *testing.T) {
	for _, change := range []bool{false, true} {
		name := "no_epoch_change"
		if change {
			name = "epoch_change_and_cancel"
		}
		t.Run(name, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			mustReadStage4(t, r, m)
			base, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &reentrantContext{
				Context: base,
				onErr: func(call int32) {
					if call == 4 {
						_ = r.PayloadStats()
						if change {
							(&SessionSummary{snapshot: r.owner}).ObserveFull(false)
							cancel()
						}
						runtime.Goexit()
					}
				},
			}
			res, err := resolveWithTimeout(t, r, ctx, m)
			if !errors.Is(err, errWorkerTerminated) || len(res.Raw) != 0 || res.Status == VerifiedFull {
				t.Fatalf("unexpected outcome: status=%v len=%d err=%v", res.Status, len(res.Raw), err)
			}
			if change {
				if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrFullSnapshotStale) {
					t.Fatalf("missing simultaneous cause: %v", err)
				}
				if r.PayloadStats().Entries != 0 {
					t.Fatalf("expected invalidated cache cleared after epoch change: %+v", r.PayloadStats())
				}
			} else {
				if errors.Is(err, ErrFullSnapshotStale) {
					t.Fatalf("manufactured stale error without stale evidence: %v", err)
				}
				if r.PayloadStats().Entries != 1 {
					t.Fatalf("expected valid cache entry preserved without stale evidence: %+v", r.PayloadStats())
				}
			}
			if len(r.active) != 0 {
				t.Fatalf("leaked active request: %d", len(r.active))
			}
			retry, rerr := resolveWithTimeout(t, r, context.Background(), m)
			if rerr != nil || retry.Status != VerifiedFull || string(retry.Raw) != strings.TrimSpace(good) {
				t.Fatalf("retry failed: status=%v err=%v", retry.Status, rerr)
			}
		})
	}
}

func TestWorkerAbnormalFinalizationConfirmedFullStale(t *testing.T) {
	for _, abnormal := range []bool{false, true} {
		name := "normal"
		if abnormal {
			name = "goexit_at_commit"
		}
		t.Run(name, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			mustReadStage4(t, r, m)
			var hook hookErrors
			r.boundary = func(at string) {
				if at == "fields" {
					hook.record(writeFileRaw(r.full, ""))
				}
			}
			ctx := &reentrantContext{
				Context: context.Background(),
				onErr: func(call int32) {
					if abnormal && call == 4 {
						runtime.Goexit()
					}
				},
			}
			res, err := resolveWithTimeout(t, r, ctx, m)
			hook.check(t)
			if !r.invalid || !errors.Is(err, ErrFullSnapshotStale) || !errors.Is(err, io.EOF) || len(res.Raw) != 0 || res.Status == VerifiedFull {
				t.Fatalf("confirmed stale cause lost: invalid=%v status=%v len=%d err=%v", r.invalid, res.Status, len(res.Raw), err)
			}
			if abnormal && !errors.Is(err, errWorkerTerminated) {
				t.Fatalf("missing worker termination cause: %v", err)
			}
			if r.PayloadStats().Entries != 0 || len(r.active) != 0 {
				t.Fatalf("unexpected leftover state: stats=%+v active=%d", r.PayloadStats(), len(r.active))
			}
		})
	}
}

func TestWorkerAbnormalFinalizationCompactStale(t *testing.T) {
	for _, abnormal := range []bool{false, true} {
		name := "normal"
		if abnormal {
			name = "goexit_at_commit"
		}
		t.Run(name, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			mustReadStage4(t, r, m)
			writeLog(t, r.path, "")
			ctx := &reentrantContext{
				Context: context.Background(),
				onErr: func(call int32) {
					if abnormal && call == 3 {
						runtime.Goexit()
					}
				},
			}
			res, err := resolveWithTimeout(t, r, ctx, m)
			if !errors.Is(err, ErrCompactSnapshotChanged) || len(res.Raw) != 0 || res.Status == VerifiedFull {
				t.Fatalf("compact stale cause lost: status=%v len=%d err=%v", res.Status, len(res.Raw), err)
			}
			if abnormal && !errors.Is(err, errWorkerTerminated) {
				t.Fatalf("missing worker termination cause: %v", err)
			}
			if r.PayloadStats().Entries != 0 || len(r.active) != 0 {
				t.Fatalf("compact cache invalidation lost: stats=%+v active=%d", r.PayloadStats(), len(r.active))
			}
		})
	}
}

func TestWorkerAbnormalFinalizationTransientEIOPreservesRetry(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	mustReadStage4(t, r, m)
	distinct := strings.Replace(good, ":7", ":9", 1)
	writeLog(t, r.full, good+distinct)

	var faults atomic.Int32
	faults.Store(1)
	r.prefixReader = func(f *os.File) io.ReaderAt {
		return &injectingReaderAt{
			file: f,
			onRead: func(_ []byte, _ int64) (int, error, bool) {
				if faults.Add(-1) >= 0 {
					return 0, &os.PathError{Op: "read", Path: f.Name(), Err: syscall.EIO}, true
				}
				return 0, nil, false
			},
		}
	}
	ctx := &reentrantContext{
		Context: context.Background(),
		onErr: func(call int32) {
			if call == 3 {
				runtime.Goexit()
			}
		},
	}
	res, err := resolveWithTimeout(t, r, ctx, m)
	if !errors.Is(err, errWorkerTerminated) || !errors.Is(err, ErrFullSnapshotStale) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("lost EIO/stale/termination causes: %v", err)
	}
	if len(res.Raw) != 0 || r.PayloadStats().Entries != 0 || r.invalid || !r.recheck {
		t.Fatalf("unexpected state: len=%d stats=%+v invalid=%v recheck=%v", len(res.Raw), r.PayloadStats(), r.invalid, r.recheck)
	}
	faults.Store(0)
	retry, rerr := resolveWithTimeout(t, r, context.Background(), m)
	if rerr != nil || retry.Status != VerifiedFull || string(retry.Raw) != strings.TrimSpace(good) {
		t.Fatalf("same-resolver retry after transient EIO + Goexit failed: status=%v err=%v", retry.Status, rerr)
	}
}

func TestWorkerAbnormalFinalizationSuppressesCandidateFailure(t *testing.T) {
	r, m := setupResolver(t, "")
	r.matches = synthetic
	ctx := &reentrantContext{
		Context: context.Background(),
		onErr: func(call int32) {
			if call == 3 {
				runtime.Goexit()
			}
		},
	}
	res, err := resolveWithTimeout(t, r, ctx, m)
	if !errors.Is(err, errWorkerTerminated) || errors.Is(err, ErrFullMatchMissing) || len(res.Raw) != 0 {
		t.Fatalf("candidate failure leaked on abnormal exit: err=%v len=%d", err, len(res.Raw))
	}
}
