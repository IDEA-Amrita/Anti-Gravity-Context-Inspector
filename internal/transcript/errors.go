package transcript

import "errors"

var (
	ErrBlockNotFound          = errors.New("transcript block not found")
	ErrStaleBlockKey          = errors.New("transcript block key is stale")
	ErrCompactFieldMissing    = errors.New("compact transcript field is missing")
	ErrResolutionUnsupported  = errors.New("full payload resolution is not available")
	ErrMatchingUnsupported    = errors.New("production full-record matching is unsupported")
	ErrFullLogUnavailable     = errors.New("full transcript is unavailable")
	ErrFullMatchMissing       = errors.New("full transcript match is missing")
	ErrFullMatchAmbiguous     = errors.New("full transcript match is ambiguous")
	ErrFullFieldMissing       = errors.New("matched full transcript field is missing")
	ErrFullFieldTruncated     = errors.New("matched full transcript field remains truncated")
	ErrFullIndexIncomplete    = errors.New("full transcript index is incomplete")
	ErrFullRecordTooLarge     = errors.New("full transcript record exceeds configured limit")
	ErrFullRecordLimit        = errors.New("full transcript record limit exceeded")
	ErrFullIndexLimit         = errors.New("full transcript index memory limit exceeded")
	ErrFullSnapshotLimit      = errors.New("full transcript snapshot exceeds configured limit")
	ErrFullSnapshotStale      = errors.New("full transcript snapshot changed during indexing")
	ErrMalformedRecord        = errors.New("malformed transcript record")
	ErrDuplicateJSONKey       = errors.New("duplicate top-level JSON key")
	ErrInvalidUTF8            = errors.New("invalid UTF-8 in transcript record")
	ErrInvalidUnicode         = errors.New("invalid Unicode escape in transcript record")
	ErrJSONNestingLimit       = errors.New("transcript JSON nesting limit exceeded")
	ErrRecordTooLarge         = errors.New("transcript record exceeds configured limit")
	ErrCompactRecordLimit     = errors.New("compact transcript record limit exceeded")
	ErrCompactBlockLimit      = errors.New("compact transcript block limit exceeded")
	ErrCompactIndexLimit      = errors.New("compact transcript index memory limit exceeded")
	ErrCompactSnapshotChanged = errors.New("compact transcript changed before snapshot scan completed")
	ErrUnsupportedFieldType   = errors.New("unsupported transcript field type")
)

// DiagnosticKind classifies a safely reportable compact-record problem.
type DiagnosticKind string

const (
	DiagnosticBlankLine       DiagnosticKind = "blank_line"
	DiagnosticBOM             DiagnosticKind = "bom"
	DiagnosticMalformedJSON   DiagnosticKind = "malformed_json"
	DiagnosticDuplicateKey    DiagnosticKind = "duplicate_top_level_key"
	DiagnosticInvalidUTF8     DiagnosticKind = "invalid_utf8"
	DiagnosticInvalidUnicode  DiagnosticKind = "invalid_unicode"
	DiagnosticNestingLimit    DiagnosticKind = "json_nesting_limit"
	DiagnosticUnsupportedData DiagnosticKind = "unsupported_record_data"
)

// Diagnostic identifies a skipped record without retaining transcript data.
type Diagnostic struct {
	Offset int64
	Kind   DiagnosticKind
}

// Stats reports logical retained metadata, not heap usage or process RSS.
type Stats struct {
	CompactRecordsSeen    int
	CompactRecordsIndexed int
	Blocks                int
	LogicalIndexBytes     int64
	DiagnosticsDropped    int
	CompactComplete       bool
	PendingTail           bool
	ProvisionalTail       bool
}
