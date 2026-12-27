package transcript

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func retiredReader(t *testing.T) *FileReader {
	t.Helper()
	r := newSyntheticReaderForFull(t, refreshTarget, Options{})
	resolveWant(t, r, nil)
	appendReviewRecord(t, r.fullPath, unrelated)
	resolveWant(t, r, ErrFullSnapshotStale)
	return r
}

func TestRefreshInterruption(t *testing.T) {
	for _, stage := range []string{"verify", "copy", "parse", "publish"} {
		for _, action := range []string{"cancel", "grow", "both"} {
			t.Run(stage+"/"+action, func(t *testing.T) {
				r := retiredReader(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				fired := false
				r.refresh.checkpoint = func(at string) {
					if stage != at || fired {
						return
					}
					fired = true
					if action != "cancel" {
						appendReviewRecord(t, r.fullPath, unrelated)
					}
					if action != "grow" {
						cancel()
					}
				}
				got, err := r.Resolve(ctx, r.Blocks()[0].Key)
				if !fired || got.Text != "" || action != "grow" && !errors.Is(err, context.Canceled) || action != "cancel" && !errors.Is(err, ErrFullSnapshotStale) {
					t.Fatalf("%s: %v %q", stage, err, got.Text)
				}
				if r.fullIndexSnapshot().status == fullIndexComplete || r.refresh.generation != 1 {
					t.Fatal("private generation leaked")
				}
				r.refresh.checkpoint = nil
				resolveWant(t, r, nil)
				want := 2
				if action != "cancel" {
					want++
				}
				if state := r.fullIndexSnapshot(); state.generation != 2 || len(state.records) != want {
					t.Fatalf("retry %+v", state)
				}
			})
		}
	}
}

func TestRefreshDuringRetrieval(t *testing.T) {
	for _, atReturn := range []bool{false, true} {
		r := retiredReader(t)
		mutate := func() { appendReviewRecord(t, r.fullPath, refreshTarget) }
		if atReturn {
			r.beforeFullReturn = mutate
		} else {
			r.beforeFullRead = mutate
		}
		resolveWant(t, r, ErrFullSnapshotStale)
		r.beforeFullReturn = nil
		r.beforeFullRead = nil
		resolveWant(t, r, ErrFullMatchAmbiguous)
	}
}

func TestRefreshConcurrent(t *testing.T) {
	for _, slots := range []int{1, 2} {
		t.Run(string(rune('0'+slots)), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			compact := strings.Replace(exactTool, "[]", `["preview"]`, 1)
			compact = strings.Replace(compact, `"tool_calls":`, `"truncated_fields":["tool_calls"],"tool_calls":`, 1)
			other := strings.Replace(refreshTarget, "7", "8", 1)
			other = strings.Replace(other, "1.00", "2.00", 1)
			base := newSyntheticReaderForFull(t, refreshTarget+other, Options{})
			r, err := newSyntheticCompositeFileReader(ctx, writeSyntheticCompact(t, compact+strings.Replace(compact, "7", "8", 1)), base.fullPath, Options{MaxConcurrentPayloadReads: slots})
			if err != nil {
				t.Fatal(err)
			}
			resolveWant(t, r, nil)
			appendReviewRecord(t, r.fullPath, strings.Replace(unrelated, "8", "9", 1))
			resolveWant(t, r, ErrFullSnapshotStale)
			entered, release := make(chan struct{}), make(chan struct{})
			scans := 0
			r.refresh.checkpoint = func(stage string) {
				if stage == "verify" {
					scans++
					if scans == 1 {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
						}
					}
				}
			}
			responses := make(chan error, 16)
			read := func(i int) {
				p, err := r.Resolve(ctx, r.Blocks()[i].Key)
				want := refreshedCalls
				if i == 1 {
					want = strings.Replace(want, "1.00", "2.00", 1)
				}
				if err == nil && p.Text != want {
					err = errors.New("wrong payload")
				}
				responses <- err
			}
			go read(0)
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			for i := 1; i < 16; i++ {
				go read(i % 2)
			}
			if p, err := r.Preview(ctx, r.Blocks()[1].Key); err != nil || p.Text != `["preview"]` {
				t.Fatal(p, err)
			}
			close(release)
			for i := 0; i < 16; i++ {
				select {
				case err := <-responses:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if scans != 1 || r.fullIndexSnapshot().generation != 2 {
				t.Fatal(scans)
			}
		})
	}
}

// Signal when select evaluates Done with a saturated gate.
type queueContext struct {
	context.Context
	entered chan struct{}
}

func (c queueContext) Done() <-chan struct{} {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestRefreshQueuedCancellation(t *testing.T) {
	for _, gateName := range []string{"payload", "full"} {
		r := retiredReader(t)
		gate := r.fullScanGate
		if gateName == "payload" {
			gate = r.previewGate
		}
		for i := 0; i < cap(gate); i++ {
			gate <- struct{}{}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		signal := make(chan struct{}, 1)
		done := make(chan error, 1)
		go func() { _, err := r.Resolve(queueContext{ctx, signal}, r.Blocks()[0].Key); done <- err }()
		select {
		case <-signal:
		case <-ctx.Done():
			cancel()
			t.Fatal("gate timeout")
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancel timeout")
		}
		for i := 0; i < cap(gate); i++ {
			<-gate
		}
		resolveWant(t, r, nil)
	}
}

func TestRefreshDescriptorReuse(t *testing.T) {
	r := retiredReader(t)
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip("descriptor count unavailable")
		}
		return len(entries)
	}
	start := count()
	for i := 0; i < 32; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		r.refresh.checkpoint = func(stage string) {
			if stage == "publish" {
				cancel()
			}
		}
		_, err := r.Resolve(ctx, r.Blocks()[0].Key)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	r.refresh.checkpoint = nil
	resolveWant(t, r, nil)
	if n := count(); n > start+2 {
		t.Fatalf("descriptor growth %d", n-start)
	}
}

func TestRefreshPoisonBeatsGrowth(t *testing.T) {
	r := newSyntheticReaderForFull(t, refreshTarget, Options{})
	resolveWant(t, r, nil)
	r.beforeFullRead = func() {
		if err := os.WriteFile(r.fullPath, []byte(unrelated+refreshTarget), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolveWant(t, r, ErrFullSnapshotStale)
	r.beforeFullRead = nil
	if r.refresh.baseline != nil {
		t.Fatal("fingerprint failure retained baseline")
	}
	appendReviewRecord(t, r.fullPath, unrelated)
	resolveWant(t, r, ErrFullSnapshotStale)
}

func TestRefreshReplacedDuringScan(t *testing.T) {
	r := retiredReader(t)
	copyPath := writeSyntheticCompact(t, refreshTarget+unrelated)
	r.refresh.checkpoint = func(stage string) {
		if stage == "publish" {
			if err := os.Rename(copyPath, r.fullPath); err != nil {
				t.Fatal(err)
			}
		}
	}
	resolveWant(t, r, ErrFullSnapshotStale)
	r.refresh.checkpoint = nil
	resolveWant(t, r, ErrFullSnapshotStale)
	fresh, err := newSyntheticCompositeFileReader(context.Background(), r.compactPath, r.fullPath, Options{})
	if err != nil {
		t.Fatal(err)
	}
	resolveWant(t, fresh, nil)
}
