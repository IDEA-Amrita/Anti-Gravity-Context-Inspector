package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sort"
	"time"

	_ "modernc.org/sqlite"
)

func discover(ctx context.Context, root, cwd string) (Paths, error) {
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve workspace directory: %w", err)
	}
	dsn := fileURL(filepath.Join(root, "conversation_summaries.db"))
	dsn.RawQuery = "mode=ro"
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return Paths{}, fmt.Errorf("open workspace metadata: %w", err)
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, "SELECT conversation_id, workspace_uris FROM conversation_summaries WHERE conversation_id IS NOT NULL")
	if err != nil {
		return Paths{}, fmt.Errorf("read workspace metadata: %w", err)
	}
	defer rows.Close()

	var newestID, newestPath string
	var newestTime time.Time
	matches := make(map[string]bool)
	for rows.Next() {
		var id, workspaceURIs string
		if err := rows.Scan(&id, &workspaceURIs); err != nil {
			return Paths{}, fmt.Errorf("read conversation workspace: %w", err)
		}
		if !validID(id) {
			continue
		}
		match, checked := matches[workspaceURIs]
		if !checked {
			match = inWorkspace(cwd, workspaceURIs)
			matches[workspaceURIs] = match
		}
		if !match {
			continue
		}

		path := compactPath(root, id)
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return Paths{}, fmt.Errorf("inspect session %q: %w", id, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		modified := info.ModTime()
		if newestID == "" || modified.After(newestTime) || (modified.Equal(newestTime) && id < newestID) {
			newestID, newestPath, newestTime = id, path, modified
		}
	}
	if err := rows.Err(); err != nil {
		return Paths{}, fmt.Errorf("scan workspace metadata: %w", err)
	}
	if newestID == "" {
		return Paths{}, fmt.Errorf("no compact transcript matches workspace %q", cwd)
	}
	return openCompact(newestPath)
}

func fileURL(path string) url.URL {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return url.URL{Scheme: "file", Path: path}
}

func inWorkspace(cwd, workspaceURIs string) bool {
	var uris []string
	if err := json.Unmarshal([]byte(workspaceURIs), &uris); err != nil {
		return false
	}
	for _, raw := range uris {
		uri, err := url.Parse(raw)
		if err != nil || uri.Scheme != "file" || uri.User != nil || uri.RawQuery != "" || uri.Fragment != "" {
			continue
		}
		path := uri.Path
		if uri.Host != "" && !strings.EqualFold(uri.Host, "localhost") {
			if runtime.GOOS != "windows" {
				continue
			}
			path = "//" + uri.Host + path
		}
		if runtime.GOOS == "windows" && len(path) >= 3 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
		root := filepath.FromSlash(path)
		if !filepath.IsAbs(root) {
			continue
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, cwd)
		if err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}


// DefaultLogRoots returns candidate Antigravity brain/log directories that
// exist on the current machine without hardcoding any username.
func DefaultLogRoots() []string {
	var roots []string
	seen := make(map[string]bool)

	addIfDir := func(p string) {
		if p == "" || seen[p] {
			return
		}
		info, err := os.Stat(p)
		if err == nil && info.IsDir() {
			seen[p] = true
			roots = append(roots, p)
		}
	}

	if envRoot := os.Getenv("AGCI_LOG_ROOT"); envRoot != "" {
		addIfDir(envRoot)
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		addIfDir(filepath.Join(home, ".gemini", "antigravity", "brain"))
	}

	// Under WSL, check only the current user's Windows profile (never unrelated profiles).
	if user := os.Getenv("USER"); user != "" {
		addIfDir(filepath.Join("/mnt/c/Users", user, ".gemini", "antigravity", "brain"))
	} else if user := os.Getenv("LOGNAME"); user != "" {
		addIfDir(filepath.Join("/mnt/c/Users", user, ".gemini", "antigravity", "brain"))
	}

	return roots
}

// Discover scans configured (or default) log roots for Antigravity sessions
// containing a transcript.jsonl file. Results are sorted newest-first by ModTime.
// Inaccessible directories produce non-fatal warnings rather than aborting.
func Discover(opts DiscoveryOptions) ([]SessionInfo, []string, error) {
	roots := opts.LogRoots
	if len(roots) == 0 {
		roots = DefaultLogRoots()
	}

	var sessions []SessionInfo
	var warnings []string
	seenTranscript := make(map[string]bool)

	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("cannot read log root %q: %v", root, err))
			continue
		}

		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			sessionDir := filepath.Join(root, entry.Name())
			txPath, ok := locateTranscript(sessionDir)
			if !ok {
				continue
			}
			absTx, err := filepath.Abs(txPath)
			if err != nil {
				absTx = txPath
			}
			if seenTranscript[absTx] {
				continue
			}
			seenTranscript[absTx] = true

			info, err := os.Stat(txPath)
			if err != nil || info.IsDir() {
				warnings = append(warnings, fmt.Sprintf("cannot stat transcript %q: %v", txPath, err))
				continue
			}

			s := SessionInfo{
				ID:             entry.Name(),
				Dir:            sessionDir,
				TranscriptPath: txPath,
				SizeBytes:      info.Size(),
				ModTime:        info.ModTime(),
			}

			fullCandidate := filepath.Join(filepath.Dir(txPath), "transcript_full.jsonl")
			if fullInfo, ferr := os.Stat(fullCandidate); ferr == nil && !fullInfo.IsDir() {
				s.FullPath = fullCandidate
				s.HasFull = true
				s.FullSizeBytes = fullInfo.Size()
			}

			sessions = append(sessions, s)
		}
	}

	sort.SliceStable(sessions, func(i, j int) bool {
		if !sessions[i].ModTime.Equal(sessions[j].ModTime) {
			return sessions[i].ModTime.After(sessions[j].ModTime)
		}
		return sessions[i].ID < sessions[j].ID
	})

	return sessions, warnings, nil
}

// locateTranscript checks both Antigravity's .system_generated/logs/ layout
// and a direct session-dir/transcript.jsonl layout.
func locateTranscript(sessionDir string) (string, bool) {
	candidates := []string{
		filepath.Join(sessionDir, ".system_generated", "logs", "transcript.jsonl"),
		filepath.Join(sessionDir, "transcript.jsonl"),
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, true
		}
	}
	return "", false
}

// FindLatest returns the most recently modified discovered session.
func FindLatest(opts DiscoveryOptions) (SessionInfo, []string, error) {
	sessions, warnings, err := Discover(opts)
	if err != nil {
		return SessionInfo{}, warnings, err
	}
	if len(sessions) == 0 {
		return SessionInfo{}, warnings, fmt.Errorf("no Antigravity transcript sessions found")
	}
	return sessions[0], warnings, nil
}

// FindByID locates a session by exact session ID.
func FindByID(id string, opts DiscoveryOptions) (SessionInfo, []string, error) {
	if id == "" {
		return SessionInfo{}, nil, fmt.Errorf("session ID cannot be empty")
	}
	sessions, warnings, err := Discover(opts)
	if err != nil {
		return SessionInfo{}, warnings, err
	}
	for _, s := range sessions {
		if s.ID == id {
			return s, warnings, nil
		}
	}
	return SessionInfo{}, warnings, fmt.Errorf("session %q not found", id)
}
