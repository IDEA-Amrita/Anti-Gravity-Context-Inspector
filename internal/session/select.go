// Package session selects local Antigravity transcript paths.
package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const compactName = "transcript.jsonl"
const fullName = "transcript_full.jsonl"

// Options selects an exact file or conversation. With neither, Select uses
// workspace discovery.
type Options struct {
	File string
	ID   string
}

// Paths names the compact transcript and its optional full-log sibling.
type Paths struct {
	Compact string
	Full    string
}

// Select verifies that the compact log is readable. Full-log access belongs
// to the lazy transcript reader.
func Select(ctx context.Context, opts Options) (Paths, error) {
	if opts.File != "" && opts.ID != "" {
		return Paths{}, fmt.Errorf("choose either -file or -session")
	}
	if opts.File != "" {
		return openCompact(opts.File)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, fmt.Errorf("locate Antigravity data: %w (use -file PATH)", err)
	}
	root := filepath.Join(home, ".gemini", "antigravity")
	if opts.ID != "" {
		if !validID(opts.ID) {
			return Paths{}, fmt.Errorf("invalid conversation ID %q", opts.ID)
		}
		return openCompact(compactPath(root, opts.ID))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return Paths{}, fmt.Errorf("identify current workspace: %w (use -file PATH or -session ID)", err)
	}
	paths, err := discover(ctx, root, cwd)
	if err != nil {
		return Paths{}, fmt.Errorf("%w (use -file PATH or -session ID)", err)
	}
	return paths, nil
}

func validID(id string) bool {
	return id != "." && filepath.IsLocal(id) && !strings.ContainsAny(id, "/\\:\x00")
}

func compactPath(root, id string) string {
	return filepath.Join(root, "brain", id, ".system_generated", "logs", compactName)
}

func openCompact(path string) (Paths, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve transcript path: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return Paths{}, fmt.Errorf("inspect compact transcript: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Paths{}, fmt.Errorf("compact transcript %q must be a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return Paths{}, fmt.Errorf("open compact transcript: %w", err)
	}
	if err := f.Close(); err != nil {
		return Paths{}, fmt.Errorf("close compact transcript: %w", err)
	}
	return Paths{Compact: path, Full: filepath.Join(filepath.Dir(path), fullName)}, nil
}
