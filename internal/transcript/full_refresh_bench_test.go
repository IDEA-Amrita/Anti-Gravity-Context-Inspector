package transcript

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

type refreshWork struct {
	name        string
	count, size int
}

var workloads = []refreshWork{{"1k", 1000, 0}, {"10k", 10000, 0}, {"50k", 50000, 0}, {"16MiB", 10000, 16 << 20}, {"128MiB", 50000, 128 << 20}}

// Baseline and rebuild use identical bytes except for the explicitly
// excluded append. Stream preparation so fixture generation stays bounded.
func prepareRefresh(b *testing.B, w refreshWork, mode string) (*FileReader, string) {
	b.Helper()
	dir := b.TempDir()
	compact, full := filepath.Join(dir, "compact"), filepath.Join(dir, "full")
	keyLine := strings.Replace(exactTool, `"tool_calls":[]`, `"truncated_fields":["tool_calls"],"tool_calls":[]`, 1)
	if err := os.WriteFile(compact, []byte(keyLine), 0600); err != nil {
		b.Fatal(err)
	}
	f, e := os.Create(full)
	if e != nil {
		b.Fatal(e)
	}
	defer f.Close()
	out := bufio.NewWriter(f)
	line := unrelated
	if w.size > 0 {
		line = strings.TrimSuffix(line, "\n") + strings.Repeat(" ", w.size/w.count-len(line)) + "\n"
	}
	extra := ""
	switch mode {
	case "one", "rebuild", "replace", "preview":
		extra = line
	case "many", "rebuild100":
		extra = strings.Repeat(line, 100)
	case "pending", "replayRebuild":
		extra = "\n"
	case "tiny":
		extra = strings.Repeat(line, 16)
	}
	out.WriteString(refreshTarget)
	n := w.count - 1 - strings.Count(extra, "\n")
	for i := 0; i < n; i++ {
		out.WriteString(line)
	}
	if mode == "pending" || mode == "replayRebuild" {
		out.WriteString(strings.TrimSuffix(unrelated, "\n") + strings.Repeat(" ", (4<<20)-len(unrelated)))
	}
	if mode == "rebuild" || mode == "replace" || mode == "rebuild100" || mode == "replayRebuild" {
		out.WriteString(extra)
		extra = ""
	}
	if err := out.Flush(); err != nil {
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	r, err := newSyntheticCompositeFileReader(context.Background(), compact, full, Options{})
	if err != nil {
		b.Fatal(err)
	}
	return r, extra
}

func benchIndex(b *testing.B, r *FileReader) *fullIndexState {
	b.Helper()
	s, e := r.ensureFullIndex(context.Background())
	if e != nil && s == nil {
		b.Fatal(e)
	}
	return s
}

func BenchmarkRefresh(b *testing.B) {
	for _, w := range workloads {
		for _, mode := range []string{"initial", "one", "many", "verify", "rebuild", "rebuild100", "replace", "warm", "pending", "replayRebuild", "tiny", "preview"} {
			if (mode == "pending" || mode == "tiny" || mode == "replayRebuild") && w.name != "10k" {
				continue
			}
			b.Run(w.name+"/"+mode, func(b *testing.B) {
				b.StopTimer()
				b.ReportAllocs()
				if b.N != 1 {
					b.Fatal("use -benchtime=1x and -count for independent input samples")
				}
				ctx := context.Background()
				var verified, parsed, reads, frames, published int64
				var samples []int64
				for iteration := 0; iteration < b.N; iteration++ {
					r, extra := prepareRefresh(b, w, mode)
					key := r.Blocks()[0].Key
					if mode == "initial" || mode == "rebuild" || mode == "rebuild100" || mode == "replayRebuild" || mode == "replace" {
						compact, path := r.compactPath, r.fullPath
						if mode == "replace" {
							if err := os.Rename(path, path+".new"); err != nil {
								b.Fatal(err)
							}
							if err := os.WriteFile(path, []byte(exactTool), 0600); err != nil {
								b.Fatal(err)
							}
							benchIndex(b, r)
							if err := os.Rename(path+".new", path); err != nil {
								b.Fatal(err)
							}
							if _, err := r.ensureFullIndex(ctx); !errors.Is(err, ErrFullSnapshotStale) {
								b.Fatal(err)
							}
						}
						b.StartTimer()
						if mode == "replace" {
							var err error
							r, err = newSyntheticCompositeFileReader(ctx, compact, path, Options{})
							if err != nil {
								b.Fatal(err)
							}
						}
						s := benchIndex(b, r)
						b.StopTimer()
						if len(s.records) != w.count || s.err != nil {
							b.Fatal(len(s.records), s.err)
						}
						parsed += s.parsedBytes
						frames += int64(s.parsedFrames)
						published++
						reads += s.parsedBytes
						if mode == "replace" {
							reads += r.compactInfo.Size()
						}
						continue
					}
					base := benchIndex(b, r)
					if mode == "verify" {
						f, err := os.Open(r.fullPath)
						if err != nil {
							b.Fatal(err)
						}
						b.StartTimer()
						err = r.verifyPrefix(ctx, f, base, sha256.New())
						b.StopTimer()
						f.Close()
						if err != nil {
							b.Fatal(err)
						}
						verified += base.snapshotSize
						reads += base.snapshotSize
						continue
					}
					if mode == "warm" {
						b.StartTimer()
						p, err := r.Resolve(ctx, key)
						b.StopTimer()
						if err != nil || p.Text != refreshedCalls {
							b.Fatal(p, err)
						}
						reads += 2*r.records[0].length + base.records[0].length
						continue
					}
					rounds := 1
					if mode == "tiny" {
						rounds = 16
					}
					for j := 0; j < rounds; j++ {
						chunk := extra
						if rounds > 1 {
							chunk = extra[:len(extra)/rounds]
						}
						f, err := os.OpenFile(r.fullPath, os.O_WRONLY|os.O_APPEND, 0)
						if err != nil {
							b.Fatal(err)
						}
						_, err = f.WriteString(chunk)
						closeErr := f.Close()
						if err != nil || closeErr != nil {
							b.Fatal(err, closeErr)
						}
						if base.status == fullIndexComplete {
							if _, err := r.ensureFullIndex(ctx); !errors.Is(err, ErrFullSnapshotStale) {
								b.Fatal(err)
							}
						}
						if mode == "preview" {
							samples = append(samples, benchPreviews(b, r, key)...)
							reads += int64(100) * r.records[0].length
						} else {
							b.StartTimer()
							benchIndex(b, r)
							b.StopTimer()
						}
						base = r.fullIndexSnapshot()
						if base.err != nil || base.generation != uint64(j+2) {
							b.Fatal(base.err)
						}
						verified += base.verifiedBytes
						parsed += base.parsedBytes
						reads += base.verifiedBytes + base.parsedBytes
						frames += int64(base.parsedFrames)
						published++
					}
					if len(base.records) != w.count {
						b.Fatal(len(base.records))
					}
				}
				if len(samples) > 0 {
					sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
					for _, p := range []int{50, 95, 99, 100} {
						b.ReportMetric(float64(samples[(len(samples)*p-1)/100]), fmt.Sprintf("p%d-ns", p))
					}
				}
				for k, v := range map[string]int64{"verified-B": verified, "parsed-B": parsed, "read-B": reads, "frames": frames, "gens": published} {
					b.ReportMetric(float64(v)/float64(b.N), k)
				}
			})
		}
	}
}

func benchPreviews(b *testing.B, r *FileReader, key BlockKey) []int64 {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ready, release := make(chan struct{}), make(chan struct{})
	first := true
	r.refresh.checkpoint = func(stage string) {
		if stage == "verify" && first {
			select {
			case ready <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
			first = false
		}
	}
	finished := make(chan error, 1)
	go func() { _, err := r.ensureFullIndex(ctx); finished <- err }()
	select {
	case <-ready:
	case <-ctx.Done():
		b.Fatal(ctx.Err())
	}
	samples := make([]int64, 100)
	b.StartTimer()
	for i := range samples {
		start := time.Now()
		_, err := r.Preview(ctx, key)
		samples[i] = time.Since(start).Nanoseconds()
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			b.Fatal(err)
		}
	case <-ctx.Done():
		b.Fatal(ctx.Err())
	}
	return samples
}

// Run separately with -benchtime=1x. Sample live plus uncollected heap.
func BenchmarkGenerationHeap(b *testing.B) {
	for _, w := range workloads {
		b.Run(w.name, func(b *testing.B) {
			b.StopTimer()
			if b.N != 1 {
				b.Fatal("use -benchtime=1x")
			}
			r, extra := prepareRefresh(b, w, "one")
			base := benchIndex(b, r)
			f, err := os.OpenFile(r.fullPath, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				b.Fatal(err)
			}
			if _, err = f.WriteString(extra); err != nil {
				b.Fatal(err)
			}
			if err := f.Close(); err != nil {
				b.Fatal(err)
			}
			if _, err := r.ensureFullIndex(context.Background()); !errors.Is(err, ErrFullSnapshotStale) {
				b.Fatal(err)
			}
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			start, high := m.HeapAlloc, m.HeapAlloc
			r.refresh.checkpoint = func(stage string) {
				if stage == "copy" || stage == "publish" || stage == "parse" {
					runtime.ReadMemStats(&m)
					high = max(high, m.HeapAlloc)
				}
			}
			next := benchIndex(b, r)
			runtime.KeepAlive(base)
			runtime.KeepAlive(next)
			b.ReportMetric(float64(start), "baseline-B")
			b.ReportMetric(float64(high), "sampled-B")
		})
	}
}

func BenchmarkSuffixParse(b *testing.B) {
	for _, count := range []int{1, 100} {
		data := []byte(strings.Repeat(unrelated, count))
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			ctx := context.Background()
			opts, err := (Options{}).withDefaults()
			if err != nil {
				b.Fatal(err)
			}
			for i := 0; i < b.N; i++ {
				builder := fullIndexBuilder{ctx: ctx, opts: opts, profile: syntheticCompositeProfile{}, state: fullIndexState{status: fullIndexComplete}}
				if err := streamJSONLRange(ctx, bytes.NewReader(data), 0, opts.MaxFullRecordBytes, ErrFullRecordTooLarge, "bench", builder.visit); err != nil || len(builder.state.records) != count {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(data)), "parsed-B")
		})
	}
}
