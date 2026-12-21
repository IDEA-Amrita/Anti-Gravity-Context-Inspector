package watcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

func TestWatcherIncrementalPartialDuplicateAndTruncation(t *testing.T) {
	dir := t.TempDir()
	txPath := filepath.Join(dir, "transcript.jsonl")
	fullPath := filepath.Join(dir, "transcript_full.jsonl")

	initial := "{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"hello\"}\n"
	if err := os.WriteFile(txPath, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}

	summary, err := transcript.ParseFile(txPath)
	if err != nil {
		t.Fatal(err)
	}

	w := New(Config{
		TranscriptPath: txPath,
		InitialOffset:  summary.ParsedBytes,
		InitialNextID:  summary.TotalSteps,
	})

	// 1. No changes -> PollOnce returns false.
	if _, changed := w.PollOnce(); changed {
		t.Fatal("expected no changes initially")
	}

	// 2. Append multiple records + a partial trailing record (no newline).
	f, err := os.OpenFile(txPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	appendBatch := "{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"one\"}\n" +
		"{\"step_index\":2,\"type\":\"GENERIC\",\"content\":\"two\"}\n" +
		"{\"step_index\":3,\"type\":\"USER_IN"
	if _, err := f.WriteString(appendBatch); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	ev, changed := w.PollOnce()
	if !changed || len(ev.Appended) != 2 {
		t.Fatalf("expected 2 appended records, got changed=%v len=%d", changed, len(ev.Appended))
	}
	if ev.Appended[0].RecordID != 1 || ev.Appended[1].RecordID != 2 {
		t.Errorf("unexpected record IDs: %d, %d", ev.Appended[0].RecordID, ev.Appended[1].RecordID)
	}

	// 3. Polling again without completing partial line produces no duplicates.
	if _, changed := w.PollOnce(); changed {
		t.Fatal("expected no duplicate or premature event for partial line")
	}

	// 4. Complete the partial trailing record.
	f, err = os.OpenFile(txPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("PUT\",\"content\":\"three\"}\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	ev, changed = w.PollOnce()
	if !changed || len(ev.Appended) != 1 || ev.Appended[0].StepIndex != 3 || ev.Appended[0].RecordID != 3 {
		t.Fatalf("expected completed step 3 (RecordID 3), got %+v (changed=%v)", ev.Appended, changed)
	}

	// 5. Delayed transcript_full.jsonl arrives later.
	fullData := "{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"hello\"}\n" +
		"{\"step_index\":1,\"type\":\"PLANNER_RESPONSE\",\"content\":\"one-full\"}\n"
	if err := os.WriteFile(fullPath, []byte(fullData), 0600); err != nil {
		t.Fatal(err)
	}
	ev, changed = w.PollOnce()
	if !changed || !ev.HasFullUpdate || len(ev.FullDeltas) != 2 {
		t.Fatalf("expected delayed full update with 2 entries, got changed=%v hasFull=%v len=%d",
			changed, ev.HasFullUpdate, len(ev.FullDeltas))
	}

	// 6. File truncation triggers Reset.
	if err := os.WriteFile(txPath, []byte("{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"reset\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ev, changed = w.PollOnce()
	if !changed || !ev.Reset || ev.ResetSummary == nil || ev.ResetSummary.TotalSteps != 1 {
		t.Fatalf("expected Reset event with 1 step, got %+v (changed=%v)", ev, changed)
	}

	// 7. File replacement (atomic rename) triggers Reset even if larger.
	tmpNew := filepath.Join(dir, "new.jsonl")
	bigReset := strings.Repeat("{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"replaced\"}\n", 5)
	if err := os.WriteFile(tmpNew, []byte(bigReset), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpNew, txPath); err != nil {
		t.Fatal(err)
	}
	ev, changed = w.PollOnce()
	if !changed || !ev.Reset || ev.ResetSummary.TotalSteps != 5 {
		t.Fatalf("expected Reset on file replacement with 5 steps, got %+v (changed=%v)", ev, changed)
	}
}

func TestWatcherConcurrentAppendsAndGracefulShutdown(t *testing.T) {
	dir := t.TempDir()
	txPath := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(txPath, []byte("{\"step_index\":0,\"type\":\"USER_INPUT\",\"content\":\"init\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	summary, err := transcript.ParseFile(txPath)
	if err != nil {
		t.Fatal(err)
	}

	w := New(Config{
		TranscriptPath: txPath,
		InitialOffset:  summary.ParsedBytes,
		InitialNextID:  summary.TotalSteps,
		PollInterval:   15 * time.Millisecond,
	})

	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan UpdateEvent, 32)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		w.Run(ctx, out)
	}()

	// Concurrently append 5 records.
	for i := 1; i <= 5; i++ {
		f, err := os.OpenFile(txPath, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(f, "{\"step_index\":%d,\"type\":\"GENERIC\",\"content\":\"msg-%d\"}\n", i, i)
		_ = f.Close()
		time.Sleep(10 * time.Millisecond)
	}

	// Collect until all 5 appended records are observed or timeout.
	totalAppended := 0
	deadline := time.After(2 * time.Second)
	for totalAppended < 5 {
		select {
		case ev := <-out:
			if ev.Err != nil {
				t.Fatalf("unexpected watcher error: %v", ev.Err)
			}
			totalAppended += len(ev.Appended)
		case <-deadline:
			t.Fatalf("timed out waiting for appended records, got %d/5", totalAppended)
		}
	}

	cancel()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("watcher did not shut down gracefully on context cancel")
	}
}

func BenchmarkWatcherIncrementalAppend(b *testing.B) {
	// Baseline 200k-token (~800KB) file; measure incremental 1-record append latency.
	txPath := filepath.Join(b.TempDir(), "bench_live.jsonl")
	payload := strings.Repeat("abcdefghij", 80)
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&sb, "{\"step_index\":%d,\"type\":\"PLANNER_RESPONSE\",\"content\":%q}\n", i, payload)
	}
	if err := os.WriteFile(txPath, []byte(sb.String()), 0600); err != nil {
		b.Fatal(err)
	}
	summary, err := transcript.ParseFile(txPath)
	if err != nil {
		b.Fatal(err)
	}

	w := New(Config{
		TranscriptPath: txPath,
		InitialOffset:  summary.ParsedBytes,
		InitialNextID:  summary.TotalSteps,
	})

	line := fmt.Sprintf("{\"step_index\":9999,\"type\":\"GENERIC\",\"content\":%q}\n", payload)
	f, err := os.OpenFile(txPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := f.WriteString(line); err != nil {
			b.Fatal(err)
		}
		ev, changed := w.PollOnce()
		if !changed || len(ev.Appended) != 1 {
			b.Fatalf("expected 1 appended record, got changed=%v len=%d", changed, len(ev.Appended))
		}
	}
}
