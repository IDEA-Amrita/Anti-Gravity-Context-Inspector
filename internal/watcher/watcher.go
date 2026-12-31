package watcher

import (
	"bufio"
	"context"
	"crypto/sha256"

	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

const defaultPollInterval = 300 * time.Millisecond

// Watcher performs read-only, incremental monitoring of an active Antigravity
// transcript.jsonl file and its optional companion transcript_full.jsonl.
type Watcher struct {
	transcriptPath string
	fullPath       string
	interval       time.Duration

	offset       int64
	nextRecordID int
	txInfo       os.FileInfo

	replayFull  bool
	fullOffset  int64
	fullDigest  [32]byte
	fullInfo    os.FileInfo
	fullNextRec int
	rejected    os.FileInfo
}

// ConfigFromSummary captures the whole cursor on the model owner. In
// particular, a delayed refresh must not look up a new identity for old offsets.
func ConfigFromSummary(s *transcript.SessionSummary, fullPath string) Config {
	return Config{
		TranscriptPath: s.FilePath,
		FullPath:       fullPath,
		InitialOffset:  s.ParsedBytes,
		InitialNextID:  s.TotalSteps,
		initialInfo:    s.CompactObservation(),
	}
}

// CheckHandoff screens out incompatible reload results before publication.
// Growth remains pending for the ordinary verified append transaction.
// Keep initialInfo as the baseline even after this check: the path can change
// again between validation and the watcher's first poll.
func (cfg Config) CheckHandoff() error {
	old := cfg.initialInfo
	if old == nil {
		return transcript.ErrCompactSnapshotChanged
	}
	now, err := os.Stat(cfg.TranscriptPath)
	if err != nil {
		return errors.Join(transcript.ErrCompactSnapshotChanged, err)
	}
	if !os.SameFile(old, now) || now.Size() < old.Size() || now.Size() == old.Size() && !now.ModTime().Equal(old.ModTime()) {
		return transcript.ErrCompactSnapshotChanged
	}
	return nil
}

// New creates a Watcher starting from cfg.InitialOffset and cfg.InitialNextID.
func New(cfg Config) *Watcher {
	interval := cfg.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	fullPath := cfg.FullPath
	if fullPath == "" {
		if fp, ok := transcript.ResolveCompanionFullPath(cfg.TranscriptPath); ok {
			fullPath = fp
		}
	}

	txInfo := cfg.initialInfo
	if txInfo == nil {
		txInfo, _ = statOpenFile(cfg.TranscriptPath)
	}

	return &Watcher{
		transcriptPath: cfg.TranscriptPath,
		fullPath:       fullPath,
		replayFull:     cfg.initialInfo != nil && cfg.FullPath != "",
		interval:       interval,
		offset:         cfg.InitialOffset,
		nextRecordID:   cfg.InitialNextID,
		txInfo:         txInfo,
	}
}

// Run polls at the configured interval until ctx is cancelled.
// Events are sent to out; nothing is sent when there are no changes.
func (w *Watcher) Run(ctx context.Context, out chan<- UpdateEvent) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ev, changed := w.poll(ctx)
			if !changed {
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

// PollOnce checks both transcript.jsonl and transcript_full.jsonl for changes.
// It returns (event, true) if new records, full-index updates, resets, or
// errors occurred, or (zero, false) if nothing changed.
func (w *Watcher) PollOnce() (UpdateEvent, bool) {
	return w.poll(context.Background())
}
func (w *Watcher) poll(ctx context.Context) (UpdateEvent, bool) {
	if err := ctx.Err(); err != nil {
		return UpdateEvent{Err: err}, true
	}
	now := time.Now()
	ev := UpdateEvent{At: now}

	info, err := statOpenFile(w.transcriptPath)
	if err != nil {
		ev.Err = fmt.Errorf("stat transcript: %w", err)
		return ev, true
	}

	replaced := w.txInfo != nil && !os.SameFile(w.txInfo, info)
	truncated := info.Size() < w.offset || w.txInfo != nil && info.Size() < w.txInfo.Size()

	rewrite := w.txInfo != nil && info.Size() == w.txInfo.Size() && !info.ModTime().Equal(w.txInfo.ModTime())
	if replaced || truncated || rewrite {
		summary, rerr := transcript.ParseFile(w.transcriptPath)
		if rerr != nil {
			ev.Err = fmt.Errorf("reload after reset: %w", rerr)
			return ev, true
		}
		w.offset = summary.ParsedBytes
		w.nextRecordID = summary.TotalSteps
		w.txInfo = summary.CompactObservation()
		w.fullOffset = 0
		w.fullInfo = nil
		w.fullNextRec = 0

		ev.Reset = true
		ev.ResetSummary = summary
		w.updateFull(ctx, &ev)
		return ev, true
	}

	w.txInfo = info

	if info.Size() > w.offset {
		oldOffset, oldID := w.offset, w.nextRecordID
		appended, rerr := w.readAppendedLines(ctx, info.Size())
		if rerr != nil {
			w.offset, w.nextRecordID = oldOffset, oldID
			ev.Err = rerr
			return ev, true
		}
		if w.offset > oldOffset {
			current, statErr := statOpenFile(w.transcriptPath)
			if statErr != nil || !os.SameFile(info, current) || current.Size() < w.offset {
				w.offset, w.nextRecordID = oldOffset, oldID
				ev.Err = errors.Join(transcript.ErrCompactSnapshotChanged, statErr)
				return ev, true
			}

			ev.CompactInfo = info
			ev.CommittedEnd = w.offset
			ev.NextRecordID = w.nextRecordID
			ev.Appended = appended
		}
	}

	w.updateFull(ctx, &ev)
	if ev.CompactInfo == nil && !ev.HasFullUpdate {
		return UpdateEvent{}, false
	}
	return ev, true
}

func (w *Watcher) readAppendedLines(ctx context.Context, end int64) ([]transcript.StepMetadata, error) {
	f, err := os.Open(w.transcriptPath)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}
	defer f.Close()

	if _, err := f.Seek(w.offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek transcript to %d: %w", w.offset, err)
	}

	reader := bufio.NewReaderSize(io.LimitReader(f, end-w.offset), 64*1024)
	var appended []transcript.StepMetadata
	var batchBytes int64
	curOffset := w.offset

	for {
		line, err := transcript.ReadFrame(ctx, reader, 2<<20)
		if err != nil && err != io.EOF {
			return nil, err
		}
		hasNewline := len(line) > 0 && line[len(line)-1] == '\n'
		if !hasNewline {
			// Incomplete trailing record: do not advance w.offset so it will
			// be re-read once the remainder is flushed.
			break
		}

		lineLen := int64(len(line))
		trimmed := transcript.TrimJSONSpace(line)
		if len(trimmed) > 0 {
			meta, perr := transcript.ParseAppend(line, curOffset, w.nextRecordID)
			if perr != nil {
				return appended, fmt.Errorf("parse appended line at offset %d: %w", curOffset, perr)
			}
			batchBytes, perr = transcript.CheckAppendBatch(batchBytes, meta)
			if perr != nil {
				return nil, perr
			}
			appended = append(appended, meta)
			w.nextRecordID++
		}
		curOffset += lineLen
		w.offset = curOffset

		if err != nil {
			if err == io.EOF {
				break
			}
			return appended, fmt.Errorf("read appended transcript: %w", err)
		}
	}

	return appended, nil
}

// A fresh watcher has no previous full-file cursor. On refresh or resume,
// replace any existing index even when the companion vanished or is empty.
func (w *Watcher) updateFull(ctx context.Context, ev *UpdateEvent) {
	deltas, reset := w.pollFullTranscript(ctx, &ev.Err)
	ev.FullReset = ev.Reset || w.replayFull || reset
	w.replayFull = false
	ev.FullDeltas = deltas
	ev.HasFullUpdate = len(deltas) > 0 || ev.FullReset
	if ev.HasFullUpdate && ev.Err == nil && w.fullInfo != nil {
		ev.FullPath = w.fullPath
	}
}

func (w *Watcher) pollFullTranscript(ctx context.Context, failure *error) (deltas []FullSpanDelta, fullReset bool) {
	return w.observeFull(ctx, failure, validateObservation)
}

// A successful observation authenticates a captured range through its final
// check. Publication and delivery do not extend that observation to a lease.
func validateObservation(f *os.File, name string, info os.FileInfo) error {
	fd, fe := f.Stat()
	path, pe := os.Stat(name)
	if fe != nil || pe != nil || !os.SameFile(fd, info) || !os.SameFile(path, info) || path.Size() != info.Size() || fd.Size() != info.Size() || !fd.ModTime().Equal(info.ModTime()) || !path.ModTime().Equal(info.ModTime()) {
		return errors.Join(transcript.ErrFullSnapshotStale, fe, pe)
	}

	return nil
}

func (w *Watcher) observeFull(ctx context.Context, failure *error, validate func(*os.File, string, os.FileInfo) error) (deltas []FullSpanDelta, fullReset bool) {

	if w.fullPath == "" {
		if fp, ok := transcript.ResolveCompanionFullPath(w.transcriptPath); ok {
			w.fullPath = fp
		} else {
			return nil, false
		}
	}

	info, err := statOpenFile(w.fullPath)
	if err != nil || info.IsDir() {
		if err == nil {
			err = fmt.Errorf("full path is a directory")
		}
		if !errors.Is(err, os.ErrNotExist) {
			return w.rejectFull(failure, err)
		}
		if w.rejected != nil {
			w.rejected = nil
			return w.rejectFull(failure, err)
		}
		if w.fullInfo != nil {
			w.fullInfo = nil
			w.fullOffset = 0
			w.fullNextRec = 0
			return nil, true
		}
		return nil, false
	}

	if last := w.rejected; last != nil {
		if os.SameFile(last, info) && last.Size() == info.Size() && last.ModTime().Equal(info.ModTime()) {
			return nil, false
		}
		w.rejected = nil
		fullReset = true
	}
	replaced := w.fullInfo != nil && !os.SameFile(w.fullInfo, info)
	truncated := info.Size() < w.fullOffset

	rewrite := w.fullInfo != nil && info.Size() == w.fullInfo.Size() && !info.ModTime().Equal(w.fullInfo.ModTime())
	if replaced || truncated || rewrite {
		w.fullOffset = 0
		w.fullNextRec = 0
		fullReset = true
	}
	w.fullInfo = info

	if info.Size() > 512<<20 {
		return w.rejectFull(failure, transcript.ErrFullSnapshotLimit)
	}
	if info.Size() <= w.fullOffset {
		return nil, fullReset
	}

	f, err := os.Open(w.fullPath)
	if err != nil {
		return w.rejectFull(failure, err)
	}
	defer f.Close()

	// Growth is only a hint. Authenticate committed bytes before extending spans.
	h := sha256.New()
	if w.fullOffset > 0 {
		_, cause := transcript.VerifyPrefix(ctx, f, w.fullOffset, w.fullDigest, h, nil)
		if errors.Is(cause, transcript.ErrFullSnapshotStale) {
			w.fullOffset, w.fullNextRec = 0, 0
			fullReset = true
			h.Reset()
		} else if cause != nil {
			return w.rejectFull(failure, cause)
		}
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(f, w.fullOffset, info.Size()-w.fullOffset), 64<<10)
	curOffset := w.fullOffset

	for {
		line, rerr := transcript.ReadFrame(ctx, reader, 4<<20)
		if rerr != nil && rerr != io.EOF {
			if errors.Is(rerr, transcript.ErrRecordTooLarge) {
				w.rejected = info
			}
			return w.rejectFull(failure, rerr)
		}
		hasNewline := len(line) > 0 && line[len(line)-1] == '\n'
		if !hasNewline {
			break
		}
		lineLen := int64(len(line))
		trimmed := transcript.TrimJSONSpace(line)
		if len(trimmed) > 0 {
			step, err := transcript.HeaderStep(ctx, trimmed)
			if err != nil {
				if ctx.Err() != nil {
					return w.rejectFull(failure, errors.Join(ctx.Err(), err))
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return w.rejectFull(failure, err)
				}
				w.rejected = info
				return w.rejectFull(failure, errors.Join(transcript.ErrMalformedRecord, err))
			}
			if w.fullNextRec >= 50000 {
				w.rejected = info
				return w.rejectFull(failure, transcript.ErrFullRecordLimit)
			}
			deltas = append(deltas, FullSpanDelta{
				RecordID:  w.fullNextRec,
				StepIndex: step,
				Span: transcript.ByteSpan{
					Offset: curOffset,
					Length: lineLen,
				},
			})
			w.fullNextRec++
		}
		h.Write(line)
		curOffset += lineLen
		w.fullOffset = curOffset

		if rerr != nil {
			break
		}
	}

	if err := validate(f, w.fullPath, info); err != nil {
		return w.rejectFull(failure, err)
	}
	if err := ctx.Err(); err != nil {
		return w.rejectFull(failure, err)
	}
	copy(w.fullDigest[:], h.Sum(nil))
	return deltas, fullReset
}

// Stat the open handle so Windows captures the identity of this file even
// if another process replaces the path before the next poll.
func statOpenFile(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// Reject the entire batch. The next successful read must replay from ordinal zero.
func (w *Watcher) rejectFull(dst *error, cause error) ([]FullSpanDelta, bool) {
	*dst = fmt.Errorf("full transcript at byte %d: %w", w.fullOffset, cause)
	w.fullOffset, w.fullNextRec = 0, 0
	w.fullInfo = nil
	return nil, true
}
