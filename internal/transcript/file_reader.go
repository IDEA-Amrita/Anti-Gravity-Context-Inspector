package transcript

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"unsafe"
)

const (
	fieldContent uint8 = 1 << iota
	fieldThinking
	fieldToolCalls
)

var inspectableFields = [...]struct {
	name string
	bit  uint8
}{
	{name: "content", bit: fieldContent},
	{name: "thinking", bit: fieldThinking},
	{name: "tool_calls", bit: fieldToolCalls},
}

// snapshotCapturedTestHook is nil outside deterministic package tests. Tests
// use it to mutate a real file after f.Stat and before the first snapshot read.
var snapshotCapturedTestHook func(int64)

type compactRecord struct {
	offset      int64
	length      int64
	step        int64
	source      string
	typeName    string
	fingerprint [sha256.Size]byte
	present     uint8
	truncated   uint8
	provisional bool
}

// FileReader is an immutable compact transcript snapshot. BlockKey values are
// scoped to the reader that produced them; callers must discard keys when the
// reader is replaced.
type FileReader struct {
	// Deterministic retrieval checkpoints, installed only by package tests.
	beforeFullRead, beforeFullReturn func()
	compactInfo                      os.FileInfo
	compactPath                      string
	fullPath                         string
	opts                             Options
	profile                          matchingProfile

	records     []compactRecord
	blocks      []Block
	diagnostics []Diagnostic
	stats       Stats

	previewGate chan struct{}
	mu          sync.RWMutex

	fullScanGate chan struct{}
	fullMu       sync.Mutex
	fullIndex    *fullIndexState
	refresh      refreshLifecycle
}

// NewFileReader indexes a compact transcript snapshot without opening,
// statting, or scanning fullPath.
func NewFileReader(ctx context.Context, compactPath, fullPath string, opts Options) (*FileReader, error) {
	return newFileReader(ctx, compactPath, fullPath, opts, productionMatchingProfile{})
}

func newSyntheticCompositeFileReader(ctx context.Context, compactPath, fullPath string, opts Options) (*FileReader, error) {
	return newFileReader(ctx, compactPath, fullPath, opts, syntheticCompositeProfile{})
}

func newFileReader(ctx context.Context, compactPath, fullPath string, opts Options, profile matchingProfile) (*FileReader, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(compactPath)
	if err != nil {
		return nil, fmt.Errorf("open compact transcript: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat compact transcript: %w", err)
	}
	snapshotSize := info.Size()
	if snapshotCapturedTestHook != nil {
		hook := snapshotCapturedTestHook
		snapshotCapturedTestHook = nil
		hook(snapshotSize)
	}
	snapshot := io.NewSectionReader(f, 0, snapshotSize)

	b := &compactBuilder{
		ctx: ctx,
		reader: &FileReader{
			compactPath:  compactPath,
			compactInfo:  info,
			fullPath:     fullPath,
			opts:         opts,
			profile:      profile,
			previewGate:  make(chan struct{}, opts.MaxConcurrentPayloadReads),
			fullScanGate: make(chan struct{}, 1),
			stats:        Stats{CompactComplete: true},
		},
		interned: make(map[string]string),
	}
	if err := streamJSONL(ctx, snapshot, opts.MaxRecordBytes, b.visit); err != nil {
		return nil, err
	}
	consumed, err := snapshot.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("measure compact transcript snapshot: %w", err)
	}
	if consumed != snapshotSize {
		return nil, fmt.Errorf("%w: read %d of %d bytes", ErrCompactSnapshotChanged, consumed, snapshotSize)
	}
	b.reader.stats.CompactRecordsIndexed = len(b.reader.records)
	b.reader.stats.Blocks = len(b.reader.blocks)
	b.reader.stats.LogicalIndexBytes = b.logicalBytes
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.reader, nil
}

type compactBuilder struct {
	ctx          context.Context
	reader       *FileReader
	interned     map[string]string
	logicalBytes int64
}

func (b *compactBuilder) visit(frame framedRecord) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}
	b.reader.stats.CompactRecordsSeen++
	if b.reader.stats.CompactRecordsSeen > b.reader.opts.MaxCompactRecords {
		return ErrCompactRecordLimit
	}

	obj, err := parseRecordObjectContext(b.ctx, frame.data)
	if ctxErr := b.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		var failure *parseFailure
		if !frame.terminated && errors.As(err, &failure) && failure.incomplete {
			b.reader.stats.PendingTail = true
			b.reader.stats.CompactComplete = false
			return nil
		}
		b.reader.stats.CompactComplete = false
		return b.addDiagnostic(frame.offset, diagnosticKind(err))
	}

	record, err := decodeCompactRecord(frame, obj, b.intern)
	if err != nil {
		if errors.Is(err, ErrCompactIndexLimit) {
			return err
		}
		b.reader.stats.CompactComplete = false
		return b.addDiagnostic(frame.offset, DiagnosticUnsupportedData)
	}
	if !frame.terminated {
		record.provisional = true
		b.reader.stats.ProvisionalTail = true
	}

	newBlocks := 0
	for _, field := range inspectableFields {
		if record.present&field.bit != 0 || record.truncated&field.bit != 0 {
			newBlocks++
		}
	}
	if len(b.reader.blocks)+newBlocks > b.reader.opts.MaxBlocks {
		return ErrCompactBlockLimit
	}
	if err := b.ensureRecordCapacity(1); err != nil {
		return err
	}
	if err := b.ensureBlockCapacity(newBlocks); err != nil {
		return err
	}
	b.reader.records = append(b.reader.records, record)
	for _, field := range inspectableFields {
		if record.present&field.bit == 0 && record.truncated&field.bit == 0 {
			continue
		}
		b.reader.blocks = append(b.reader.blocks, Block{
			Key:       BlockKey{Offset: record.offset, Field: field.name},
			Step:      record.step,
			Source:    record.source,
			Type:      record.typeName,
			Truncated: record.truncated&field.bit != 0,
		})
	}
	return nil
}

func decodeCompactRecord(frame framedRecord, obj recordObject, intern func(string) (string, error)) (compactRecord, error) {
	var record compactRecord
	record.offset = frame.offset
	record.length = int64(len(frame.data))
	record.fingerprint = sha256.Sum256(frame.data)

	stepRaw, ok := rawField(frame.data, obj, "step_index")
	if !ok || bytes.Equal(stepRaw, []byte("null")) || json.Unmarshal(stepRaw, &record.step) != nil {
		return compactRecord{}, ErrUnsupportedFieldType
	}
	var source, typeName string
	sourceRaw, sourceOK := rawField(frame.data, obj, "source")
	typeRaw, typeOK := rawField(frame.data, obj, "type")
	if !sourceOK || !typeOK || bytes.Equal(sourceRaw, []byte("null")) || bytes.Equal(typeRaw, []byte("null")) ||
		json.Unmarshal(sourceRaw, &source) != nil || json.Unmarshal(typeRaw, &typeName) != nil {
		return compactRecord{}, ErrUnsupportedFieldType
	}
	var err error
	record.source, err = intern(source)
	if err != nil {
		return compactRecord{}, err
	}
	record.typeName, err = intern(typeName)
	if err != nil {
		return compactRecord{}, err
	}

	for _, field := range inspectableFields {
		if _, ok := obj[field.name]; ok {
			record.present |= field.bit
		}
	}
	if raw, ok := rawField(frame.data, obj, "truncated_fields"); ok {
		var fields []string
		if err := json.Unmarshal(raw, &fields); err != nil {
			return compactRecord{}, ErrUnsupportedFieldType
		}
		for _, name := range fields {
			for _, field := range inspectableFields {
				if name == field.name {
					record.truncated |= field.bit
				}
			}
		}
	}
	return record, nil
}

func rawField(record []byte, obj recordObject, name string) ([]byte, bool) {
	span, ok := obj[name]
	if !ok {
		return nil, false
	}
	return record[span.start:span.end], true
}

func (b *compactBuilder) intern(value string) (string, error) {
	if existing, ok := b.interned[value]; ok {
		return existing, nil
	}
	if b.logicalBytes+int64(len(value)) > b.reader.opts.MaxIndexBytes {
		return "", ErrCompactIndexLimit
	}
	b.interned[value] = value
	b.logicalBytes += int64(len(value))
	return value, nil
}

func (b *compactBuilder) ensureRecordCapacity(extra int) error {
	need := len(b.reader.records) + extra
	if need <= cap(b.reader.records) {
		return nil
	}
	newCap := growCapacity(cap(b.reader.records), need)
	delta := int64(newCap-cap(b.reader.records)) * int64(unsafe.Sizeof(compactRecord{}))
	if b.logicalBytes+delta > b.reader.opts.MaxIndexBytes {
		return ErrCompactIndexLimit
	}
	next := make([]compactRecord, len(b.reader.records), newCap)
	copy(next, b.reader.records)
	b.reader.records = next
	b.logicalBytes += delta
	return nil
}

func (b *compactBuilder) ensureBlockCapacity(extra int) error {
	need := len(b.reader.blocks) + extra
	if need <= cap(b.reader.blocks) {
		return nil
	}
	newCap := growCapacity(cap(b.reader.blocks), need)
	delta := int64(newCap-cap(b.reader.blocks)) * int64(unsafe.Sizeof(Block{}))
	if b.logicalBytes+delta > b.reader.opts.MaxIndexBytes {
		return ErrCompactIndexLimit
	}
	next := make([]Block, len(b.reader.blocks), newCap)
	copy(next, b.reader.blocks)
	b.reader.blocks = next
	b.logicalBytes += delta
	return nil
}

func growCapacity(current, need int) int {
	if current == 0 {
		current = 8
	}
	for current < need {
		current *= 2
	}
	return current
}

func (b *compactBuilder) addDiagnostic(offset int64, kind DiagnosticKind) error {
	if len(b.reader.diagnostics) >= b.reader.opts.MaxDiagnostics {
		b.reader.stats.DiagnosticsDropped++
		return nil
	}
	if err := b.ensureDiagnosticCapacity(1); err != nil {
		return err
	}
	b.reader.diagnostics = append(b.reader.diagnostics, Diagnostic{Offset: offset, Kind: kind})
	return nil
}

func (b *compactBuilder) ensureDiagnosticCapacity(extra int) error {
	need := len(b.reader.diagnostics) + extra
	if need <= cap(b.reader.diagnostics) {
		return nil
	}
	newCap := growCapacity(cap(b.reader.diagnostics), need)
	if newCap > b.reader.opts.MaxDiagnostics {
		newCap = b.reader.opts.MaxDiagnostics
	}
	if newCap < need {
		return ErrCompactIndexLimit
	}
	delta := int64(newCap-cap(b.reader.diagnostics)) * int64(unsafe.Sizeof(Diagnostic{}))
	if b.logicalBytes+delta > b.reader.opts.MaxIndexBytes {
		return ErrCompactIndexLimit
	}
	next := make([]Diagnostic, len(b.reader.diagnostics), newCap)
	copy(next, b.reader.diagnostics)
	b.reader.diagnostics = next
	b.logicalBytes += delta
	return nil
}

func diagnosticKind(err error) DiagnosticKind {
	var failure *parseFailure
	if errors.As(err, &failure) {
		return failure.kind
	}
	if errors.Is(err, ErrInvalidUTF8) {
		return DiagnosticInvalidUTF8
	}
	return DiagnosticMalformedJSON
}

// Blocks returns a defensive copy in physical record and fixed field order.
func (r *FileReader) Blocks() []Block {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]Block(nil), r.blocks...)
}

// Diagnostics returns a defensive copy of bounded safe diagnostics.
func (r *FileReader) Diagnostics() []Diagnostic {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]Diagnostic(nil), r.diagnostics...)
}

// Stats reports snapshot counters and logical retained metadata.
func (r *FileReader) Stats() Stats {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.stats
}

// Preview reads and validates only the selected compact record.
func (r *FileReader) Preview(ctx context.Context, key BlockKey) (Payload, error) {
	select {
	case r.previewGate <- struct{}{}:
		defer func() { <-r.previewGate }()
	case <-ctx.Done():
		return Payload{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return Payload{}, err
	}
	record, fieldBit, ok := r.findRecord(key)
	if !ok {
		return Payload{}, ErrBlockNotFound
	}
	data, err := r.readCompact(ctx, record)
	if err != nil {
		return Payload{}, err
	}
	if err := ctx.Err(); err != nil {
		return Payload{}, err
	}
	obj, err := parseRecordObjectContext(ctx, data)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Payload{}, ctxErr
		}
		return Payload{}, ErrStaleBlockKey
	}
	if err := ctx.Err(); err != nil {
		return Payload{}, err
	}
	raw, present := rawField(data, obj, key.Field)
	if !present {
		if record.truncated&fieldBit != 0 {
			return Payload{}, ErrCompactFieldMissing
		}
		return Payload{}, ErrStaleBlockKey
	}
	payload, err := decodePayload(key.Field, raw)
	if err != nil {
		return Payload{}, err
	}
	if err := ctx.Err(); err != nil {
		return Payload{}, err
	}
	return payload, nil
}

func (r *FileReader) Resolve(ctx context.Context, key BlockKey) (Payload, error) {
	if err := ctx.Err(); err != nil {
		return Payload{}, err
	}
	record, fieldBit, ok := r.findRecord(key)
	if !ok {
		return Payload{}, ErrBlockNotFound
	}
	if record.truncated&fieldBit != 0 {
		if !r.profile.allowsFullIndex() {
			return Payload{}, fmt.Errorf("%w: %w", ErrResolutionUnsupported, ErrMatchingUnsupported)
		}
		return r.resolveFull(ctx, record, key)
	}
	return r.Preview(ctx, key)
}

func (r *FileReader) findRecord(key BlockKey) (compactRecord, uint8, bool) {
	var fieldBit uint8
	for _, field := range inspectableFields {
		if field.name == key.Field {
			fieldBit = field.bit
			break
		}
	}
	if fieldBit == 0 {
		return compactRecord{}, 0, false
	}
	i := sort.Search(len(r.records), func(i int) bool { return r.records[i].offset >= key.Offset })
	if i == len(r.records) || r.records[i].offset != key.Offset {
		return compactRecord{}, 0, false
	}
	record := r.records[i]
	if record.present&fieldBit == 0 && record.truncated&fieldBit == 0 {
		return compactRecord{}, 0, false
	}
	return record, fieldBit, true
}

func decodePayload(field string, raw []byte) (Payload, error) {
	if field == "tool_calls" {
		return Payload{Text: string(raw)}, nil
	}
	if bytes.Equal(raw, []byte("null")) {
		return Payload{Text: "null"}, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return Payload{}, ErrUnsupportedFieldType
	}
	return Payload{Text: text}, nil
}
