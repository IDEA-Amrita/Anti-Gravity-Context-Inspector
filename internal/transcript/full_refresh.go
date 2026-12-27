package transcript

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
)

// fullScanGate serializes all writers. Only the published pointer is
// shared with observers. A retired prefix cannot participate in selection.
type refreshLifecycle struct {
	baseline   *fullIndexState
	observed   os.FileInfo
	generation uint64
	checkpoint func(string) // per-reader deterministic test barriers
}

func (r *FileReader) checkpoint(stage string) {
	if fn := r.refresh.checkpoint; fn != nil {
		fn(stage)
	}
}

// observe compares both the descriptor and path with the highest observed
// version, including sizes seen on failed or cancelled attempts.
func (r *FileReader) observe(info os.FileInfo) error {
	prev := r.refresh.observed
	if prev == nil || !os.SameFile(prev, info) || info.Size() < prev.Size() ||
		info.Size() == prev.Size() && !sameSnapshot(prev, info) {
		return r.staleFull()
	}
	r.refresh.observed = info
	return nil
}

func (r *FileReader) retire(state *fullIndexState) {
	r.fullMu.Lock()
	r.fullIndex = &fullIndexState{status: fullIndexInvalid, err: ErrFullSnapshotStale}
	r.refresh.baseline = state
	r.fullMu.Unlock()
}

// Never use an identity result from a generation after observing growth.
func (r *FileReader) validateCapture(f *os.File, captured os.FileInfo, base *fullIndexState) error {
	fd, e := f.Stat()
	path, pe := os.Stat(r.fullPath)
	if e != nil || pe != nil {
		if base != nil {
			r.staleFull()
		}
		return errors.Join(ErrFullSnapshotStale, e, pe)
	}
	if sameSnapshot(captured, fd) && sameSnapshot(captured, path) {
		return nil
	}
	if base != nil {
		if r.observe(fd) == nil && r.observe(path) == nil {
			r.retire(base)
		}
	}
	return ErrFullSnapshotStale
}

// Caller holds fullScanGate. At most one construction attempt per call.
func (r *FileReader) ensureFullIndex(ctx context.Context) (*fullIndexState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	current := r.fullIndexSnapshot()
	if r.refresh.baseline != nil {
		current = nil
	}
	// A terminated invalid prefix cannot be repaired by extending the file.
	// A zero-information invalid state is the permanent stale sentinel.
	if current != nil && current.status == fullIndexInvalid && !current.replayable {
		return nil, current.err
	}
	base := current
	if base == nil {
		base = r.refresh.baseline
	}
	f, err := openRegularFull(r.fullPath)
	if err != nil {
		if base != nil {
			return nil, errors.Join(r.staleFull(), err)
		}
		return nil, fmt.Errorf("%w: %w", ErrFullLogUnavailable, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if base != nil {
			return nil, errors.Join(r.staleFull(), err)
		}
		return nil, errors.Join(ErrFullLogUnavailable, err)
	}
	if base != nil {
		if err := r.observe(info); err != nil {
			return nil, errors.Join(err, ctx.Err())
		}
		grew := info.Size() > base.snapshotSize
		if grew && current != nil {
			r.retire(base)
		}
		if err := r.validateCapture(f, info, base); err != nil {
			return nil, errors.Join(err, ctx.Err())
		}
		if grew && current != nil && current.status == fullIndexComplete {
			return nil, errors.Join(ErrFullSnapshotStale, ctx.Err())
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !grew {
			if current == nil || !sameSnapshot(base.info, info) {
				return nil, r.staleFull()
			}
			return current, current.err
		}
	}
	candidate, buildErr := r.scanGeneration(ctx, f, info, base)
	if errors.Is(buildErr, ErrFullSnapshotStale) && base != nil {
		r.staleFull()
	}
	if buildErr == nil {
		r.checkpoint("publish")
	}
	if err := r.validateCapture(f, info, base); err != nil {
		return nil, errors.Join(err, buildErr, ctx.Err())
	}
	if buildErr != nil {
		return nil, errors.Join(buildErr, ctx.Err())
	}
	r.fullMu.Lock()
	defer r.fullMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.refresh.generation++
	candidate.generation = r.refresh.generation
	r.refresh.observed = info
	r.refresh.baseline = nil
	r.fullIndex = candidate
	return candidate, candidate.err
}

func copyFullRecords(ctx context.Context, dst, src []fullRecordMeta) error {
	for len(src) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(256, len(src))
		copy(dst[:n], src[:n])
		dst, src = dst[n:], src[n:]
	}
	return ctx.Err()
}

// Sum leaves the hash live. Replay bytes already verified in the old tail
// pass through the parser again but are never fed to the digest twice.
func (r *FileReader) verifyPrefix(ctx context.Context, f *os.File, base *fullIndexState, h hash.Hash) error {
	buf := make([]byte, 64<<10)
	for pos := int64(0); pos < base.snapshotSize; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buf[:min(int64(len(buf)), base.snapshotSize-pos)]
		if _, err := f.ReadAt(chunk, pos); err != nil {
			return err
		}
		h.Write(chunk)
		pos += int64(len(chunk))
		r.checkpoint("verify")
	}
	if [sha256.Size]byte(h.Sum(nil)) != base.digest {
		return ErrFullSnapshotStale
	}
	return ctx.Err()
}

func (r *FileReader) scanGeneration(ctx context.Context, f *os.File, info os.FileInfo, base *fullIndexState) (*fullIndexState, error) {
	size := info.Size()
	if size < 0 || size > r.opts.MaxFullSnapshotBytes {
		return nil, ErrFullSnapshotLimit
	}
	if fullSnapshotCapturedTestHook != nil {
		hook := fullSnapshotCapturedTestHook
		fullSnapshotCapturedTestHook = nil
		hook(r.fullPath, size)
	}
	h := sha256.New()
	b := fullIndexBuilder{ctx: ctx, opts: r.opts, profile: r.profile, checkpoint: r.refresh.checkpoint,
		state: fullIndexState{info: info, profileName: r.profile.name(), status: fullIndexComplete, snapshotSize: size, stableEnd: size}}
	var start, verified int64
	if base != nil {
		start, verified = base.stableEnd, base.snapshotSize
		validRange := start >= 0 && start <= verified && verified < size && base.hasTail == (start < verified)
		validPrefix := !base.invalidPrefix && len(base.records) == base.committedFrames
		if !validRange || !validPrefix || base.profileName != b.state.profileName {
			return nil, ErrFullSnapshotStale
		}
		if err := r.verifyPrefix(ctx, f, base, h); err != nil {
			return nil, err
		}
		b.recordsSeen = base.committedFrames
		b.state.committedFrames = base.committedFrames
		b.logicalBytes = base.logicalBytes
		if b.logicalBytes < 0 || b.logicalBytes > r.opts.MaxFullIndexBytes {
			return nil, ErrFullIndexLimit
		}
		if len(base.records) > 0 {
			b.state.records = make([]fullRecordMeta, len(base.records), cap(base.records))
		}
		r.checkpoint("copy")
		if err := copyFullRecords(ctx, b.state.records, base.records); err != nil {
			return nil, err
		}
	}
	tail := io.NewSectionReader(f, start, verified-start)
	suffix := io.NewSectionReader(f, verified, size-verified)
	input := io.MultiReader(tail, io.TeeReader(suffix, h))
	if err := streamJSONLRange(ctx, input, start, r.opts.MaxFullRecordBytes, ErrFullRecordTooLarge, "full transcript", b.visit); err != nil {
		return nil, err
	}
	for _, part := range []*io.SectionReader{tail, suffix} {
		n, err := part.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		if n != part.Size() {
			return nil, ErrFullSnapshotStale
		}
	}
	s := &b.state
	expectedFrames := s.committedFrames
	if s.hasTail {
		expectedFrames++
	}
	if s.stableEnd < start || s.stableEnd > size || s.hasTail != (s.stableEnd < size) || b.recordsSeen != expectedFrames {
		return nil, ErrFullSnapshotStale
	}
	if len(s.records) > 0 {
		last := s.records[len(s.records)-1]
		if last.offset < 0 || last.length <= 0 || last.offset >= s.stableEnd-last.length {
			return nil, ErrFullSnapshotStale
		}
	}
	s.replayable = s.hasTail && !s.invalidPrefix
	s.verifiedBytes = verified
	s.parsedBytes = size - start
	s.logicalBytes = b.logicalBytes
	s.digest = [sha256.Size]byte(h.Sum(nil))
	return s, nil
}
