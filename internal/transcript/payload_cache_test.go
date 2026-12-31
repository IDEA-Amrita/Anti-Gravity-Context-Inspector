package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func cacheResolver(t *testing.T, data string, l Limits) (*Resolver, *SessionSummary) {
	t.Helper()
	dir := t.TempDir()
	writeLog(t, dir+"/compact", data)
	s, e := ParseFile(dir + "/compact")
	if e != nil {
		t.Fatal(e)
	}
	r, e := OpenResolver(context.Background(), s, dir+"/full", l)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(r.Retire)
	return r, s
}

func mustReadStage4(t *testing.T, r *Resolver, m StepMetadata) RecordResult {
	t.Helper()
	out, e := r.Resolve(context.Background(), m)
	if e != nil || len(out.Raw) == 0 {
		t.Fatal(e)
	}
	return out
}

func TestPayloadBudgets(t *testing.T) {
	size := int64(len(strings.TrimSpace(good)))
	for _, tc := range []struct {
		name   string
		slots  int
		budget int64
		remain int
	}{
		{"entry", 2, 10000, 2}, {"bytes", 10, size * 2, 2}, {"oversize", 32, size - 1, 0}, {"disabled", -1, size, 0}, {"exact", 1, size, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := cacheResolver(t, good+good+good, Limits{CacheBytes: tc.budget, CacheEntries: tc.slots})
			for _, id := range []int{0, 1, 0, 2} {
				p := mustReadStage4(t, r, s.Steps[id])
				if p.Status != Compact || p.Fallback != nil || !bytes.Equal(p.Raw, bytes.TrimSpace([]byte(good))) {
					t.Fatal("wire")
				}
				clear(p.Raw)
				if r.payloads.bytes > tc.budget || len(r.payloads.byID) > max(tc.slots, 0) {
					t.Fatal("overspent")
				}
			}
			l := &r.payloads
			if len(l.byID) != tc.remain || l.bytes != int64(tc.remain)*size {
				t.Fatal(l.bytes, len(l.byID))
			}
			if tc.remain == 2 && (l.byID[1] != nil || l.byID[0] == nil || l.hits != 1 || l.misses != 3 || l.evictions != 1) {
				t.Fatal("LRU order")
			}
			if tc.remain == 0 && (l.hits != 0 || l.misses != 4) {
				t.Fatal("bypass")
			}
			r.Retire()
			if l.bytes != 0 || len(l.byID) != 0 {
				t.Fatal("retained after retire")
			}
		})
	}
}

func TestPhysicalIsolationStage4(t *testing.T) {
	// A small inherited prefix, a missing ordinal step and two retained DONE pairs.
	ctx := context.Background()
	for _, fork := range []string{"blue", "gold"} {
		var records strings.Builder
		for i, n := range []string{"414", "416", "417", "416", "417"} {
			row := strings.Replace(good, ":7", ":"+n, 1)
			row = strings.Replace(row, `"content":"ok"`, `"status":"DONE","created_at":"same","content":"`+fork+string(rune('a'+i))+`"`, 1)
			records.WriteString(row)
		}
		r, s := cacheResolver(t, records.String(), Limits{})
		if len(s.Steps) != 5 {
			t.Fatal("hidden history")
		}
		for pass := 0; pass < 2; pass++ {
			for i, step := range s.Steps {
				q := mustReadStage4(t, r, step)
				if step.RecordID != i || step.Status != "DONE" || !strings.Contains(string(q.Raw), fork+string(rune('a'+i))) {
					t.Fatal(i)
				}
				clear(q.Raw)
			}
		}
		if r.payloads.hits != 5 {
			t.Fatal("wrong physical identity")
		}
		other, otherS := cacheResolver(t, records.String(), Limits{})
		if _, e := other.Resolve(ctx, s.Steps[0]); !errors.Is(e, ErrSelection) {
			t.Fatal("foreign")
		}
		if _, e := r.Resolve(ctx, otherS.Steps[0]); !errors.Is(e, ErrSelection) {
			t.Fatal("wrong owner")
		}
	}
	r, s := cacheResolver(t, preview, Limits{})
	writeLog(t, r.full, good+good)
	p := mustReadStage4(t, r, s.Steps[0])
	if p.Status == VerifiedFull || !errors.Is(p.Fallback, ErrMatchingUnsupported) || len(r.payloads.byID) != 0 || !bytes.Equal(p.Raw, bytes.TrimSpace([]byte(preview))) {
		t.Fatal("unsupported")
	}
	r.matches = synthetic
	p, e := r.Resolve(ctx, s.Steps[0])
	if !errors.Is(e, ErrFullMatchAmbiguous) || p.Raw != nil || p.Status == VerifiedFull {
		t.Fatal("ambiguity", e)
	}
	if r.payloads.bytes != 0 {
		t.Fatal("ambiguous cache")
	}
}

func TestWarmPayloadChecks(t *testing.T) {
	for _, action := range []string{"replace", "shrink", "rewrite", "digest", "compact", "growth", "duplicate", "reset", "hint", "retire", "malformed"} {
		t.Run(action, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			ctx := context.Background()
			a := mustReadStage4(t, r, m)
			clear(a.Raw)
			b := mustReadStage4(t, r, m)
			if b.Status != VerifiedFull || string(b.Raw) != strings.TrimSpace(good) || r.payloads.hits != 1 {
				t.Fatal("mutable hit")
			}
			clear(b.Raw)
			old, err := os.Stat(r.full)
			if err != nil {
				t.Fatal(err)
			}
			expect := ErrFullSnapshotStale
			s := &SessionSummary{snapshot: r.owner}
			switch action {
			case "replace":
				writeLog(t, r.full+".next", good)
				if e := os.Rename(r.full+".next", r.full); e != nil {
					t.Fatal(e)
				}
			case "shrink":
				writeLog(t, r.full, "")
			case "rewrite", "digest":
				writeLog(t, r.full, strings.Replace(good, "ok", "NO", 1))
				stamp := old.ModTime()
				if action == "rewrite" {
					stamp = stamp.Add(time.Hour)
				}
				if e := os.Chtimes(r.full, stamp, stamp); e != nil {
					t.Fatal(e)
				}
			case "compact":
				writeLog(t, r.path, strings.ReplaceAll(preview+preview, "...", "123"))
				expect = ErrCompactSnapshotChanged
			case "growth":
				writeLog(t, r.full, good+strings.Replace(good, ":7", ":9", 1))
				q := mustReadStage4(t, r, m)
				if string(q.Raw) != strings.TrimSpace(good) || r.payloads.misses != 2 || r.generation.verified != int64(len(good)) {
					t.Fatal("growth")
				}
				return
			case "duplicate":
				writeLog(t, r.full, good+good)
				expect = ErrFullMatchAmbiguous
			case "reset":
				s.ObserveFull(true)
			case "hint":
				s.ObserveFull(false)
				mustReadStage4(t, r, m)
				if r.payloads.hits != 1 || r.payloads.misses != 2 {
					t.Fatal("cross-epoch")
				}
				return
			case "retire":
				s.RetireSelections()
				expect = ErrRetired
			case "malformed":
				writeLog(t, r.full, good+"{"+string(byte(10)))
				expect = ErrFullIndexIncomplete
			}
			p, e := r.Resolve(ctx, m)
			if !errors.Is(e, expect) || p.Raw != nil || p.Status == VerifiedFull {
				t.Fatal(action, e)
			}
			if action != "retire" && len(r.payloads.byID) != 0 {
				t.Fatal("old cache")
			}
		})
	}
}

type waitingStage4 struct {
	context.Context
	ready chan struct{}
	once  sync.Once
}

func (w *waitingStage4) Done() <-chan struct{} {
	w.once.Do(func() { close(w.ready) })
	return w.Context.Done()
}

type readOutcome struct {
	p RecordResult
	e error
}

func asyncStage4(r *Resolver, ctx context.Context, m StepMetadata) <-chan readOutcome {
	done := make(chan readOutcome, 1)
	go func() { p, e := r.Resolve(ctx, m); done <- readOutcome{p, e} }()
	return done
}
func TestSharedWorkLifecycle(t *testing.T) {
	for _, mode := range []string{"share", "leader", "peer", "last", "retire", "epoch", "stale", "retry"} {
		t.Run(mode, func(t *testing.T) {
			r, m := setupResolver(t, good)
			r.matches = synthetic
			ready, release := make(chan struct{}), make(chan struct{})
			var count atomic.Int32
			r.boundary = func(stage string) {
				if stage == "publish" && count.Add(1) == 1 {
					close(ready)
					<-release
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := asyncStage4(r, ctx, m)
			<-ready
			other, stop := context.WithCancel(context.Background())
			defer stop()
			gate := &waitingStage4{Context: other, ready: make(chan struct{})}
			second := asyncStage4(r, gate, m)
			<-gate.ready
			var gone readOutcome
			switch mode {
			case "leader":
				cancel()
				gone = <-first
			case "peer":
				stop()
				gone = <-second
			case "last":
				stop()
				gone = <-second
				cancel()
			case "retire":
				r.Retire()
			case "epoch":
				(&SessionSummary{snapshot: r.owner}).ObserveFull(false)
			case "stale":
				writeLog(t, r.full, good+good)
			case "retry":
				cancel()
				gone = <-first
				stop()
			}
			close(release)
			if mode == "leader" || mode == "peer" || mode == "last" || mode == "retry" {
				if !errors.Is(gone.e, context.Canceled) || gone.p.Raw != nil {
					t.Fatal("cancelled response")
				}
			}
			switch mode {
			case "share":
				one, two := <-first, <-second
				clear(one.p.Raw)
				if one.e != nil || two.e != nil || string(two.p.Raw) != strings.TrimSpace(good) {
					t.Fatal("aliasing")
				}
			case "leader":
				if v := <-second; v.e != nil || v.p.Status != VerifiedFull {
					t.Fatal(v.e)
				}
			case "peer":
				if v := <-first; v.e != nil || v.p.Status != VerifiedFull {
					t.Fatal(v.e)
				}
			case "last", "retry":
				remain := first
				if mode == "retry" {
					remain = second
				}
				if v := <-remain; !errors.Is(v.e, context.Canceled) || v.p.Raw != nil || r.payloads.bytes != 0 {
					t.Fatal("abandoned", v.e)
				}
				mustReadStage4(t, r, m)
			default:
				want := ErrFullSnapshotStale
				if mode == "retire" {
					want = ErrRetired
				}
				for _, ch := range []<-chan readOutcome{first, second} {
					v := <-ch
					if !errors.Is(v.e, want) || v.p.Raw != nil || r.payloads.bytes != 0 {
						t.Fatal("late work", v.e)
					}
				}
			}
			if count.Load() != 1 && mode != "last" && mode != "retry" {
				t.Fatal("redundant work", count.Load())
			}
			if len(r.active) != 0 {
				t.Fatal("leaked operation")
			}
		})
	}
}

func TestDistinctRecordsStage4(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	r.limits.Reads = 1
	block, unlock := make(chan struct{}), make(chan struct{})
	var workers atomic.Int32
	r.boundary = func(s string) {
		if s == "selected" && workers.Add(1) == 1 {
			close(block)
			<-unlock
		}
	}
	first := asyncStage4(r, context.Background(), m)
	<-block
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := r.Resolve(ctx, r.steps[0]); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	second := asyncStage4(r, context.Background(), r.steps[0])
	close(unlock)
	for _, done := range []<-chan readOutcome{first, second} {
		if v := <-done; v.e != nil {
			t.Fatal(v.e)
		}
	}
	if workers.Load() != 2 || len(r.payloads.byID) != 2 {
		t.Fatal("cross ordinal")
	}
}

func TestPayloadLifecycleHandles(t *testing.T) {
	before, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("procfs required")
	}
	n := runtime.NumGoroutine()
	for i := 0; i < 24; i++ {
		r, m := setupResolver(t, good)
		r.matches = synthetic
		mustReadStage4(t, r, m)
		mustReadStage4(t, r, m)
		r.Retire()
		if len(r.active) != 0 || len(r.payloads.byID) != 0 {
			t.Fatal("leak")
		}
	}
	runtime.GC()
	after, e := os.ReadDir("/proc/self/fd")
	if e != nil || len(after) > len(before)+2 || runtime.NumGoroutine() > n+4 {
		t.Fatal("lifecycle", e, len(before), len(after), n, runtime.NumGoroutine())
	}
}

func TestProductionCompactSingleFlight(t *testing.T) {
	r, s := cacheResolver(t, good+good, Limits{Reads: 1})
	first, unblock := make(chan struct{}), make(chan struct{})
	var scans atomic.Int32
	r.boundary = func(stage string) {
		if stage == "compact" && scans.Add(1) == 1 {
			close(first)
			<-unblock
		}
	}
	ctx := context.Background()
	a := asyncStage4(r, ctx, s.Steps[0])
	<-first
	joiner := &waitingStage4{Context: ctx, ready: make(chan struct{})}
	b := asyncStage4(r, joiner, s.Steps[0])
	<-joiner.ready
	// A forged selection must be rejected even if its RecordID is busy.
	tampered := s.Steps[0]
	tampered.StepIndex++
	if q, e := r.Resolve(ctx, tampered); !errors.Is(e, ErrSelection) || q.Raw != nil {
		t.Fatal("joined forged ordinal")
	}
	other := asyncStage4(r, ctx, s.Steps[1])
	close(unblock)
	x, y, z := <-a, <-b, <-other
	clear(x.p.Raw)
	if x.e != nil || y.e != nil || z.e != nil || string(y.p.Raw) != strings.TrimSpace(good) || string(z.p.Raw) != strings.TrimSpace(good) || scans.Load() != 2 {
		t.Fatal("sharing")
	}
	stable := r.PayloadStats()
	if stable.Misses != 2 || stable.Entries != 2 || stable.EstimatedEntryBytes <= 0 {
		t.Fatal(stable)
	}
	mustReadStage4(t, r, s.Steps[0])
	if r.PayloadStats().Hits != 1 {
		t.Fatal("missing compact hit")
	}
	old := s.Steps[0]
	s.RetireSelections()
	if p, e := r.Resolve(ctx, old); !errors.Is(e, ErrRetired) || p.Raw != nil || r.PayloadStats().Bytes != 0 {
		t.Fatal("retirement", e)
	}
}

func TestFullPayloadBypassAndSessions(t *testing.T) {
	for _, label := range []string{"forkA", "forkB"} {
		p := strings.Replace(good, "ok", label, 1)
		r, s := cacheResolver(t, preview, Limits{})
		writeLog(t, r.full, p)
		r.matches = synthetic
		for i := 0; i < 2; i++ {
			q := mustReadStage4(t, r, s.Steps[0])
			if q.Status != VerifiedFull || string(q.Raw) != strings.TrimSpace(p) {
				t.Fatal("foreign selection")
			}
			clear(q.Raw)
		}
		if r.PayloadStats().Hits != 1 {
			t.Fatal("separate session")
		}
	}
	r, s := cacheResolver(t, preview, Limits{CacheBytes: 3})
	r.matches = synthetic
	step := s.Steps[0]
	ctx := context.Background()
	if p, e := r.Resolve(ctx, step); !errors.Is(e, os.ErrNotExist) || p.Raw != nil {
		t.Fatal(e)
	}
	writeLog(t, r.full, good)
	for i := 0; i < 2; i++ {
		mustReadStage4(t, r, step)
	}
	if a := r.PayloadStats(); a.Bytes != 0 || a.Entries != 0 || a.Hits != 0 || a.Misses != 2 {
		t.Fatal(a)
	}
}

func TestCacheAuthorityCheckpoints(t *testing.T) {
	for _, stage := range []string{"selected", "fields", "owner", "retire", "cancel", "cancel_and_overwrite", "remove"} {
		t.Run(stage, func(t *testing.T) {
			if stage == "remove" && runtime.GOOS == "windows" {
				t.Skip("Windows os.Open omits FILE_SHARE_DELETE; open companion file cannot be unlinked while held open")
			}
			r, step := setupResolver(t, good)
			r.matches = synthetic
			mustReadStage4(t, r, step)
			before := r.PayloadStats()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := ErrFullSnapshotStale
			if stage == "cancel" {
				want = context.Canceled
			}
			if stage == "retire" {
				want = ErrRetired
			}
			var hook hookErrors
			r.boundary = func(at string) {
				if at != "fields" && stage != "selected" || stage == "selected" && at != "selected" {
					return
				}
				switch stage {
				case "retire":
					r.Retire()
				case "cancel":
					cancel()
				case "owner":
					(&SessionSummary{snapshot: r.owner}).RetireSelections()
				case "cancel_and_overwrite":
					cancel()
					hook.record(writeFileRaw(r.full, ""))
				case "remove":
					cancel()
					hook.record(os.Remove(r.full))
				default:
					old, e := os.Stat(r.full)
					if e != nil {
						hook.record(e)
						return
					}
					if e = writeFileRaw(r.full, strings.Replace(good, "ok", "NO", 1)); e != nil {
						hook.record(e)
						return
					}
					hook.record(os.Chtimes(r.full, old.ModTime(), old.ModTime()))
				}
			}
			if stage == "owner" {
				want = ErrRetired
			}
			p, e := r.Resolve(ctx, step)
			hook.check(t)
			if !errors.Is(e, want) || len(p.Raw) > 0 || p.Status == VerifiedFull {
				t.Fatal(stage, e)
			}
			if stage == "cancel_and_overwrite" && !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			if stage == "remove" && (!errors.Is(e, os.ErrNotExist) || !errors.Is(e, context.Canceled)) {
				t.Fatal(e)
			}
			after := r.PayloadStats()
			if after.Hits != before.Hits || stage != "cancel" && after.Bytes != 0 {
				t.Fatal("failed hit published", after)
			}
			r.boundary = nil
			if stage == "cancel" {
				mustReadStage4(t, r, step)
			}
		})
	}
}

func TestIncrementalPayloadValidation(t *testing.T) {
	r, s := cacheResolver(t, good, Limits{})
	record := s.Steps[0]
	mustReadStage4(t, r, record)
	next, err := ParseAppend([]byte(good), s.ParsedBytes, 1)
	if err != nil {
		t.Fatal(err)
	}
	writeLog(t, r.path, good+good)
	info, err := os.Stat(r.path)
	if err != nil {
		t.Fatal(err)
	}
	s.Steps = append(s.Steps, next)
	s.ParsedBytes = info.Size()
	if err = s.AdvanceSnapshot(info); err != nil {
		t.Fatal(err)
	}
	if p, e := r.Resolve(context.Background(), record); !errors.Is(e, ErrRetired) || p.Raw != nil || r.PayloadStats().Entries != 0 {
		t.Fatal("carryover")
	}
	fresh, e := OpenResolver(context.Background(), s, "", Limits{})
	if e != nil {
		t.Fatal(e)
	}
	defer fresh.Retire()
	if _, e = fresh.Resolve(context.Background(), record); !errors.Is(e, ErrSelection) {
		t.Fatal(e)
	}
	mustReadStage4(t, fresh, s.Steps[0])
	if fresh.PayloadStats().Hits != 0 {
		t.Fatal("ordinal reuse")
	}
}

func TestDecodeOptimizationAgreement(t *testing.T) {
	for _, n := range []int{1022, 1023, 1024, 1025, 2046, 2047} {
		for _, tail := range []string{"é", "語", "🚀", string([]byte{0xf0, 0x80, 0x81}), string([]byte{0x80})} {
			b := []byte(strings.Repeat("a", n) + tail + "end")
			ok, e := validUTF8Context(context.Background(), b)
			if e != nil || ok != utf8.Valid(b) {
				t.Fatal(n, e)
			}
		}
	}
	for _, header := range []string{
		`{"step_index":11,"source":"A","type":"B"}`,
		`{"step_\u0069ndex":12,"source":"A\u0062","type":"\uD83D\uDE80","thinking":"deep"}`,
		`{"step_index":-3,"type":"A","source":"B","tool_calls":[{"args":{"type":"B","type":"C"}}]}`,
	} {
		b := []byte(header)
		obj, e := validateDepth(context.Background(), b, 64)
		if e != nil {
			t.Fatal(e)
		}
		before := identity{}
		if e = json.Unmarshal(b, &before); e != nil {
			t.Fatal(e)
		}
		got, e := readIdentity(b, obj, true)
		clear(b)
		if e != nil || *got.Step != *before.Step || got.Source != before.Source || got.Type != before.Type {
			t.Fatal("projection drift", e)
		}
	}
	for _, suffix := range []string{`,"\u0073ource":"X"`, `,"step_\u0069ndex":7`} {
		b := []byte(strings.TrimSuffix(strings.TrimSpace(good), "}") + suffix + "}")
		if _, e := parseRecordObject(b); e == nil {
			t.Fatal("escaped duplicate")
		}
	}
}

func BenchmarkStage4Payload(b *testing.B) {
	for _, size := range []int{256, 256 << 10} {
		for _, entries := range []int{-1, 64} {
			b.Run(fmt.Sprintf("bytes=%d/entries=%d", size, entries), func(b *testing.B) {
				log := strings.Replace(good, "ok", strings.Repeat("a", size), 1)
				r, m := setupResolver(b, log)
				r.matches = synthetic
				r.limits.CacheEntries = entries
				ctx := context.Background()
				q, e := r.Resolve(ctx, m)
				if e != nil || string(q.Raw) != strings.TrimSpace(log) {
					b.Fatal(e)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					v, e := r.Resolve(ctx, m)
					if e != nil || v.Status != VerifiedFull || !bytes.Equal(v.Raw, q.Raw) {
						b.Fatal("changed")
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(r.PayloadStats().Hits), "hits")
			})
		}
	}
}

func TestTransientObservationStage4(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	mustReadStage4(t, r, m)
	dir := filepath.Dir(r.full)
	if e := os.Chmod(dir, 0600); e != nil {
		t.Skip(e)
	}
	defer os.Chmod(dir, 0700)
	if _, e := os.Stat(r.full); !errors.Is(e, os.ErrPermission) {
		t.Skip("requires ordinary directory search permissions")
	}
	v, e := r.Resolve(context.Background(), m)
	if e2 := os.Chmod(dir, 0700); e2 != nil {
		t.Fatal(e2)
	}
	if e == nil || v.Raw != nil || r.PayloadStats().Bytes != 0 {
		t.Fatal(e)
	}
	// The compact path is in the same directory. Fail only the full
	// observation now, then demand prefix authentication on retry.
	mustReadStage4(t, r, m)
	var checkpoints atomic.Int32
	r.boundary = func(stage string) {
		switch stage {
		case "fields":
			if e := os.Chmod(dir, 0600); e != nil {
				t.Error(e)
			}
		case "prefix":
			checkpoints.Add(1)
		}
	}
	v, e = r.Resolve(context.Background(), m)
	if e2 := os.Chmod(dir, 0700); e2 != nil {
		t.Fatal(e2)
	}
	if !errors.Is(e, ErrFullSnapshotStale) || !errors.Is(e, os.ErrPermission) || v.Raw != nil || r.PayloadStats().Bytes != 0 {
		t.Fatal("lost observation", e)
	}
	r.boundary = func(stage string) {
		if stage == "prefix" {
			checkpoints.Add(1)
		}
	}
	mustReadStage4(t, r, m)
	if checkpoints.Load() == 0 {
		t.Fatal("authority restored without prefix read")
	}
}

func TestCacheRejectsUnsupportedAndMalformed(t *testing.T) {
	for _, bad := range []string{preview, strings.Replace(good, `"ok"`, "true", 1), strings.Replace(good, `"content":"ok"`, `"content":"ok","tool_calls":[{"args":false}]`, 1), "{" + string(byte(10))} {
		r, m := setupResolver(t, bad)
		r.matches = synthetic
		for i := 0; i < 2; i++ {
			p, e := r.Resolve(context.Background(), m)
			if e == nil || len(p.Raw) != 0 || p.Status == VerifiedFull || r.PayloadStats().Entries != 0 {
				t.Fatal("rejected entry admitted", e)
			}
		}
	}
}

func TestSnapshotRetirementAfterHit(t *testing.T) {
	r, s := cacheResolver(t, preview, Limits{})
	writeLog(t, r.full, good)
	r.matches = synthetic
	m := s.Steps[0]
	mustReadStage4(t, r, m)
	r.boundary = func(point string) {
		if point == "fields" {
			s.ObserveFull(true)
		}
	}
	p, e := r.Resolve(context.Background(), m)
	if !errors.Is(e, ErrFullSnapshotStale) || p.Raw != nil || r.PayloadStats().Entries != 0 {
		t.Fatal(e)
	}
	fresh, err := OpenResolver(context.Background(), s, r.full, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Retire()
	fresh.matches = synthetic
	mustReadStage4(t, fresh, m)
	if fresh.PayloadStats().Hits != 0 {
		t.Fatal("resolver isolation")
	}
}

func TestCompanionAuthorityOnDuplicateReplay(t *testing.T) {
	left := strings.Replace(preview, ":7", ":416", 1)
	right := strings.Replace(preview, ":7", ":417", 1)
	base := strings.Replace(good, ":7", ":414", 1)
	log := base + left + right + left + right
	for _, variant := range []string{"red", "tan"} {
		r, s := cacheResolver(t, log, Limits{})
		// Only a test predicate: matching authority cannot be inferred from order.
		r.matches = synthetic
		a := strings.Replace(strings.Replace(good, ":7", ":416", 1), "ok", variant, 1)
		b := strings.Replace(good, ":7", ":417", 1)
		writeLog(t, r.full, base+a+b)
		for _, id := range []int{1, 3, 1, 3} {
			v := mustReadStage4(t, r, s.Steps[id])
			if string(v.Raw) != strings.TrimSpace(a) {
				t.Fatal("session contamination")
			}
		}
		if r.PayloadStats().Entries != 2 {
			t.Fatal("duplicate logical key collapsed")
		}
		writeLog(t, r.full, base+a+b+strings.Replace(a, variant, "new", 1)+b)
		for _, id := range []int{1, 2, 3, 4} {
			p, e := r.Resolve(context.Background(), s.Steps[id])
			if !errors.Is(e, ErrFullMatchAmbiguous) || len(p.Raw) > 0 || p.Status == VerifiedFull {
				t.Fatal("replay authority", e)
			}
		}
		if r.PayloadStats().Entries != 0 {
			t.Fatal("stale recovery")
		}
	}
}

func TestImmutableWarmSelection(t *testing.T) {
	r, s := cacheResolver(t, good, Limits{})
	m := s.Steps[0]
	mustReadStage4(t, r, m)
	m.EstimatedTokens += 91
	mustReadStage4(t, r, m)
	if r.PayloadStats().Hits != 1 {
		t.Fatal("mutable weight broke identity")
	}
	m.Model = "foreign authority"
	out, e := r.Resolve(context.Background(), m)
	if !errors.Is(e, ErrSelection) || len(out.Raw) != 0 || r.PayloadStats().Hits != 1 {
		t.Fatal("seal bypass")
	}
}

func TestCompleteArgumentsStage4(t *testing.T) {
	for _, typed := range []string{`[{"name":"call","args":{"v":1,"v":2}},{}]`, `[{"args":{"v":1e999}}]`, `[{"args":false,"args":{}}]`, `[{"name":null}]`, `[{"args":{"s":[1,{}],"s":[]}}]`, `[{"args":{"a":0},"args":1}]`} {
		data := strings.Replace(good, `"content":"ok"`, `"content":"ok","tool_calls":`+typed, 1)
		r, m := setupResolver(t, data)
		r.matches = synthetic
		if validateCalls(context.Background(), []byte(typed)) != nil {
			for range 2 {
				result, err := r.Resolve(context.Background(), m)
				if !errors.Is(err, ErrFullFieldType) || len(result.Raw) > 0 || r.PayloadStats().Entries != 0 {
					t.Fatal("unselected authority", err)
				}
			}
			continue
		}
		for range 2 {
			p := mustReadStage4(t, r, m)
			requireConsumer(t, p.Raw, "content")
			if string(p.Raw) != strings.TrimSpace(data) {
				t.Fatal("wire bytes")
			}
		}
		if r.PayloadStats().Hits != 1 {
			t.Fatal("not retained")
		}
	}
}
