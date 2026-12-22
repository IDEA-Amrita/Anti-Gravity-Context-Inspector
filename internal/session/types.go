package session

import "time"

// SessionInfo describes a discovered Antigravity transcript session without
// parsing or loading its JSONL contents.
type SessionInfo struct {
	ID             string
	Dir            string
	TranscriptPath string
	FullPath       string
	HasFull        bool
	SizeBytes      int64
	FullSizeBytes  int64
	ModTime        time.Time
}

// DiscoveryOptions configures where Discover searches for sessions.
type DiscoveryOptions struct {
	// LogRoots overrides automatic standard-location discovery when non-empty.
	LogRoots []string
}
