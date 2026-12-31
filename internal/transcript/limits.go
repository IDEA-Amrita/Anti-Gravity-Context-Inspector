package transcript

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
)

// seals bind the physical ordinal to the original metadata and wire digest.
// EstimatedTokens is the only model-owned, mutable record weight.
func seal(m StepMetadata) [32]byte {
	m.EstimatedTokens = 0
	h := sha256.New()
	h.Write(m.digest[:])
	if err := json.NewEncoder(h).Encode(m); err != nil {
		panic(err)
	}
	return [32]byte(h.Sum(nil))
}

type snapshot struct {
	mu        sync.Mutex
	seals     [][32]byte
	limits    Limits
	fullEpoch atomic.Uint64
	info      os.FileInfo
	life      context.Context
	cancel    context.CancelFunc
}
type Limits struct {
	// Zero selects provisional defaults. A negative cache limit disables retention.
	CacheEntries                                          int
	CacheBytes                                            int64
	CompactBytes, FullBytes, SnapshotBytes, MetadataBytes int64
	Records, Diagnostics, Reads, Depth                    int
}

func (l Limits) defaults() Limits {
	if l.CacheEntries == 0 {
		l.CacheEntries = 64
	}
	if l.CacheBytes == 0 {
		l.CacheBytes = 2 << 20
	}
	l.CacheEntries = min(l.CacheEntries, 1024)
	l.CacheBytes = min(l.CacheBytes, 16<<20)
	if l.CompactBytes <= 0 || l.CompactBytes > 1<<62 {
		l.CompactBytes = 2 << 20
	}
	if l.FullBytes <= 0 || l.FullBytes > 1<<62 {
		l.FullBytes = 4 << 20
	}
	if l.SnapshotBytes <= 0 {
		l.SnapshotBytes = 512 << 20
	}
	if l.MetadataBytes <= 0 {
		l.MetadataBytes = defaultMetadataBytes
	}
	if l.Records <= 0 {
		l.Records = 50000
	}
	if l.Diagnostics <= 0 {
		l.Diagnostics = 128
	}
	if l.Reads <= 0 {
		l.Reads = 2
	}
	if l.Depth <= 0 || l.Depth > maxJSONNestingDepth {
		l.Depth = maxJSONNestingDepth
	}
	return l
}

func newSnapshot(info os.FileInfo) *snapshot {
	ctx, cancel := context.WithCancel(context.Background())
	return &snapshot{info: info, life: ctx, cancel: cancel}
}

// CompactObservation is the file identity and version captured with this
// summary's cursor. The observed size can include an uncommitted EOF tail.
func (s *SessionSummary) CompactObservation() os.FileInfo {
	if s == nil || s.snapshot == nil {
		return nil
	}
	return s.snapshot.info
}

// SelectionContext ends when the current snapshot is superseded or retired.
func (s *SessionSummary) SelectionContext() context.Context {
	if s.snapshot == nil {
		return context.Background()
	}
	return s.snapshot.life
}

// RetireSelections invalidates outstanding work even when RecordIDs are reused.

func (s *SessionSummary) RetireSelections() {
	if s != nil && s.snapshot != nil {
		s.snapshot.mu.Lock()
		defer s.snapshot.mu.Unlock()
		s.snapshot.cancel()
	}
}

// AdvanceSnapshot verifies a proposed append before committing it on the model owner.
// A newly parsed session is required after replacement.
func (s *SessionSummary) AdvanceSnapshot(info os.FileInfo) error {
	if s.snapshot == nil {
		return ErrSelection
	}
	old := s.snapshot
	if info == nil || !os.SameFile(old.info, info) || info.Size() < s.ParsedBytes || info.Size() < old.info.Size() {
		return ErrCompactSnapshotChanged
	}
	rows, err := s.checkedAppend(info)
	if err != nil {
		return err
	}
	next := newSnapshot(info)
	next.limits = old.limits
	next.seals = make([][32]byte, 0, len(rows))
	for i, m := range rows {
		if i < len(old.seals) {
			next.seals = append(next.seals, old.seals[i])
		} else {
			next.seals = append(next.seals, seal(m))
		}
		rows[i].owner = next
	}
	old.mu.Lock()
	defer old.mu.Unlock()
	if old.life.Err() != nil {
		return ErrRetired
	}
	s.snapshot, s.Steps = next, rows
	old.cancel()
	return nil
}

func ParseAppend(line []byte, off int64, id int) (StepMetadata, error) {
	l := Limits{}.defaults()
	if id < 0 || id >= l.Records {
		return StepMetadata{}, ErrCompactRecordLimit
	}
	m, e := ParseLine(TrimJSONSpace(line), off, int64(len(line)), id)
	m.digest = sha256.Sum256(line)
	return m, e
}

// ObserveFull invalidates in-flight results. Only a fresh read can verify the suffix.
func (s *SessionSummary) ObserveFull(reset bool) {
	if s == nil || s.snapshot == nil {
		return
	}
	s.snapshot.mu.Lock()
	defer s.snapshot.mu.Unlock()
	if reset {
		s.snapshot.fullEpoch.Add(1 << 32)
	} else {
		s.snapshot.fullEpoch.Add(1)
	}
}

func (s *SessionSummary) checkedAppend(info os.FileInfo) ([]StepMetadata, error) {
	old := s.snapshot
	n := len(old.seals)
	if len(s.Steps) < n {
		return nil, ErrSelection
	}
	if len(s.Steps) > old.limits.Records || int64(len(s.Steps)) > old.limits.MetadataBytes/288 {
		return nil, ErrCompactRecordLimit
	}
	f, e := os.Open(s.FilePath)
	if e != nil {
		return nil, errors.Join(ErrCompactSnapshotChanged, e)
	}
	defer f.Close()
	verify := func() error {
		fd, a := f.Stat()
		path, b := os.Stat(s.FilePath)
		if a != nil || b != nil || !sameVersion(info, fd) || !sameVersion(info, path) {
			return errors.Join(ErrCompactSnapshotChanged, a, b)
		}
		return nil
	}
	if e = verify(); e != nil {
		return nil, e
	}
	// Check previously published record bytes on the same descriptor as
	// the suffix. A same-inode rewrite plus growth can otherwise look like append.
	prefix := bufio.NewReaderSize(io.NewSectionReader(f, 0, info.Size()), 64<<10)
	rows := slices.Clone(s.Steps)
	var off, cost int64
	for i, m := range rows {
		if m.RecordID != i || m.Span.Offset < off || m.Span.Length <= 0 || m.Span.Length > info.Size()-m.Span.Offset {
			return nil, ErrSelection
		}
		if i < n && (m.owner != old || seal(m) != old.seals[i]) {
			return nil, ErrSelection
		}
		if i >= n && m.owner != nil {
			return nil, ErrSelection
		}
		cost += rowCost(m)
		if cost > old.limits.MetadataBytes {
			return nil, ErrCompactRecordLimit
		}
		if i < n {
			for off < m.Span.Offset {
				gap, err := ReadFrame(old.life, prefix, old.limits.CompactBytes)
				if err != nil || len(TrimJSONSpace(gap)) != 0 {
					return nil, errors.Join(ErrCompactSnapshotChanged, err)
				}
				off += int64(len(gap))
			}
			frame, err := ReadFrame(old.life, prefix, old.limits.CompactBytes)
			// A valid provisional EOF record can gain its first delimiter.
			if i == n-1 && int64(len(frame)) > m.Span.Length {
				suffix := frame[m.Span.Length:]
				if len(suffix) != 1 || suffix[0] != 10 {
					if len(suffix) != 2 || suffix[0] != 13 || suffix[1] != 10 {
						return nil, ErrCompactSnapshotChanged
					}
				}
			}
			if err != nil || off != m.Span.Offset || int64(len(frame)) < m.Span.Length || i < n-1 && int64(len(frame)) != m.Span.Length || sha256.Sum256(frame[:m.Span.Length]) != m.digest {
				return nil, errors.Join(ErrCompactSnapshotChanged, err)
			}
			off = m.Span.Offset + int64(len(frame))
		}
	}
	reader := prefix
	for i := n; i < len(rows); {
		line, err := ReadFrame(old.life, reader, old.limits.CompactBytes)
		if err != nil {
			return nil, errors.Join(ErrCompactSnapshotChanged, err)
		}
		if len(TrimJSONSpace(line)) > 0 {
			m, err := parseContext(old.life, TrimJSONSpace(line), off, int64(len(line)), old.limits.Depth)
			m.RecordID = i
			m.digest = sha256.Sum256(line)
			if err != nil || seal(m) != seal(rows[i]) || m.EstimatedTokens != rows[i].EstimatedTokens {
				return nil, errors.Join(ErrSelection, err)
			}
			rows[i] = m
			i++
		}
		off += int64(len(line))
	}
	// The last supplied span cannot prove that all committed rows were sent.
	// Scan to the captured end, allowing only blank frames or a pending tail.
	for off < info.Size() {
		line, e := ReadFrame(old.life, reader, old.limits.CompactBytes)
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if len(TrimJSONSpace(line)) != 0 {
			return nil, ErrSelection
		}
		off += int64(len(line))
	}
	if off != s.ParsedBytes {
		return nil, ErrSelection
	}
	return rows, verify()
}

// CheckAppendBatch bounds temporary retained rows before a watcher event is sent.
// The session's own cumulative, possibly lower budget is checked by AdvanceSnapshot.
func CheckAppendBatch(used int64, m StepMetadata) (int64, error) {
	cost := rowCost(m)
	if used < 0 || cost > defaultMetadataBytes-used {
		return used, ErrCompactRecordLimit
	}
	return used + cost, nil
}

const defaultMetadataBytes = 32 << 20

func rowCost(m StepMetadata) int64 {
	v := int64(288 + len(m.Source) + len(m.Type) + len(m.Model) + len(m.Status) + len(m.CreatedAt))
	for _, names := range [][]string{m.ToolNames, m.TruncatedFields} {
		for _, name := range names {
			v += 16 + int64(len(name))
		}
	}
	return v
}
