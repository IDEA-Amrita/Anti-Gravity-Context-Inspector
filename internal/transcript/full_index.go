package transcript

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"unsafe"
)

// fullSnapshotCapturedTestHook is nil outside deterministic package tests.
// Tests use it to replace the path after descriptor capture and before scanning.
var fullSnapshotCapturedTestHook func(string, int64)

type fullIndexStatus uint8

const (
	fullIndexComplete fullIndexStatus = iota + 1
	fullIndexPending
	fullIndexInvalid
)

type recordIdentity struct {
	step     int64
	source   string
	typeName string
}

type fullRecordMeta struct {
	offset      int64
	length      int64
	identity    recordIdentity
	fingerprint [sha256.Size]byte
	present     uint8
}

type fullIndexState struct {
	generation                         uint64
	stableEnd                          int64
	committedFrames                    int
	hasTail, invalidPrefix, replayable bool
	digest                             [sha256.Size]byte
	verifiedBytes, parsedBytes         int64
	parsedFrames                       int
	info                               os.FileInfo
	profileName                        string
	status                             fullIndexStatus
	snapshotSize                       int64
	records                            []fullRecordMeta
	logicalBytes                       int64
	err                                error
}

type fullIndexBuilder struct {
	ctx          context.Context
	opts         Options
	profile      matchingProfile
	state        fullIndexState
	recordsSeen  int
	checkpoint   func(string)
	logicalBytes int64
}

func (r *FileReader) fullIndexSnapshot() *fullIndexState {
	r.fullMu.Lock()
	defer r.fullMu.Unlock()
	return r.fullIndex
}

func (b *fullIndexBuilder) visit(frame framedRecord) error {
	if err := b.ctx.Err(); err != nil {
		return err
	}
	if b.recordsSeen >= b.opts.MaxFullRecords {
		return ErrFullRecordLimit
	}
	if b.checkpoint != nil {
		b.checkpoint("parse")
	}
	b.state.parsedFrames++
	if !frame.terminated {
		b.state.hasTail = true
		b.state.stableEnd = frame.offset
		b.state.invalidPrefix = b.state.status == fullIndexInvalid
	} else {
		b.state.committedFrames++
	}
	b.recordsSeen++

	obj, err := parseRecordObjectContext(b.ctx, frame.data)
	if ctxErr := b.ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		var failure *parseFailure
		if !frame.terminated && errors.As(err, &failure) && failure.incomplete {
			b.markPending()
			return nil
		}
		b.markInvalid(errors.Join(ErrFullIndexIncomplete, ErrMalformedRecord))
		return nil
	}
	if !frame.terminated {
		b.markPending()
		return nil
	}
	identity, err := b.profile.fullIdentity(frame.data, obj)
	if err == nil {
		err = validateFullFields(frame.data, obj)
	}
	if err != nil {
		b.markInvalid(errors.Join(ErrFullIndexIncomplete, err))
		return nil
	}
	if err := b.ensureRecordCapacity(1); err != nil {
		return err
	}
	stringBytes := int64(len(identity.source) + len(identity.typeName))
	if stringBytes > b.opts.MaxFullIndexBytes-b.logicalBytes {
		return ErrFullIndexLimit
	}
	meta := fullRecordMeta{
		offset:      frame.offset,
		length:      int64(len(frame.data)),
		identity:    identity,
		fingerprint: sha256.Sum256(frame.data),
	}
	for _, field := range inspectableFields {
		if _, ok := obj[field.name]; ok {
			meta.present |= field.bit
		}
	}
	b.state.records = append(b.state.records, meta)
	b.logicalBytes += stringBytes
	return nil
}

func (b *fullIndexBuilder) ensureRecordCapacity(extra int) error {
	need := len(b.state.records) + extra
	if need <= cap(b.state.records) {
		return nil
	}
	newCap := growCapacity(cap(b.state.records), need)
	if newCap > b.opts.MaxFullRecords {
		newCap = b.opts.MaxFullRecords
	}
	if newCap < need {
		return ErrFullRecordLimit
	}
	delta := int64(newCap-cap(b.state.records)) * int64(unsafe.Sizeof(fullRecordMeta{}))
	if delta > b.opts.MaxFullIndexBytes-b.logicalBytes {
		return ErrFullIndexLimit
	}
	next := make([]fullRecordMeta, len(b.state.records), newCap)
	if err := copyFullRecords(b.ctx, next, b.state.records); err != nil {
		return err
	}
	b.state.records = next
	b.logicalBytes += delta
	return nil
}

func (b *fullIndexBuilder) markPending() {
	if b.state.status != fullIndexInvalid {
		b.state.status = fullIndexPending
		b.state.err = ErrFullIndexIncomplete
	}
}

func (b *fullIndexBuilder) markInvalid(err error) {
	b.state.status = fullIndexInvalid
	if b.state.err == nil || !errors.Is(b.state.err, ErrMalformedRecord) {
		b.state.err = err
	}
}
