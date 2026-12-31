package transcript

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"

	"time"
)

type identity struct {
	Step         *int `json:"step_index"`
	Source, Type string
}
type candidate struct {
	id     identity
	span   ByteSpan
	digest [32]byte
}
type generation struct {
	info             os.FileInfo
	textBytes        int64
	digest           [32]byte
	end              int64
	rows             []candidate
	pending          bool
	elapsed          time.Duration
	verified, parsed int64
}

func sameVersion(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (r *Resolver) point(s string) {
	if r.boundary != nil {
		r.boundary(s)
	}
}

func (r *Resolver) poison(e error) error {
	r.discardPayloads()
	r.invalid = true
	r.generation = nil
	return errors.Join(ErrFullSnapshotStale, e)
}

// If metadata or prefix bytes could not be observed, fail this request closed
// and authenticate the entire observed generation on retry. Proven replacement,
// shrink, digest mismatch or disappearance still permanently revokes authority.
func (r *Resolver) observationError(e error) error {
	if errors.Is(e, os.ErrNotExist) {
		return r.poison(e)
	}
	r.discardPayloads()
	r.recheck = true
	return errors.Join(ErrFullSnapshotStale, e)
}

func (r *Resolver) verifyPrefix(ctx context.Context, f *os.File, size int64, want [32]byte, h hash.Hash) (int64, error) {
	var src io.ReaderAt = f
	if r.prefixReader != nil {
		src = r.prefixReader(f)
	}
	return VerifyPrefix(ctx, src, size, want, h, func() { r.point("prefix") })
}

func (r *Resolver) prefixFailure(ctx context.Context, err error) error {
	if errors.Is(err, ErrFullSnapshotStale) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, os.ErrNotExist) {
		return r.poison(err)
	}
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return ctx.Err()
	}
	return r.observationError(err)
}

func (r *Resolver) validate(f *os.File, info os.FileInfo) error {
	fd, e := f.Stat()
	path, p := os.Stat(r.full)
	if e != nil || p != nil {
		return r.observationError(errors.Join(e, p))
	}
	for _, v := range []os.FileInfo{fd, path} {
		if !os.SameFile(info, v) || v.Size() < info.Size() || v.Size() == info.Size() && !sameVersion(info, v) {
			return r.poison(nil)
		}
	}
	if !sameVersion(info, fd) || !sameVersion(info, path) {
		return ErrFullSnapshotStale
	}
	return nil
}

func (r *Resolver) build(ctx context.Context, f *os.File, info os.FileInfo) (*generation, error) {
	start := time.Now()
	l := r.limits
	if last := r.observed; last != nil && (!os.SameFile(last, info) || info.Size() < last.Size() || info.Size() == last.Size() && !sameVersion(last, info)) {
		return nil, r.poison(nil)
	}
	if r.observed != nil && !sameVersion(r.observed, info) {
		r.discardPayloads()
	}
	r.observed = info
	if info.Size() > l.SnapshotBytes {
		return nil, ErrFullSnapshotLimit
	}
	g := &generation{info: info}

	h := sha256.New()
	if old := r.generation; old != nil {
		if !os.SameFile(old.info, info) || info.Size() < old.info.Size() {
			return nil, r.poison(nil)
		}
		if info.Size() == old.info.Size() {
			if !sameVersion(info, old.info) {
				return nil, r.poison(nil)
			}
			if r.recheck {
				if _, err := r.verifyPrefix(ctx, f, old.info.Size(), old.digest, h); err != nil {
					return nil, r.prefixFailure(ctx, err)
				}
			}
			return old, nil
		}
		count, err := r.verifyPrefix(ctx, f, old.info.Size(), old.digest, h)
		g.verified = count
		if err != nil {
			return nil, r.prefixFailure(ctx, err)
		}
		g.end = old.end
		// Reserve a small suffix once. A clone at exact length followed
		// by append otherwise copies the entire verified index twice.
		capacity := min(l.Records, len(old.rows)+16, int(min(l.MetadataBytes/128, 50000)))
		g.rows = make([]candidate, len(old.rows), max(len(old.rows), capacity))
		copy(g.rows, old.rows)
		// Prefix verification already authenticated these immutable headers.
		// Carry forward their exact variable-size charge.
		g.textBytes = old.textBytes
	}
	tail := io.NewSectionReader(f, g.end, g.verified-g.end)
	suffix := io.NewSectionReader(f, g.verified, info.Size()-g.verified)
	reader := bufio.NewReaderSize(io.MultiReader(tail, io.TeeReader(suffix, h)), 64<<10)
	for {
		line, e := ReadFrame(ctx, reader, l.FullBytes)
		if errors.Is(e, ErrRecordTooLarge) {
			return nil, ErrFullRecordTooLarge
		}
		if e != nil && e != io.EOF {
			return nil, e
		}
		g.parsed += int64(len(line))
		if e == io.EOF {
			g.pending = len(line) > 0
			break
		}
		if len(g.rows) >= l.Records {
			return nil, ErrFullRecordLimit
		}
		if int64(len(g.rows)+1) > l.MetadataBytes/128 {
			return nil, ErrFullIndexLimit
		}
		obj, err := validateDepth(ctx, line, l.Depth)
		if err != nil {
			return nil, errors.Join(ErrFullIndexIncomplete, err)
		}
		id, err := readIdentity(line, obj, true)
		if err != nil {
			return nil, errors.Join(ErrFullIndexIncomplete, err)
		}
		g.textBytes += int64(len(id.Source) + len(id.Type))
		if g.textBytes > l.MetadataBytes-int64(len(g.rows)+1)*128 {
			return nil, ErrFullIndexLimit
		}
		if len(g.rows) == 256 && g.end > 0 {
			guess := min(info.Size()/max(1, g.end/256)+1, int64(l.Records), l.MetadataBytes/128, 50000)
			if guess > int64(cap(g.rows)) {
				rows := make([]candidate, len(g.rows), guess)
				copy(rows, g.rows)
				g.rows = rows
			}
		}
		g.rows = append(g.rows, candidate{id, ByteSpan{g.end, int64(len(line))}, sha256.Sum256(line)})
		g.end += int64(len(line))
	}
	if g.end != info.Size() && !g.pending {
		return nil, ErrFullSnapshotStale
	}
	for _, s := range []*io.SectionReader{tail, suffix} {
		n, e := s.Seek(0, io.SeekCurrent)
		if e != nil || n != s.Size() {
			return nil, errors.Join(ErrFullSnapshotStale, e)
		}
	}
	copy(g.digest[:], h.Sum(nil))
	g.elapsed = time.Since(start)
	return g, nil
}

// Generation-dependent conclusions are kept separate from operational failures.
func (r *Resolver) recoverRecord(ctx context.Context, m StepMetadata, work *request, compact func() error) (RecordResult, error) {
	epoch := work.key.hint
	if epoch>>32 != r.epoch {
		return RecordResult{}, r.poison(nil)
	}
	checkHint := func() error {
		if r.owner.fullEpoch.Load() != epoch {
			return ErrFullSnapshotStale
		}
		return nil
	}
	if r.invalid {
		return RecordResult{}, ErrFullSnapshotStale
	}
	f, e := os.Open(r.full)
	if e != nil {
		if r.generation != nil {
			return RecordResult{}, r.observationError(e)
		}
		return RecordResult{}, errors.Join(ErrFullLogUnavailable, e)
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return RecordResult{}, e
	}
	if !info.Mode().IsRegular() {
		return RecordResult{}, r.poison(nil)
	}
	g, build := r.build(ctx, f, info)
	r.point("publish")
	if err := errors.Join(r.validate(f, info), checkHint()); err != nil {
		if errors.Is(build, ErrFullIndexIncomplete) || errors.Is(build, ErrFullRecordTooLarge) || errors.Is(build, ErrFullRecordLimit) || errors.Is(build, ErrFullIndexLimit) || errors.Is(build, ErrFullSnapshotLimit) {
			build = nil
		}
		return RecordResult{}, errors.Join(err, build, r.check(ctx))
	}
	if e := errors.Join(compact(), checkHint(), r.check(ctx)); e != nil {
		if errors.Is(build, ErrFullIndexIncomplete) || errors.Is(build, ErrFullRecordTooLarge) || errors.Is(build, ErrFullRecordLimit) || errors.Is(build, ErrFullIndexLimit) || errors.Is(build, ErrFullSnapshotLimit) {
			build = nil
		}
		return RecordResult{}, errors.Join(e, build)
	}
	if err := errors.Join(build, r.check(ctx)); err != nil {
		return RecordResult{}, err
	}
	r.lockWithInterest(work, false)
	if e := errors.Join(r.check(ctx), checkHint()); e != nil {
		r.owner.mu.Unlock()
		return RecordResult{}, e
	}
	if g != r.generation {
		r.payloads.clear()
	}
	r.recheck = false
	r.generation = g
	cached := r.cacheLookup(work.key, VerifiedFull)
	r.owner.mu.Unlock()
	var match *candidate
	var conclusion, op error
	if cached != nil {
		// The generation is immutable and its unique match was already established.
		match = &g.rows[cached.index]
	} else if g.pending {
		conclusion = ErrFullIndexIncomplete
	} else {
		for i, c := range g.rows {
			if op = ctx.Err(); op != nil {
				break
			}
			if r.matches(m, c.id) {
				if match != nil {
					conclusion = ErrFullMatchAmbiguous
					break
				}
				match = &g.rows[i]
				work.index = i
			}
		}
		if match == nil && op == nil {
			conclusion = ErrFullMatchMissing
		}
	}
	r.point("selected")

	var raw []byte
	if conclusion == nil && op == nil {
		raw = make([]byte, match.span.Length)
		_, op = f.ReadAt(raw, match.span.Offset)
		if op == nil && sha256.Sum256(raw) != match.digest {
			op = r.poison(nil)
		}
		if op == nil && cached == nil {
			conclusion = fieldsAvailable(ctx, m, raw)
		}
	}
	r.point("fields")
	if (r.closeGroup(work) || cached != nil) && op == nil && match != nil && conclusion == nil {
		_, op = f.ReadAt(raw, match.span.Offset)
		if op == nil && sha256.Sum256(raw) != match.digest {
			op = r.poison(nil)
		}
	}
	stale := r.validate(f, info)
	failure := errors.Join(stale, op, compact(), checkHint(), r.check(ctx))
	if failure != nil {
		return RecordResult{}, failure
	}
	if conclusion != nil {
		return RecordResult{}, conclusion
	}
	if cached != nil {
		work.hit = true
		raw = cached.raw
	} else {
		raw = bytes.TrimSpace(raw)
	}
	return RecordResult{Raw: raw, Status: VerifiedFull}, nil
}

func fieldsAvailable(ctx context.Context, m StepMetadata, b []byte) error {
	o, e := parseRecordObjectContext(ctx, b)
	if e != nil {
		return e
	}
	if len(m.TruncatedFields) == 0 {
		return ErrFullFieldMissing
	}
	// VerifiedFull exposes the complete wire record. Check the same projection
	// as the streaming reader, even when only one preview field was selected.
	if err := canonicalKeys(o, "step_index", "source", "type", "status",
		"created_at", "model", "exit_code", "input_tokens", "cache_read_tokens",
		"output_tokens", "content", "thinking", "tool_calls", "truncated_fields"); err != nil {
		return errors.Join(ErrFullFieldType, err)
	}
	var record rawStep
	if err := json.Unmarshal(b, &record); err != nil {
		return errors.Join(ErrFullFieldType, err)
	}
	if _, ok := o["truncated_fields"]; ok && (record.TruncatedFields == nil || len(record.TruncatedFields) > 0) {
		return ErrFullFieldTruncated
	}
	// rawStep borrows the tool schema from the separate typed consumer.
	if calls := record.ToolCalls; len(calls) > 0 && !bytes.Equal(calls, []byte("null")) {
		if err := validateCalls(ctx, calls); err != nil {
			return err
		}
	}
	for _, k := range m.TruncatedFields {
		switch k {
		case "content", "thinking", "tool_calls":
		default:
			return ErrUnsupportedSelectionField
		}
		v, ok := o[k]
		if !ok || bytes.Equal(b[v.start:v.end], []byte("null")) {
			return ErrFullFieldMissing
		}
	}
	return ctx.Err()
}

// VerifyPrefix leaves the hash ready for a verified suffix. The optional
// checkpoint runs outside publication locks after each physical read.
func VerifyPrefix(ctx context.Context, f io.ReaderAt, size int64, want [32]byte, h hash.Hash, checkpoint func()) (int64, error) {
	buf := make([]byte, 64<<10)
	var off int64
	for off < size {
		if e := ctx.Err(); e != nil {
			return off, e
		}
		part := buf[:min(int64(len(buf)), size-off)]
		if _, e := f.ReadAt(part, off); e != nil {
			return off, e
		}
		h.Write(part)
		off += int64(len(part))
		if checkpoint != nil {
			checkpoint()
		}
	}
	if e := ctx.Err(); e != nil {
		return off, e
	}
	if !bytes.Equal(h.Sum(nil), want[:]) {
		return off, ErrFullSnapshotStale
	}
	return off, nil
}
