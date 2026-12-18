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
