package watcher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

const defaultPollInterval = 300 * time.Millisecond

type fileID struct {
	dev   uint64
	ino   uint64
	valid bool
}

// Watcher performs read-only, incremental monitoring of an active Antigravity
// transcript.jsonl file and its optional companion transcript_full.jsonl.
type Watcher struct {
	transcriptPath string
	fullPath       string
	interval       time.Duration

	offset       int64
	nextRecordID int
	txID         fileID

	fullOffset  int64
	fullID      fileID
	fullNextRec int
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

	var txID fileID
	if info, err := os.Stat(cfg.TranscriptPath); err == nil {
		txID = extractFileID(info)
	}

	return &Watcher{
		transcriptPath: cfg.TranscriptPath,
		fullPath:       fullPath,
		interval:       interval,
		offset:         cfg.InitialOffset,
		nextRecordID:   cfg.InitialNextID,
		txID:           txID,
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
			ev, changed := w.PollOnce()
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
	now := time.Now()
	ev := UpdateEvent{At: now}

	info, err := os.Stat(w.transcriptPath)
	if err != nil {
		ev.Err = fmt.Errorf("stat transcript: %w", err)
		return ev, true
	}

	curID := extractFileID(info)
	replaced := w.txID.valid && curID.valid && (curID.dev != w.txID.dev || curID.ino != w.txID.ino)
	truncated := info.Size() < w.offset

	if replaced || truncated {
		summary, rerr := transcript.ParseFile(w.transcriptPath)
		if rerr != nil {
			ev.Err = fmt.Errorf("reload after reset: %w", rerr)
			return ev, true
		}
		w.offset = summary.ParsedBytes
		w.nextRecordID = summary.TotalSteps
		w.txID = curID
		w.fullOffset = 0
		w.fullID = fileID{}
		w.fullNextRec = 0

		deltas, _ := w.pollFullTranscript()
		ev.Reset = true
		ev.ResetSummary = summary
		ev.FullReset = true
		ev.FullDeltas = deltas
		ev.HasFullUpdate = len(deltas) > 0
		return ev, true
	}

	if !w.txID.valid {
		w.txID = curID
	}

	if info.Size() > w.offset {
		appended, rerr := w.readAppendedLines()
		if rerr != nil {
			ev.Err = rerr
			return ev, true
		}
		if len(appended) > 0 {
			ev.Appended = appended
		}
	}

	if deltas, fullReset := w.pollFullTranscript(); len(deltas) > 0 || fullReset {
		ev.FullReset = fullReset
		ev.FullDeltas = deltas
		ev.HasFullUpdate = true
	}

	if len(ev.Appended) == 0 && !ev.HasFullUpdate {
		return UpdateEvent{}, false
	}
	return ev, true
}

func (w *Watcher) readAppendedLines() ([]transcript.StepMetadata, error) {
	f, err := os.Open(w.transcriptPath)
	if err != nil {
		return nil, fmt.Errorf("open transcript: %w", err)
	}
	defer f.Close()

	if _, err := f.Seek(w.offset, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek transcript to %d: %w", w.offset, err)
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var appended []transcript.StepMetadata
	curOffset := w.offset

	for {
		line, err := reader.ReadBytes('\n')
		hasNewline := len(line) > 0 && line[len(line)-1] == '\n'
		if !hasNewline {
			// Incomplete trailing record: do not advance w.offset so it will
			// be re-read once the remainder is flushed.
			break
		}

		lineLen := int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			meta, perr := transcript.ParseLine(trimmed, curOffset, lineLen, w.nextRecordID)
			if perr != nil {
				return appended, fmt.Errorf("parse appended line at offset %d: %w", curOffset, perr)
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

func (w *Watcher) pollFullTranscript() (deltas []FullSpanDelta, fullReset bool) {
	if w.fullPath == "" {
		if fp, ok := transcript.ResolveCompanionFullPath(w.transcriptPath); ok {
			w.fullPath = fp
		} else {
			return nil, false
		}
	}

	info, err := os.Stat(w.fullPath)
	if err != nil || info.IsDir() {
		return nil, false
	}

	curID := extractFileID(info)
	replaced := w.fullID.valid && curID.valid && (curID.dev != w.fullID.dev || curID.ino != w.fullID.ino)
	truncated := info.Size() < w.fullOffset

	if replaced || truncated {
		w.fullOffset = 0
		w.fullNextRec = 0
		fullReset = true
	}
	w.fullID = curID

	if info.Size() <= w.fullOffset {
		return nil, fullReset
	}

	f, err := os.Open(w.fullPath)
	if err != nil {
		return nil, fullReset
	}
	defer f.Close()

	if _, err := f.Seek(w.fullOffset, io.SeekStart); err != nil {
		return nil, fullReset
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	curOffset := w.fullOffset

	for {
		line, rerr := reader.ReadBytes('\n')
		hasNewline := len(line) > 0 && line[len(line)-1] == '\n'
		if !hasNewline {
			break
		}
		lineLen := int64(len(line))
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var header struct {
				StepIndex int `json:"step_index"`
			}
			if json.Unmarshal(trimmed, &header) == nil {
				deltas = append(deltas, FullSpanDelta{
					RecordID:  w.fullNextRec,
					StepIndex: header.StepIndex,
					Span: transcript.ByteSpan{
						Offset: curOffset,
						Length: lineLen,
					},
				})
				w.fullNextRec++
			}
		}
		curOffset += lineLen
		w.fullOffset = curOffset

		if rerr != nil {
			break
		}
	}

	return deltas, fullReset
}

func extractFileID(info os.FileInfo) fileID {
	if info == nil {
		return fileID{}
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return fileID{
			dev:   uint64(st.Dev),
			ino:   uint64(st.Ino),
			valid: true,
		}
	}
	return fileID{}
}
