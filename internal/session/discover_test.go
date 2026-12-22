package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDiscoverOrderingAndLayouts(t *testing.T) {
	root := t.TempDir()

	// Session A: standard .system_generated/logs layout, older timestamp, has full.
	dirA := filepath.Join(root, "sess-older", ".system_generated", "logs")
	if err := os.MkdirAll(dirA, 0755); err != nil {
		t.Fatal(err)
	}
	txA := filepath.Join(dirA, "transcript.jsonl")
	fullA := filepath.Join(dirA, "transcript_full.jsonl")
	if err := os.WriteFile(txA, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullA, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	older := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(txA, older, older)

	// Session B: direct layout, newer timestamp, compact only.
	dirB := filepath.Join(root, "sess-newer")
	if err := os.MkdirAll(dirB, 0755); err != nil {
		t.Fatal(err)
	}
	txB := filepath.Join(dirB, "transcript.jsonl")
	if err := os.WriteFile(txB, []byte("{\"step_index\":0}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Session C: directory without transcript.jsonl (should be ignored).
	if err := os.MkdirAll(filepath.Join(root, "empty-dir"), 0755); err != nil {
		t.Fatal(err)
	}

	// Missing root alongside valid root should warn, not fail.
	missingRoot := filepath.Join(root, "does-not-exist")
	sessions, warnings, err := Discover(DiscoveryOptions{LogRoots: []string{missingRoot, root}})
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(warnings) != 1 {
		t.Errorf("expected 1 warning for missing root, got %v", warnings)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(sessions))
	}
	if sessions[0].ID != "sess-newer" || sessions[0].HasFull {
		t.Errorf("expected sess-newer first with HasFull=false, got %+v", sessions[0])
	}
	if sessions[1].ID != "sess-older" || !sessions[1].HasFull {
		t.Errorf("expected sess-older second with HasFull=true, got %+v", sessions[1])
	}

	latest, _, err := FindLatest(DiscoveryOptions{LogRoots: []string{root}})
	if err != nil || latest.ID != "sess-newer" {
		t.Fatalf("FindLatest = (%+v, %v), want sess-newer", latest, err)
	}

	byID, _, err := FindByID("sess-older", DiscoveryOptions{LogRoots: []string{root}})
	if err != nil || byID.ID != "sess-older" {
		t.Fatalf("FindByID = (%+v, %v), want sess-older", byID, err)
	}

	if _, _, err := FindByID("nonexistent", DiscoveryOptions{LogRoots: []string{root}}); err == nil {
		t.Fatal("expected error for nonexistent session ID")
	}
}
