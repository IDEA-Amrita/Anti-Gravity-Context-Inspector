// Package transcript defines how the inspector reads indexed transcript blocks.
package transcript

import "context"

// BlockKey identifies a field within one reader snapshot. Keys do not carry a
// reader identity: callers must keep a key with the Reader that produced it
// and discard keys when replacing that Reader.
type BlockKey struct {
	Offset int64
	Field  string
}

// Block identifies one inspectable field in a compact record.
type Block struct {
	Key       BlockKey
	Step      int64
	Source    string
	Type      string
	Truncated bool
}

// Payload contains the field text before formatting for the terminal. Text
// fields are decoded JSON strings; structured fields retain validated raw JSON.
type Payload struct {
	Text string
}

// Reader exposes compact records in file order and reads payloads on demand.
// Reads may run concurrently when inspection and search overlap.
type Reader interface {
	Blocks() []Block
	Preview(ctx context.Context, key BlockKey) (Payload, error)
	Resolve(ctx context.Context, key BlockKey) (Payload, error)
}
