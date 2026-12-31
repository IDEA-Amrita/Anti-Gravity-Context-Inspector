package transcript

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type hookErrors struct {
	mu  sync.Mutex
	err error
}

func (h *hookErrors) record(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	h.err = errors.Join(h.err, err)
	h.mu.Unlock()
}

func (h *hookErrors) check(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	err := h.err
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

func writeFileRaw(p, data string) error {
	return os.WriteFile(p, []byte(data), 0600)
}

const good = `{"step_index":7,"source":"M","type":"T","content":"ok"}` + "\n"
const preview = `{"step_index":7,"source":"M","type":"T","content":"...","truncated_fields":["content"]}` + "\n"

func writeLog(t testing.TB, p, data string) {
	t.Helper()
	if e := os.WriteFile(p, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
}

func setupResolver(t testing.TB, data string) (*Resolver, StepMetadata) {
	d := t.TempDir()
	writeLog(t, d+"/c", preview+preview)
	writeLog(t, d+"/f", data)
	s, e := ParseFile(d + "/c")
	if e != nil {
		t.Fatal(e)
	}
	r, e := OpenResolver(context.Background(), s, d+"/f", Limits{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(r.Retire)
	return r, s.Steps[1]
}

func synthetic(m StepMetadata, i identity) bool {
	return i.Step != nil && *i.Step == m.StepIndex && i.Source == m.Source && i.Type == m.Type
}

func assertRejected(t *testing.T, p RecordResult, e, want error) {
	t.Helper()
	if p.Raw != nil || p.Status == VerifiedFull || !errors.Is(e, want) {
		t.Fatalf("invalid rejection %v want %v", e, want)
	}
	for _, x := range []error{ErrFullMatchMissing, ErrFullMatchAmbiguous, ErrFullFieldMissing, ErrFullFieldTruncated} {
		if errors.Is(e, x) {
			t.Fatalf("leaked %v", x)
		}
	}
}

func TestGenerationIsolation(t *testing.T) {
	for _, tc := range []struct {
		data string
		want error
	}{
		{"", ErrFullMatchMissing}, {good + good, ErrFullMatchAmbiguous}, {strings.Replace(good, "content", "other", 1), ErrFullFieldMissing}, {preview, ErrFullFieldTruncated}, {good, nil},
	} {
		r, m := setupResolver(t, tc.data)
		r.matches = synthetic
		p, e := r.Resolve(context.Background(), m)
		if e != tc.want || tc.want == nil && string(p.Raw) != strings.TrimSpace(good) || tc.want != nil && len(p.Raw) != 0 {
			t.Fatalf("stable outcome %v want %v", e, tc.want)
		}
		t.Run("cancel_and_overwrite_while_open", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			replacement := ""
			if tc.data == "" {
				replacement = good
			}
			var hook hookErrors
			r.boundary = func(stage string) {
				if stage == "fields" {
					cancel()
					hook.record(writeFileRaw(r.full, replacement))
				}
			}
			p, e := r.Resolve(ctx, m)
			hook.check(t)
			assertRejected(t, p, e, ErrFullSnapshotStale)
			if !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
		})
		t.Run("cancel_and_remove_while_open", func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("Windows os.Open omits FILE_SHARE_DELETE; open companion file cannot be unlinked while held open")
			}
			r2, m2 := setupResolver(t, tc.data)
			r2.matches = synthetic
			if _, e := r2.Resolve(context.Background(), m2); e != tc.want {
				t.Fatalf("stable outcome %v want %v", e, tc.want)
			}
			ctx, cancel := context.WithCancel(context.Background())
			var hook hookErrors
			r2.boundary = func(stage string) {
				if stage == "fields" {
					cancel()
					hook.record(os.Remove(r2.full))
				}
			}
			p, e := r2.Resolve(ctx, m2)
			hook.check(t)
			assertRejected(t, p, e, ErrFullSnapshotStale)
			if !errors.Is(e, os.ErrNotExist) || !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
		})
	}
}

func TestSelectionContract(t *testing.T) {
	r, m := setupResolver(t, good)
	p, e := r.Resolve(context.Background(), m)
	if e != nil || string(p.Raw) != strings.TrimSpace(preview) || p.Status != Compact || !errors.Is(p.Fallback, ErrMatchingUnsupported) {
		t.Fatal(e)
	}
	_, foreign := setupResolver(t, good)
	bad := m
	bad.Span.Offset++
	for _, x := range []StepMetadata{foreign, bad, {RecordID: -1}} {
		p, e = r.Resolve(context.Background(), x)
		assertRejected(t, p, e, ErrSelection)
	}
	writeLog(t, r.path, preview+preview+good)
	if _, e = r.Resolve(context.Background(), m); e != nil {
		t.Fatal(e)
	}
	writeLog(t, r.path, strings.ReplaceAll(preview+preview, "...", "bad"))
	p, e = r.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrCompactSnapshotChanged)
	r.Retire()
	p, e = r.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrRetired)
}

func TestGenerationGrowth(t *testing.T) {
	ctx := context.Background()
	other := strings.Replace(good, "M", "X", 1)
	for _, data := range []string{other, strings.Replace(good, "T", "X", 1), other + strings.TrimSuffix(good, "\n") + "\r", ""} {
		r, m := setupResolver(t, data)
		r.matches = synthetic
		_, e := r.Resolve(ctx, m)
		if e != ErrFullMatchMissing && e != ErrFullIndexIncomplete {
			t.Fatal(e)
		}
		writeLog(t, r.full, strings.TrimSuffix(data, "\r")+map[bool]string{true: "\r\n", false: good}[strings.HasSuffix(data, "\r")])
		p, e := r.Resolve(ctx, m)
		if e != nil || string(p.Raw) != strings.TrimSpace(good) || p.Status != VerifiedFull {
			t.Fatal(e)
		}
		b, _ := os.ReadFile(r.full)
		writeLog(t, r.full, string(b)+good)
		if _, e = r.Resolve(ctx, m); e != ErrFullMatchAmbiguous {
			t.Fatal(e)
		}
	}
}

func TestGenerationMutation(t *testing.T) {
	for _, mode := range []string{"replace", "replace_between_opens", "rewrite", "shrink", "retire", "append", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "replace" && runtime.GOOS == "windows" {
				t.Skip("Windows os.Open omits FILE_SHARE_DELETE; companion file cannot be replaced via rename while held open")
			}
			r, m := setupResolver(t, good)
			r.matches = synthetic
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if _, e := r.Resolve(ctx, m); e != nil {
				t.Fatal(e)
			}
			want := ErrFullSnapshotStale
			if mode == "cancel" {
				writeLog(t, r.full, good+good)
				want = context.Canceled
			}
			if mode == "retire" {
				want = ErrRetired
			}
			if mode == "replace_between_opens" {
				writeLog(t, r.full+"2", good)
				if e := os.Rename(r.full+"2", r.full); e != nil {
					t.Fatal(e)
				}
				p, e := r.Resolve(context.Background(), m)
				assertRejected(t, p, e, ErrFullSnapshotStale)
				p, e = r.Resolve(context.Background(), m)
				assertRejected(t, p, e, ErrFullSnapshotStale)
				return
			}
			var hook hookErrors
			r.boundary = func(stage string) {
				if mode == "cancel" && stage == "prefix" {
					cancel()
				}
				if stage != "selected" {
					return
				}
				switch mode {
				case "replace":
					if e := writeFileRaw(r.full+"2", good); e != nil {
						hook.record(e)
						return
					}
					hook.record(os.Rename(r.full+"2", r.full))
				case "rewrite":
					if e := writeFileRaw(r.full, strings.Replace(good, "ok", "NO", 1)); e != nil {
						hook.record(e)
						return
					}
					now := time.Now().Add(time.Hour)
					hook.record(os.Chtimes(r.full, now, now))
				case "shrink":
					hook.record(writeFileRaw(r.full, ""))
				case "retire":
					r.Retire()
				case "append":
					hook.record(writeFileRaw(r.full, good+good))
				}
			}
			p, e := r.Resolve(ctx, m)
			hook.check(t)
			assertRejected(t, p, e, want)
			r.boundary = nil
			if mode == "cancel" || mode == "append" {
				if _, e = r.Resolve(context.Background(), m); e != ErrFullMatchAmbiguous {
					t.Fatal(e)
				}
			} else {
				p, e = r.Resolve(context.Background(), m)
				assertRejected(t, p, e, want)
			}
		})
	}
}

func TestResolverParallel(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, e := r.Resolve(context.Background(), m)
			if e != nil || string(p.Raw) != strings.TrimSpace(good) {
				t.Error("parallel read failed")
			}
		}()
	}
	wg.Wait()
}

func BenchmarkVerifiedRefresh(b *testing.B) {
	for _, n := range []int{1000, 10000, 50000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			r, m := setupResolver(b, strings.Repeat(strings.Replace(good, "M", "X", 1), n-1))
			r.matches = synthetic
			ctx := context.Background()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				r.generation = nil
				writeLog(b, r.full, strings.Repeat(strings.Replace(good, "M", "X", 1), n-1))
				if _, e := r.Resolve(ctx, m); e != ErrFullMatchMissing {
					b.Fatal(e)
				}
				f, e := os.OpenFile(r.full, os.O_APPEND|os.O_WRONLY, 0)
				if e != nil {
					b.Fatal(e)
				}
				_, e = f.WriteString(good)
				f.Close()
				if e != nil {
					b.Fatal(e)
				}
				b.StartTimer()
				if _, e = r.Resolve(ctx, m); e != nil {
					b.Fatal(e)
				}
				b.ReportMetric(float64(r.generation.verified), "verified-B")
				b.ReportMetric(float64(r.generation.parsed), "parsed-B")
			}
		})
	}
}

func TestRejectedBuildPrecedence(t *testing.T) {
	for _, resource := range []bool{false, true} {
		r, m := setupResolver(t, "bad\n")
		r.matches = synthetic
		if resource {
			r.limits.FullBytes = 1
		}
		var hook hookErrors
		r.boundary = func(stage string) {
			if stage == "publish" {
				hook.record(writeFileRaw(r.full, good))
			}
		}
		p, e := r.Resolve(context.Background(), m)
		hook.check(t)
		assertRejected(t, p, e, ErrFullSnapshotStale)
		if errors.Is(e, ErrFullIndexIncomplete) || errors.Is(e, ErrFullRecordTooLarge) || r.generation != nil {
			t.Fatal(e)
		}
	}
}

func TestLifecycleHints(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	s := &SessionSummary{FilePath: r.path, snapshot: r.owner, Steps: slices.Clone(r.steps)}
	r.boundary = func(stage string) {
		if stage == "fields" {
			s.ObserveFull(false)
		}
	}
	p, e := r.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrFullSnapshotStale)
	r.boundary = nil
	if _, e = r.Resolve(context.Background(), m); e != nil {
		t.Fatal(e)
	}
	s.ObserveFull(true)
	p, e = r.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrFullSnapshotStale)
	writeLog(t, r.path, preview+preview+good)
	meta, e := ParseAppend([]byte(good), int64(len(preview)*2), 2)
	if e != nil {
		t.Fatal(e)
	}
	s.Steps = append(s.Steps, meta)
	info, e := os.Stat(r.path)
	if e != nil {
		t.Fatal(e)
	}
	s.ParsedBytes = info.Size()
	if e = s.AdvanceSnapshot(info); e != nil {
		t.Fatal(e)
	}
	p, e = r.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrRetired)
	next, e := OpenResolver(context.Background(), s, r.full, Limits{})
	if e != nil {
		t.Fatal(e)
	}
	defer next.Retire()
	p, e = next.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrSelection)
	p, e = next.Resolve(context.Background(), s.Steps[2])
	if e != nil || string(p.Raw) != strings.TrimSpace(good) {
		t.Fatal(e)
	}
}

func TestConcurrentRejection(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ready, done := make(chan struct{}), make(chan struct{})
	r.boundary = func(s string) {
		if s == "selected" {
			close(ready)
			<-done
		}
	}
	go func() {
		<-ready
		defer close(done)
		if err := os.WriteFile(r.full, []byte(strings.Replace(good, "ok", "NO", 1)), 0600); err != nil {
			t.Error(err)
		}
	}()
	p, e := r.Resolve(context.Background(), m)
	assertRejected(t, p, e, ErrFullSnapshotStale)
}

func TestLateArrivalAndReplay(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	if e := os.Remove(r.full); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	p, e := r.Resolve(ctx, m)
	assertRejected(t, p, e, os.ErrNotExist)
	other := strings.Replace(good, "M", "X", 1)
	writeLog(t, r.full, other+good+"{")
	p, e = r.Resolve(ctx, m)
	assertRejected(t, p, e, ErrFullIndexIncomplete)
	writeLog(t, r.full, other+good+other)
	p, e = r.Resolve(ctx, m)
	if e != nil || string(p.Raw) != strings.TrimSpace(good) || r.generation.parsed != int64(len(other)) {
		t.Fatal(e)
	}
}

func TestResolverBounds(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ctx := context.Background()
	for _, tc := range []struct {
		l    Limits
		want error
	}{{Limits{FullBytes: 4}, ErrFullRecordTooLarge}, {Limits{SnapshotBytes: 1}, ErrFullSnapshotLimit}, {Limits{MetadataBytes: 64}, ErrFullIndexLimit}} {
		r.limits = tc.l.defaults()
		p, e := r.Resolve(ctx, m)
		assertRejected(t, p, e, tc.want)
	}
	if _, e := ParseFileContext(ctx, r.path, Limits{Records: 1}); !errors.Is(e, ErrCompactRecordLimit) {
		t.Fatal(e)
	}
	if _, e := ParseFileContext(ctx, r.path, Limits{Depth: 1}); !errors.Is(e, ErrJSONNestingLimit) {
		t.Fatal(e)
	}
}

func TestRepeatedFailedRefreshDescriptors(t *testing.T) {
	r, m := setupResolver(t, "bad\n")
	r.matches = synthetic
	before, e := os.ReadDir("/proc/self/fd")
	if e != nil {
		t.Skip("requires procfs")
	}
	for i := 0; i < 100; i++ {
		if _, e := r.Resolve(context.Background(), m); !errors.Is(e, ErrFullIndexIncomplete) {
			t.Fatal(e)
		}
	}
	after, e := os.ReadDir("/proc/self/fd")
	if e != nil || len(after) > len(before)+1 {
		t.Fatal("descriptor growth")
	}
}

func TestNoPublicationAfterSessionRetirement(t *testing.T) {
	r, m := setupResolver(t, good)
	r.matches = synthetic
	ready, release := make(chan struct{}), make(chan struct{})
	r.boundary = func(stage string) {
		if stage == "publish" {
			close(ready)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() {
		p, e := r.Resolve(context.Background(), m)
		if p.Raw != nil {
			t.Error("payload leaked")
		}
		done <- e
	}()
	<-ready
	r.owner.cancel()
	close(release)
	if e := <-done; !errors.Is(e, ErrRetired) || r.generation != nil {
		t.Fatal(e)
	}
}

func TestVerifiedPrefixAndCardinality(t *testing.T) {
	for _, rewrite := range []bool{false, true} {
		r, m := setupResolver(t, good)
		r.matches = synthetic
		ctx := context.Background()
		if _, e := r.Resolve(ctx, m); e != nil {
			t.Fatal(e)
		}
		other := strings.Replace(good, "M", "X", 1)
		if rewrite {
			writeLog(t, r.full, other+good)
			p, e := r.Resolve(ctx, m)
			assertRejected(t, p, e, ErrFullSnapshotStale)
		} else {
			writeLog(t, r.full, good+other+good)
			if _, e := r.Resolve(ctx, m); e != ErrFullMatchAmbiguous {
				t.Fatal(e)
			}
		}
	}
}
func TestReorderedUnique(t *testing.T) {
	other := strings.Replace(good, "M", "X", 1)
	for _, data := range []string{other + good, good + other} {
		r, m := setupResolver(t, data)
		r.matches = synthetic
		p, e := r.Resolve(context.Background(), m)
		if e != nil || string(p.Raw) != strings.TrimSpace(good) {
			t.Fatal(e)
		}
	}
}
