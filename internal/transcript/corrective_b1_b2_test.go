package transcript

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type reentrantContext struct {
	context.Context
	onErr func(call int32)
	calls atomic.Int32
}

func (c *reentrantContext) Err() error {
	n := c.calls.Add(1)
	if c.onErr != nil {
		c.onErr(n)
	}
	return c.Context.Err()
}

func resolveWithTimeout(t *testing.T, r *Resolver, ctx context.Context, m StepMetadata) (RecordResult, error) {
	t.Helper()
	type outcome struct {
		res RecordResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		res, err := r.Resolve(ctx, m)
		ch <- outcome{res, err}
	}()
	select {
	case out := <-ch:
		return out.res, out.err
	case <-time.After(2 * time.Second):
		t.Fatal("Resolve timed out (possible deadlock)")
		return RecordResult{}, nil
	}
}

func TestReentrantContextJoinFallback(t *testing.T) {
	r, m := setupResolver(t, good)
	// Production fallback path: r.matches == nil.
	ctx := &reentrantContext{
		Context: context.Background(),
		onErr:   func(int32) { _ = r.PayloadStats() },
	}
	res, err := resolveWithTimeout(t, r, ctx, m)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Status != Compact || !errors.Is(res.Fallback, ErrMatchingUnsupported) {
		t.Fatalf("unexpected result: status=%v fallback=%v", res.Status, res.Fallback)
	}
	if string(res.Raw) != strings.TrimSpace(preview) {
		t.Fatalf("unexpected payload: %q", string(res.Raw))
	}
	if ctx.calls.Load() < 2 {
		t.Fatalf("expected reentrant Err() to be called across Resolve and join, got %d", ctx.calls.Load())
	}
	if r.PayloadStats().Entries != 0 {
		t.Fatalf("fallback must not cache entries: %+v", r.PayloadStats())
	}
}

func TestReentrantContextRetiredJoin(t *testing.T) {
	r, m := setupResolver(t, good)
	r.Retire()
	base, cancel := context.WithCancel(context.Background())
	cancel()
	ctx := &reentrantContext{
		Context: base,
		onErr:   func(int32) { _ = r.PayloadStats() },
	}
	res, err := resolveWithTimeout(t, r, ctx, m)
	if !errors.Is(err, ErrRetired) || !errors.Is(err, context.Canceled) || len(res.Raw) != 0 {
		t.Fatalf("unexpected retired outcome: res=%v err=%v", res, err)
	}
}

func TestReentrantContextPublishAndCommit(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ctx := &reentrantContext{
		Context: context.Background(),
		onErr:   func(int32) { _ = r.PayloadStats() },
	}
	res, err := resolveWithTimeout(t, r, ctx, m)
	if err != nil || res.Status != VerifiedFull || string(res.Raw) != strings.TrimSpace(good) {
		t.Fatalf("unexpected result: status=%v err=%v raw=%q", res.Status, err, string(res.Raw))
	}
	// Resolve (1), join (2), recoverRecord lockWithInterest (3), runRequest lockWithInterest (4), await checks.
	if ctx.calls.Load() < 4 {
		t.Fatalf("expected Err() at admission and both commit points, got %d", ctx.calls.Load())
	}
	if stats := r.PayloadStats(); stats.Entries != 1 {
		t.Fatalf("expected 1 cached entry, got %+v", stats)
	}
}

func TestReentrantContextCancelAtCheckpoint(t *testing.T) {
	for _, stage := range []string{"publish", "fields"} {
		t.Run(stage, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			base, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &reentrantContext{
				Context: base,
				onErr:   func(int32) { _ = r.PayloadStats() },
			}
			r.boundary = func(at string) {
				if at == stage {
					cancel()
				}
			}
			res, err := resolveWithTimeout(t, r, ctx, m)
			if !errors.Is(err, context.Canceled) || len(res.Raw) != 0 || res.Status == VerifiedFull {
				t.Fatalf("stage %s: unexpected result status=%v err=%v raw=%q", stage, res.Status, err, string(res.Raw))
			}
			if stats := r.PayloadStats(); stats.Entries != 0 || stats.Bytes != 0 {
				t.Fatalf("stage %s: cached entry published after cancel: %+v", stage, stats)
			}
			if stage == "publish" && r.generation != nil {
				t.Fatal("generation published after synchronous cancel at publish")
			}
		})
	}
}

func TestReentrantContextSideEffectsFromErr(t *testing.T) {
	for _, mode := range []string{"retire", "epoch", "stale"} {
		t.Run(mode, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			s := &SessionSummary{snapshot: r.owner}
			var hook hookErrors
			var triggered atomic.Bool
			base, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &reentrantContext{
				Context: base,
				onErr: func(call int32) {
					_ = r.PayloadStats()
					// Call 1 = Resolve, call 2 = join, call 3 = recoverRecord lockWithInterest.
					if call == 3 && triggered.CompareAndSwap(false, true) {
						switch mode {
						case "retire":
							r.Retire()
						case "epoch":
							s.ObserveFull(false)
						case "stale":
							hook.record(writeFileRaw(r.full, good+good))
							s.ObserveFull(false)
							cancel()
						}
					}
				},
			}
			res, err := resolveWithTimeout(t, r, ctx, m)
			hook.check(t)
			want := ErrFullSnapshotStale
			if mode == "retire" {
				want = ErrRetired
			}
			if !triggered.Load() {
				t.Fatal("expected side effect inside lockWithInterest")
			}
			if !errors.Is(err, want) || len(res.Raw) != 0 || res.Status == VerifiedFull {
				t.Fatalf("mode %s: unexpected status=%v err=%v", mode, res.Status, err)
			}
			if mode == "stale" && !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled alongside stale error: %v", err)
			}
			if r.generation != nil || r.PayloadStats().Entries != 0 {
				t.Fatalf("mode %s: unexpected publication gen=%v stats=%+v", mode, r.generation, r.PayloadStats())
			}
		})
	}
}

func TestReentrantContextMultiSubscriberConcurrent(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ready, release := make(chan struct{}), make(chan struct{})
	var hits atomic.Int32
	r.boundary = func(stage string) {
		if stage == "publish" && hits.Add(1) == 1 {
			close(ready)
			<-release
		}
	}
	const peers = 6
	var wg sync.WaitGroup
	errs := make([]error, peers)
	raws := make([][]byte, peers)
	cancels := make([]context.CancelFunc, peers)
	ctxs := make([]*reentrantContext, peers)
	for i := range peers {
		base, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		defer cancel()
		ctxs[i] = &reentrantContext{
			Context: base,
			onErr:   func(int32) { _ = r.PayloadStats() },
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		res, err := r.Resolve(ctxs[0], m)
		raws[0], errs[0] = res.Raw, err
	}()
	<-ready
	for i := 1; i < peers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := r.Resolve(ctxs[i], m)
			raws[i], errs[i] = res.Raw, err
		}()
	}
	// Cancel a subset of participants before releasing the worker.
	time.Sleep(15 * time.Millisecond)
	cancels[0]()
	cancels[2]()
	close(release)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent reentrant resolution deadlocked")
	}
	for _, i := range []int{0, 2} {
		if !errors.Is(errs[i], context.Canceled) || len(raws[i]) != 0 {
			t.Fatalf("cancelled peer %d: err=%v rawLen=%d", i, errs[i], len(raws[i]))
		}
	}
	for _, i := range []int{1, 3, 4, 5} {
		if errs[i] != nil || string(raws[i]) != strings.TrimSpace(good) {
			t.Fatalf("live peer %d: err=%v raw=%q", i, errs[i], string(raws[i]))
		}
		clear(raws[i])
	}
	if len(r.active) != 0 {
		t.Fatalf("leaked active requests: %d", len(r.active))
	}
}

type injectingReaderAt struct {
	file   *os.File
	onRead func(p []byte, off int64) (int, error, bool)
}

func (i *injectingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if i.onRead != nil {
		if n, err, handled := i.onRead(p, off); handled {
			return n, err
		}
	}
	return i.file.ReadAt(p, off)
}

func TestPrefixTransientEIOGrowthAndRetry(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ctx := context.Background()
	p, err := r.Resolve(ctx, m)
	if err != nil || p.Status != VerifiedFull || r.PayloadStats().Entries != 1 {
		t.Fatalf("warm failed: %v %+v", err, r.PayloadStats())
	}
	distinct := strings.Replace(good, ":7", ":9", 1)
	writeLog(t, r.full, good+distinct)

	var faults atomic.Int32
	faults.Store(1)
	var prefixCheckpoints atomic.Int32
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
	r.boundary = func(stage string) {
		if stage == "prefix" {
			prefixCheckpoints.Add(1)
		}
	}

	p, err = r.Resolve(ctx, m)
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, ErrFullSnapshotStale) {
		t.Fatalf("expected EIO + stale classification, got %v", err)
	}
	if len(p.Raw) != 0 || p.Status == VerifiedFull {
		t.Fatalf("failed verification returned payload: status=%v len=%d", p.Status, len(p.Raw))
	}
	if stats := r.PayloadStats(); stats.Entries != 0 || stats.Bytes != 0 {
		t.Fatalf("failed verification kept cache entries: %+v", stats)
	}
	if r.invalid || !r.recheck {
		t.Fatalf("unexpected resolver flags after transient EIO: invalid=%v recheck=%v", r.invalid, r.recheck)
	}

	faults.Store(0)
	prefixCheckpoints.Store(0)
	p, err = r.Resolve(context.Background(), m)
	if err != nil || p.Status != VerifiedFull || string(p.Raw) != strings.TrimSpace(good) {
		t.Fatalf("retry after cleared EIO failed: status=%v err=%v", p.Status, err)
	}
	if prefixCheckpoints.Load() == 0 {
		t.Fatal("retry succeeded without prefix verification")
	}
	if r.recheck || r.invalid {
		t.Fatalf("expected healthy flags after retry: invalid=%v recheck=%v", r.invalid, r.recheck)
	}
	if r.generation.verified != int64(len(good)) || r.generation.parsed != int64(len(distinct)) {
		t.Fatalf("unexpected generation accounting: verified=%d parsed=%d", r.generation.verified, r.generation.parsed)
	}
	if stats := r.PayloadStats(); stats.Entries != 1 {
		t.Fatalf("expected 1 cached entry after retry, got %+v", stats)
	}
}

func TestPrefixTransientEIOSameSizeRecheckAndRetry(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ctx := context.Background()
	if _, err := r.Resolve(ctx, m); err != nil {
		t.Fatal(err)
	}
	// Simulate a prior transient metadata failure requiring same-size recheck.
	r.discardPayloads()
	r.recheck = true

	var faults atomic.Int32
	faults.Store(1)
	var prefixCheckpoints atomic.Int32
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
	r.boundary = func(stage string) {
		if stage == "prefix" {
			prefixCheckpoints.Add(1)
		}
	}

	p, err := r.Resolve(ctx, m)
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, ErrFullSnapshotStale) || len(p.Raw) != 0 || p.Status == VerifiedFull {
		t.Fatalf("unexpected same-size EIO outcome: status=%v err=%v", p.Status, err)
	}
	if r.invalid || !r.recheck || r.PayloadStats().Entries != 0 {
		t.Fatalf("unexpected state after same-size EIO: invalid=%v recheck=%v stats=%+v", r.invalid, r.recheck, r.PayloadStats())
	}

	faults.Store(0)
	prefixCheckpoints.Store(0)
	p, err = r.Resolve(context.Background(), m)
	if err != nil || p.Status != VerifiedFull || string(p.Raw) != strings.TrimSpace(good) {
		t.Fatalf("same-size retry failed: status=%v err=%v", p.Status, err)
	}
	if prefixCheckpoints.Load() == 0 || r.recheck || r.PayloadStats().Entries != 1 {
		t.Fatalf("expected prefix verification and clean recovery: checkpoints=%d recheck=%v stats=%+v", prefixCheckpoints.Load(), r.recheck, r.PayloadStats())
	}
}

func TestPrefixRepeatedEIOAndEventualRetry(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ctx := context.Background()
	if _, err := r.Resolve(ctx, m); err != nil {
		t.Fatal(err)
	}
	distinct := strings.Replace(good, ":7", ":9", 1)
	writeLog(t, r.full, good+distinct)

	var faults atomic.Int32
	faults.Store(3)
	var prefixCheckpoints atomic.Int32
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
	r.boundary = func(stage string) {
		if stage == "prefix" {
			prefixCheckpoints.Add(1)
		}
	}
	for i := range 3 {
		p, err := r.Resolve(context.Background(), m)
		if !errors.Is(err, syscall.EIO) || !errors.Is(err, ErrFullSnapshotStale) || len(p.Raw) != 0 || r.PayloadStats().Entries != 0 || r.invalid {
			t.Fatalf("attempt %d: err=%v len=%d invalid=%v stats=%+v", i+1, err, len(p.Raw), r.invalid, r.PayloadStats())
		}
	}
	p, err := r.Resolve(context.Background(), m)
	if err != nil || p.Status != VerifiedFull || string(p.Raw) != strings.TrimSpace(good) || prefixCheckpoints.Load() == 0 {
		t.Fatalf("eventual retry failed: err=%v status=%v checkpoints=%d", err, p.Status, prefixCheckpoints.Load())
	}
}

func TestPrefixEIOFollowedByConfirmedMutations(t *testing.T) {
	for _, mode := range []string{"replace", "shrink_to_prev", "shrink_to_zero", "rewrite", "digest", "eof", "unexpected_eof"} {
		t.Run(mode, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			ctx := context.Background()
			if _, err := r.Resolve(ctx, m); err != nil {
				t.Fatal(err)
			}
			distinct := strings.Replace(good, ":7", ":9", 1)
			writeLog(t, r.full, good+distinct)
			grown, err := os.Stat(r.full)
			if err != nil {
				t.Fatal(err)
			}

			var inject atomic.Int32
			var injectErr error
			inject.Store(1)
			injectErr = &os.PathError{Op: "read", Path: r.full, Err: syscall.EIO}
			r.prefixReader = func(f *os.File) io.ReaderAt {
				return &injectingReaderAt{
					file: f,
					onRead: func(_ []byte, _ int64) (int, error, bool) {
						if inject.Add(-1) >= 0 {
							return 0, injectErr, true
						}
						return 0, nil, false
					},
				}
			}

			p, err := r.Resolve(ctx, m)
			if !errors.Is(err, syscall.EIO) || len(p.Raw) != 0 || r.invalid {
				t.Fatalf("initial EIO failed unexpectedly: err=%v invalid=%v", err, r.invalid)
			}

			switch mode {
			case "replace":
				writeLog(t, r.full+".next", good+distinct)
				if e := os.Rename(r.full+".next", r.full); e != nil {
					t.Fatal(e)
				}
			case "shrink_to_prev":
				writeLog(t, r.full, good)
			case "shrink_to_zero":
				writeLog(t, r.full, "")
			case "rewrite", "digest":
				writeLog(t, r.full, strings.Replace(good, "ok", "NO", 1)+distinct)
				stamp := grown.ModTime()
				if mode == "rewrite" {
					stamp = stamp.Add(time.Hour)
				}
				if e := os.Chtimes(r.full, stamp, stamp); e != nil {
					t.Fatal(e)
				}
			case "eof":
				injectErr = io.EOF
				inject.Store(1)
			case "unexpected_eof":
				injectErr = io.ErrUnexpectedEOF
				inject.Store(1)
			}

			p, err = r.Resolve(context.Background(), m)
			if !errors.Is(err, ErrFullSnapshotStale) || len(p.Raw) != 0 || r.PayloadStats().Entries != 0 {
				t.Fatalf("mode %s: expected stale rejection, got err=%v len=%d", mode, err, len(p.Raw))
			}
			if !r.invalid || r.generation != nil {
				t.Fatalf("mode %s: expected permanent poisoning, got invalid=%v gen=%v", mode, r.invalid, r.generation)
			}
			// Subsequent retry remains permanently poisoned.
			inject.Store(0)
			if mode == "eof" || mode == "unexpected_eof" {
				p, err = r.Resolve(context.Background(), m)
				if !errors.Is(err, ErrFullSnapshotStale) || len(p.Raw) != 0 || !r.invalid {
					t.Fatalf("mode %s: expected resolver to stay poisoned, got err=%v invalid=%v", mode, err, r.invalid)
				}
			}
		})
	}
}

func TestPrefixEIOConcurrentCancellationAndRetirement(t *testing.T) {
	for _, mode := range []string{"cancel_with_eio", "retire_with_eio", "pure_cancel"} {
		t.Run(mode, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			if _, err := r.Resolve(context.Background(), m); err != nil {
				t.Fatal(err)
			}
			distinct := strings.Replace(good, ":7", ":9", 1)
			writeLog(t, r.full, good+distinct)

			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			r.prefixReader = func(f *os.File) io.ReaderAt {
				return &injectingReaderAt{
					file: f,
					onRead: func(_ []byte, _ int64) (int, error, bool) {
						if mode == "pure_cancel" {
							return 0, nil, false
						}
						hit := false
						once.Do(func() { hit = true; close(entered) })
						if hit {
							<-release
							return 0, &os.PathError{Op: "read", Path: f.Name(), Err: syscall.EIO}, true
						}
						return 0, nil, false
					},
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "pure_cancel" {
				r.boundary = func(stage string) {
					if stage == "prefix" {
						cancel()
					}
				}
				p, err := resolveWithTimeout(t, r, ctx, m)
				if !errors.Is(err, context.Canceled) || len(p.Raw) != 0 || r.invalid {
					t.Fatalf("pure_cancel: err=%v len=%d invalid=%v", err, len(p.Raw), r.invalid)
				}
				r.boundary = nil
				p, err = resolveWithTimeout(t, r, context.Background(), m)
				if err != nil || p.Status != VerifiedFull {
					t.Fatalf("pure_cancel retry failed: %v", err)
				}
				return
			}

			done := make(chan readOutcome, 1)
			go func() {
				p, err := r.Resolve(ctx, m)
				done <- readOutcome{p, err}
			}()
			<-entered
			// Resolver stats must remain responsive while prefix read is blocked.
			_ = r.PayloadStats()
			if mode == "cancel_with_eio" {
				cancel()
			} else {
				r.Retire()
			}
			close(release)
			var res readOutcome
			select {
			case res = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("blocked resolve did not exit promptly")
			}
			if len(res.p.Raw) != 0 || res.p.Status == VerifiedFull || r.PayloadStats().Entries != 0 {
				t.Fatalf("mode %s: leaked payload or cache entry: status=%v stats=%+v", mode, res.p.Status, r.PayloadStats())
			}
			if !errors.Is(res.e, syscall.EIO) {
				t.Fatalf("mode %s: lost EIO classification: %v", mode, res.e)
			}
			if mode == "cancel_with_eio" {
				if !errors.Is(res.e, context.Canceled) {
					t.Fatalf("lost context.Canceled: %v", res.e)
				}
				p, err := resolveWithTimeout(t, r, context.Background(), m)
				if err != nil || p.Status != VerifiedFull {
					t.Fatalf("retry after cancel+EIO failed: %v", err)
				}
			} else {
				if !errors.Is(res.e, ErrRetired) {
					t.Fatalf("lost ErrRetired: %v", res.e)
				}
				p, err := resolveWithTimeout(t, r, context.Background(), m)
				if !errors.Is(err, ErrRetired) || len(p.Raw) != 0 {
					t.Fatalf("retired resolver did not stay retired: %v", err)
				}
			}
		})
	}
}
