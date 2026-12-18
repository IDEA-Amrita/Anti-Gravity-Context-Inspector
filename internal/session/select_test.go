package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiscoverNewestMatchingWorkspace(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "project #1")
	cwd := filepath.Join(workspace, "src")
	other := filepath.Join(root, "project #10")
	for _, dir := range []string{cwd, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dsn := fileURL(filepath.Join(root, "conversation_summaries.db"))
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE conversation_summaries (conversation_id TEXT, workspace_uris TEXT)"); err != nil {
		t.Fatal(err)
	}
	fixtures := []struct {
		id, workspace string
		minutes       int
	}{
		{"a-tie", workspace, 10},
		{"z-tie", workspace, 10},
		{"older", workspace, 5},
		{"newest-other", other, 20},
		{"missing-log", workspace, 30},
	}
	for _, fixture := range fixtures {
		uri := fileURL(fixture.workspace)
		encoded, err := json.Marshal([]string{uri.String()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO conversation_summaries VALUES (?, ?)", fixture.id, string(encoded)); err != nil {
			t.Fatal(err)
		}
		if fixture.id == "missing-log" {
			continue
		}
		path := compactPath(root, fixture.id)
		writeCompact(t, path)
		modified := time.Unix(60*int64(fixture.minutes), 0)
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}

	got, err := discover(context.Background(), root, cwd)
	if err != nil {
		t.Fatal(err)
	}
	if want := compactPath(root, "a-tie"); got.Compact != want {
		t.Fatalf("compact path = %q, want %q", got.Compact, want)
	}
	if want := filepath.Join(filepath.Dir(got.Compact), fullName); got.Full != want {
		t.Fatalf("full path = %q, want %q", got.Full, want)
	}
	if _, err := discover(context.Background(), root, root); err == nil {
		t.Fatal("discovery succeeded outside the indexed workspaces")
	}
}

func TestExactSelectorsWithoutMetadata(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, ".gemini", "antigravity")
	path := compactPath(root, "session-1")
	writeCompact(t, path)
	for _, opts := range []Options{{File: path}, {ID: "session-1"}} {
		got, err := Select(context.Background(), opts)
		if err != nil || got.Compact != path {
			t.Fatalf("Select(%+v) = %+v, %v", opts, got, err)
		}
	}
	for _, opts := range []Options{{File: filepath.Dir(path)}, {ID: "../session-1"}, {File: path, ID: "session-1"}} {
		if _, err := Select(context.Background(), opts); err == nil {
			t.Fatalf("Select(%+v) unexpectedly succeeded", opts)
		}
	}
	if _, err := Select(context.Background(), Options{}); err == nil || !strings.Contains(err.Error(), "-file PATH or -session ID") {
		t.Fatalf("missing workspace metadata error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "conversation_summaries.db")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("metadata database should remain absent, stat error = %v", err)
	}
}

func writeCompact(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}
