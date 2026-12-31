package transcript

import "sync"

// Category classifies each transcript step or segment for visual dot-matrix
// rendering and token budget accounting.
type Category string

const (
	CategoryUserInput  Category = "user_input"
	CategoryThinking   Category = "thinking"
	CategoryResponse   Category = "response"
	CategoryToolCall   Category = "tool_call"
	CategoryToolResult Category = "tool_result"
	CategoryOther      Category = "other"
)

// ByteSpan records the exact byte range [Offset, Offset+Length) of a JSONL
// record within its source file so the full raw payload can be loaded lazily.
type ByteSpan struct {
	Offset int64
	Length int64
}

// FullIndex maps both step_index (preserving duplicates) and 0-based RecordID
// to ByteSpans in transcript_full.jsonl.
type FullIndex struct {
	mu         sync.RWMutex
	ByStep     map[int][]ByteSpan
	ByRecordID map[int]ByteSpan
}

// ToolCall represents a single tool invocation recorded inside a PLANNER_RESPONSE.
type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// StepMetadata holds the lightweight, in-memory representation of a single
// Antigravity JSONL transcript record. Large text fields (content, thinking,
// tool_calls) are intentionally excluded after categorization so memory stays
// bounded; the raw JSON can be loaded on demand using Span.
type StepMetadata struct {
	owner           *snapshot
	digest          [32]byte
	RecordID        int
	StepIndex       int
	Source          string
	Type            string
	Status          string
	CreatedAt       string
	Model           string
	ExitCode        *int
	InputTokens     int
	CacheReadTokens int
	OutputTokens    int
	EstimatedTokens int
	Category        Category
	ToolNames       []string
	TruncatedFields []string
	Span            ByteSpan
}

// AccountingMode describes how token counts are aggregated in SessionSummary
// and projected onto the dot matrix.
type AccountingMode string

const (
	// AccountingEstimatedPayload sums per-step bytes/4 approximations across
	// records. This is additive per step and avoids double-counting cumulative
	// model-call input_tokens.
	AccountingEstimatedPayload AccountingMode = "estimated_payload_bytes_div_4"
)

// SessionSummary aggregates token counts and step statistics across an entire
// parsed JSONL transcript.
type SessionSummary struct {
	snapshot                  *snapshot
	FilePath                  string
	ParsedBytes               int64
	AccountingMode            AccountingMode
	TotalSteps                int
	LatestObservedInput       int
	LatestObservedCacheRead   int
	LatestObservedContextSize int
	TotalObservedOutputTokens int
	TotalEstimated            int
	TruncatedStepCount        int
	TokensByCategory          map[Category]int
	Warnings                  []string
	Steps                     []StepMetadata
}
