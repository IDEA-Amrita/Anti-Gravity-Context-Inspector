package watcher

import (
	"os"
	"time"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

// FullSpanDelta represents a newly indexed line in transcript_full.jsonl.
type FullSpanDelta struct {
	RecordID  int
	StepIndex int
	Span      transcript.ByteSpan
}

// UpdateEvent is emitted by Watcher whenever new transcript records arrive,
// the companion full transcript updates, or the file is truncated/replaced.
type UpdateEvent struct {
	// CompactInfo captures the observation. CommittedEnd excludes the pending
	// EOF suffix; NextRecordID counts nonblank records only.
	CompactInfo  os.FileInfo
	CommittedEnd int64
	NextRecordID int
	Appended     []transcript.StepMetadata
	Reset        bool
	ResetSummary *transcript.SessionSummary
	// FullPath belongs to this observation. Empty means the companion was
	// absent or rejected. Only meaningful on FullReset or HasFullUpdate.
	FullPath      string
	FullReset     bool
	FullDeltas    []FullSpanDelta
	HasFullUpdate bool
	Err           error
	At            time.Time
}

// Config configures a Watcher instance.
type Config struct {
	initialInfo    os.FileInfo
	TranscriptPath string
	FullPath       string
	InitialOffset  int64
	InitialNextID  int
	PollInterval   time.Duration
}
