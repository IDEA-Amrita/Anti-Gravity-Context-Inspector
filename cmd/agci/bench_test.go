package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/matrix"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/tui"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

func generateSyntheticTranscript(b *testing.B, dir string, numSteps int) string {
	b.Helper()
	txPath := filepath.Join(dir, "transcript.jsonl")
	payload := strings.Repeat("abcdefghij", 80) // 800 bytes ~= 200 estimated tokens
	var sb strings.Builder
	sb.Grow(numSteps * 980)
	for i := 0; i < numSteps; i++ {
		fmt.Fprintf(&sb,
			`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T04:00:34Z","model":"gemini-helium-high","input_tokens":%d,"output_tokens":200,"content":%q}`+"\n",
			i, (i+1)*200, payload,
		)
	}
	if err := os.WriteFile(txPath, []byte(sb.String()), 0600); err != nil {
		b.Fatal(err)
	}
	return txPath
}

func BenchmarkEndToEndInit(b *testing.B) {
	scales := []struct {
		name  string
		steps int
	}{
		{"10k_tokens", 50},
		{"50k_tokens", 250},
		{"200k_tokens", 1000},
		{"500k_tokens", 2500},
		{"1000k_tokens", 5000},
	}

	for _, sc := range scales {
		b.Run(sc.name, func(b *testing.B) {
			txPath := generateSyntheticTranscript(b, b.TempDir(), sc.steps)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				summary, err := transcript.ParseFile(txPath)
				if err != nil {
					b.Fatal(err)
				}
				m := tui.NewModelWithOptions(txPath, summary, tui.Options{})
				if m.View() == "" {
					b.Fatal("empty view")
				}
			}
		})
	}
}

func BenchmarkFullTranscriptIndexing200k(b *testing.B) {
	txPath := generateSyntheticTranscript(b, b.TempDir(), 1000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx, err := transcript.BuildFullIndex(txPath)
		if err != nil || len(idx.ByRecordID) != 1000 {
			b.Fatalf("BuildFullIndex failed: %v", err)
		}
	}
}

func BenchmarkMatrix200k(b *testing.B) {
	txPath := generateSyntheticTranscript(b, b.TempDir(), 1000)
	summary, err := transcript.ParseFile(txPath)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g := matrix.BuildGrid(summary, matrix.Config{Width: 40, MaxCells: 1000})
		if len(g.Cells) == 0 {
			b.Fatal("empty grid")
		}
	}
}

func BenchmarkLiveDetectionToUpdate200k(b *testing.B) {
	dir := b.TempDir()
	txPath := generateSyntheticTranscript(b, dir, 1000)
	summary, err := transcript.ParseFile(txPath)
	if err != nil {
		b.Fatal(err)
	}
	m := tui.NewModelWithOptions(txPath, summary, tui.Options{Live: true})
	w := watcher.New(watcher.Config{
		TranscriptPath: txPath,
		InitialOffset:  summary.ParsedBytes,
		InitialNextID:  summary.TotalSteps,
	})

	payload := strings.Repeat("abcdefghij", 80)
	line := fmt.Sprintf(`{"step_index":9999,"source":"MODEL","type":"GENERIC","content":%q}`+"\n", payload)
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
			b.Fatalf("expected 1 appended record, got changed=%v", changed)
		}
		next, _ := m.Update(tui.WatcherEventMsg{Event: ev})
		m = next.(tui.Model)
	}
}
