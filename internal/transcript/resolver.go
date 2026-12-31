package transcript

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"slices"
	"sync/atomic"
)

var ErrRetired = errors.New("retired transcript generation")
var ErrSelection = errors.New("invalid selection")
var ErrCompactSnapshotChanged = errors.New("compact snapshot changed")

type RecordStatus uint8

const (
	Compact RecordStatus = iota
	VerifiedFull
)

type RecordResult struct {
	Raw      []byte
	Status   RecordStatus
	Fallback error
}
type Resolver struct {
	owner      *snapshot
	epoch      uint64
	steps      []StepMetadata
	path, full string
	limits     Limits
	writer     chan struct{}
	// The snapshot lock protects admission and cache metadata only.
	active     map[requestKey]*request
	space      chan struct{}
	payloads   payloadLRU
	life       context.Context
	cancel     context.CancelFunc
	retired    atomic.Bool
	generation *generation
	invalid    bool
	recheck    bool
	observed   os.FileInfo
	// Only tests install a matching rule or fault-injection hooks.
	matches      func(StepMetadata, identity) bool
	boundary     func(string)
	prefixReader func(*os.File) io.ReaderAt
}

func OpenResolver(ctx context.Context, s *SessionSummary, full string, l Limits) (*Resolver, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if s == nil || s.snapshot == nil {
		return nil, ErrSelection
	}
	l = l.defaults()
	if s.snapshot.life.Err() != nil {
		return nil, ErrRetired
	}
	if len(s.Steps) != len(s.snapshot.seals) {
		return nil, ErrSelection
	}
	if len(s.Steps) > l.Records || int64(len(s.Steps)) > l.MetadataBytes/288 {
		return nil, ErrCompactRecordLimit
	}
	r := &Resolver{
		owner: s.snapshot, path: s.FilePath, full: full, limits: l,
		active: make(map[requestKey]*request),
		writer: make(chan struct{}, 1),
	}
	r.steps = make([]StepMetadata, 0, len(s.Steps))
	var used int64
	for i, m := range s.Steps {
		used += rowCost(m)
		if used > l.MetadataBytes {
			return nil, ErrCompactRecordLimit
		}
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if seal(m) != s.snapshot.seals[i] || m.owner != s.snapshot || m.RecordID != i || m.Span.Offset < 0 || m.Span.Length <= 0 || m.Span.Length > s.snapshot.info.Size()-m.Span.Offset || m.Span.Length > l.CompactBytes+2 {
			return nil, ErrSelection
		}
		m.ToolNames = slices.Clone(m.ToolNames)
		if m.ExitCode != nil {
			x := *m.ExitCode
			m.ExitCode = &x
		}
		m.TruncatedFields = slices.Clone(m.TruncatedFields)
		r.steps = append(r.steps, m)
	}
	r.epoch = s.snapshot.fullEpoch.Load() >> 32
	r.life, r.cancel = context.WithCancel(context.Background())
	return r, nil
}

func (r *Resolver) Retire() {
	r.owner.mu.Lock()
	defer r.owner.mu.Unlock()
	r.retired.Store(true)
	r.cancel()
	r.payloads.clear()
}

func (r *Resolver) check(ctx context.Context) error {
	if r.retired.Load() || r.owner.life.Err() != nil {
		return errors.Join(ErrRetired, ctx.Err())
	}
	return ctx.Err()
}

func (r *Resolver) Resolve(ctx context.Context, m StepMetadata) (RecordResult, error) {
	if e := r.check(ctx); e != nil {
		return RecordResult{}, e
	}
	if m.RecordID < 0 || m.RecordID >= len(r.steps) {
		return RecordResult{}, ErrSelection
	}
	s := r.steps[m.RecordID]
	if seal(m) != r.owner.seals[m.RecordID] || m.owner != r.owner || m.Span != s.Span || m.StepIndex != s.StepIndex || m.Source != s.Source || m.Type != s.Type || m.digest != s.digest || !slices.Equal(m.TruncatedFields, s.TruncatedFields) {
		return RecordResult{}, ErrSelection
	}
	return r.join(ctx, s)
}

// Each operation owns its descriptor. A cached decode is reusable only
// after the selected physical frame has passed the ordinary file checks.
func (r *Resolver) readRecord(ctx context.Context, s StepMetadata, work *request) (RecordResult, error) {
	f, e := os.Open(r.path)
	if e != nil {
		return RecordResult{}, errors.Join(ErrCompactSnapshotChanged, e)
	}
	defer f.Close()
	read := func() ([]byte, error) {
		if err := r.check(ctx); err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil || !os.SameFile(info, r.owner.info) || info.Size() < r.owner.info.Size() {
			return nil, errors.Join(ErrCompactSnapshotChanged, err)
		}
		b := make([]byte, s.Span.Length)
		_, err = f.ReadAt(b, s.Span.Offset)
		if err != nil || sha256.Sum256(b) != s.digest {
			return nil, errors.Join(ErrCompactSnapshotChanged, err)
		}
		if b[len(b)-1] != 10 && info.Size() > s.Span.Offset+s.Span.Length {
			var tail [2]byte
			n, err := f.ReadAt(tail[:], s.Span.Offset+s.Span.Length)
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			if n == 0 || tail[0] != 10 && tail != [2]byte{13, 10} {
				return nil, ErrCompactSnapshotChanged
			}
		}
		path, err := os.Stat(r.path)
		if err != nil || !os.SameFile(info, path) || path.Size() < info.Size() || path.Size() == info.Size() && !path.ModTime().Equal(info.ModTime()) {
			return nil, errors.Join(ErrCompactSnapshotChanged, err)
		}
		return bytes.TrimSpace(b), r.check(ctx)
	}
	b, e := read()
	if e != nil {
		return RecordResult{}, e
	}
	r.point("compact")
	if len(s.TruncatedFields) == 0 {
		work.hit = r.compactHit(work.key, b)
	}
	if !work.hit {
		decoded, err := parseContext(ctx, b, s.Span.Offset, s.Span.Length, r.limits.Depth)
		if err != nil {
			return RecordResult{}, err
		}
		if decoded.StepIndex != s.StepIndex || decoded.Source != s.Source || decoded.Type != s.Type || !slices.Equal(decoded.TruncatedFields, s.TruncatedFields) {
			return RecordResult{}, ErrSelection
		}
	}
	if e := r.check(ctx); e != nil {
		return RecordResult{}, e
	}
	if len(s.TruncatedFields) == 0 || r.matches == nil {
		if r.closeGroup(work) {
			if _, e := read(); e != nil {
				return RecordResult{}, e
			}
		}
	}
	if len(s.TruncatedFields) == 0 {
		return RecordResult{Raw: b}, nil
	}
	if r.matches == nil {
		return RecordResult{Raw: b, Fallback: ErrMatchingUnsupported}, nil
	}
	select {
	case r.writer <- struct{}{}:
		work.writing = true
	case <-ctx.Done():
		return RecordResult{}, r.check(ctx)
	}
	return r.recoverRecord(ctx, s, work, func() error { _, e := read(); return e })
}
