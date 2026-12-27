package transcript

import "fmt"

const (
	defaultMaxRecordBytes            = int64(2 << 20)
	defaultMaxCompactRecords         = 50_000
	defaultMaxBlocks                 = 150_000
	defaultMaxIndexBytes             = int64(8 << 20)
	defaultMaxDiagnostics            = 128
	defaultMaxConcurrentPayloadReads = 2
	defaultMaxFullRecordBytes        = int64(4 << 20)
	defaultMaxFullRecords            = 50_000
	defaultMaxFullIndexBytes         = int64(8 << 20)
	defaultMaxFullSnapshotBytes      = int64(512 << 20)
)

// Options bounds transcript parsing and retained reader metadata. Compact and
// full index byte budgets are separate logical limits. Neither budget includes
// transient parser allocations, allocator metadata, or process RSS.
type Options struct {
	MaxRecordBytes            int64
	MaxCompactRecords         int
	MaxBlocks                 int
	MaxIndexBytes             int64
	MaxDiagnostics            int
	MaxConcurrentPayloadReads int
	MaxFullRecordBytes        int64
	MaxFullRecords            int
	MaxFullIndexBytes         int64
	MaxFullSnapshotBytes      int64
}

func (o Options) withDefaults() (Options, error) {
	if o.MaxRecordBytes < 0 || o.MaxCompactRecords < 0 || o.MaxBlocks < 0 ||
		o.MaxIndexBytes < 0 || o.MaxDiagnostics < 0 || o.MaxConcurrentPayloadReads < 0 ||
		o.MaxFullRecordBytes < 0 || o.MaxFullRecords < 0 || o.MaxFullIndexBytes < 0 || o.MaxFullSnapshotBytes < 0 {
		return Options{}, fmt.Errorf("transcript options must not be negative")
	}
	if o.MaxRecordBytes == 0 {
		o.MaxRecordBytes = defaultMaxRecordBytes
	}
	if o.MaxCompactRecords == 0 {
		o.MaxCompactRecords = defaultMaxCompactRecords
	}
	if o.MaxBlocks == 0 {
		o.MaxBlocks = defaultMaxBlocks
	}
	if o.MaxIndexBytes == 0 {
		o.MaxIndexBytes = defaultMaxIndexBytes
	}
	if o.MaxDiagnostics == 0 {
		o.MaxDiagnostics = defaultMaxDiagnostics
	}
	if o.MaxConcurrentPayloadReads == 0 {
		o.MaxConcurrentPayloadReads = defaultMaxConcurrentPayloadReads
	}
	if o.MaxFullRecordBytes == 0 {
		o.MaxFullRecordBytes = defaultMaxFullRecordBytes
	}
	if o.MaxFullRecords == 0 {
		o.MaxFullRecords = defaultMaxFullRecords
	}
	if o.MaxFullIndexBytes == 0 {
		o.MaxFullIndexBytes = defaultMaxFullIndexBytes
	}
	if o.MaxFullSnapshotBytes == 0 {
		o.MaxFullSnapshotBytes = defaultMaxFullSnapshotBytes
	}
	maxInt := uint64(^uint(0) >> 1)
	if uint64(o.MaxRecordBytes) > maxInt-2 {
		return Options{}, fmt.Errorf("MaxRecordBytes is too large for this platform")
	}
	if uint64(o.MaxFullRecordBytes) > maxInt-2 {
		return Options{}, fmt.Errorf("MaxFullRecordBytes is too large for this platform")
	}
	return o, nil
}
