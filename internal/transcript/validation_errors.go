package transcript

import "errors"

var (
	ErrFullFieldType             = errors.New("incompatible full field representation")
	ErrUnsupportedSelectionField = errors.New("unsupported selected field")
	ErrCompactRecordLimit        = errors.New("compact metadata limit")
	ErrRecordTooLarge            = errors.New("record too large")
	ErrMatchingUnsupported       = errors.New("production full-record matching is unsupported")
	ErrFullLogUnavailable        = errors.New("full transcript is unavailable")
	ErrFullMatchMissing          = errors.New("full transcript match is missing")
	ErrFullMatchAmbiguous        = errors.New("full transcript match is ambiguous")
	ErrFullFieldMissing          = errors.New("matched full transcript field is missing")
	ErrFullFieldTruncated        = errors.New("matched full transcript field remains truncated")
	ErrFullIndexIncomplete       = errors.New("full transcript index is incomplete")
	ErrFullRecordTooLarge        = errors.New("full transcript record exceeds configured limit")
	ErrFullRecordLimit           = errors.New("full transcript record limit exceeded")
	ErrFullIndexLimit            = errors.New("full transcript index memory limit exceeded")
	ErrFullSnapshotLimit         = errors.New("full transcript snapshot exceeds configured limit")
	ErrFullSnapshotStale         = errors.New("full transcript snapshot changed during indexing")
	ErrMalformedRecord           = errors.New("malformed transcript record")
	ErrDuplicateJSONKey          = errors.New("duplicate top-level JSON key")
	ErrInvalidUTF8               = errors.New("invalid UTF-8 in transcript record")
	ErrInvalidUnicode            = errors.New("invalid Unicode escape in transcript record")
	ErrJSONNestingLimit          = errors.New("transcript JSON nesting limit exceeded")
	ErrUnsupportedFieldType      = errors.New("unsupported transcript field type")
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
