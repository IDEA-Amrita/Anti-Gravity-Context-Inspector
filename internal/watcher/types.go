package watcher

import (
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
	Appended      []transcript.StepMetadata
	Reset         bool
	ResetSummary  *transcript.SessionSummary
	FullReset     bool
	FullDeltas    []FullSpanDelta
	HasFullUpdate bool
	Err           error
	At            time.Time
}

// Config configures a Watcher instance.
type Config struct {
	TranscriptPath string
	FullPath       string
	InitialOffset  int64
	InitialNextID  int
	PollInterval   time.Duration
}
