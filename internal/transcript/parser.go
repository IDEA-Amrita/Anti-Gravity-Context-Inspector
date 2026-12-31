package transcript

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// rawStep is the minimal JSON projection decoded during streaming.
// Using json.RawMessage for tool_calls avoids allocating deep nested maps
// unless we only need tool names and byte size.
type rawStep struct {
	StepIndex       int             `json:"step_index"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	Model           string          `json:"model"`
	ExitCode        *int            `json:"exit_code"`
	InputTokens     int             `json:"input_tokens"`
	CacheReadTokens int             `json:"cache_read_tokens"`
	OutputTokens    int             `json:"output_tokens"`
	Content         string          `json:"content"`
	Thinking        string          `json:"thinking"`
	ToolCalls       json.RawMessage `json:"tool_calls"`
	TruncatedFields []string        `json:"truncated_fields"`
}

// EstimateTokens approximates token count from character/byte length using the
// standard ~4 bytes-per-token heuristic when exact model counts are absent.
func EstimateTokens(byteLen int) int {
	if byteLen <= 0 {
		return 0
	}
	return (byteLen + 3) / 4
}

// ParseFile streams a JSONL transcript in read-only mode, returning lightweight
// StepMetadata entries with exact byte offsets for lazy payload loading.
func ParseFile(path string) (*SessionSummary, error) {
	return ParseFileContext(context.Background(), path, Limits{})
}
func ParseFileContext(ctx context.Context, path string, limits Limits) (*SessionSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l := limits.defaults()
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open transcript %q: %w", path, err)
	}
	defer f.Close()

	summary := &SessionSummary{
		FilePath:         path,
		AccountingMode:   AccountingEstimatedPayload,
		TokensByCategory: make(map[Category]int),
	}
	info, e := f.Stat()
	if e != nil {
		return nil, e
	}
	summary.snapshot = newSnapshot(info)
	summary.snapshot.limits = l
	if !info.Mode().IsRegular() {
		return nil, ErrCompactSnapshotChanged
	}

	reader := bufio.NewReaderSize(io.LimitReader(f, info.Size()), 64*1024)
	var retained int64
	var offset int64
	seenIndices := make(map[int]bool)
	prevStepIndex := -1

	for {
		line, err := ReadFrame(ctx, reader, l.CompactBytes)
		hasNewline := len(line) > 0 && line[len(line)-1] == '\n'
		if len(line) > 0 {
			lineLen := int64(len(line))
			trimmed := TrimJSONSpace(line)
			if len(trimmed) > 0 {
				meta, parseErr := parseContext(ctx, trimmed, offset, lineLen, l.Depth)
				if parseErr != nil {
					// If we hit EOF without a trailing newline, treat it as an
					// incomplete trailing record from an active session rather than
					// failing the entire read.
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					if err == io.EOF && !hasNewline {
						summary.Warnings = append(summary.Warnings,
							fmt.Sprintf("skipped incomplete trailing record at offset %d (%d bytes)", offset, lineLen))
						break
					}
					return nil, fmt.Errorf("parse line at offset %d: %w", offset, parseErr)
				}

				if len(summary.Warnings) < l.Diagnostics {
					if seenIndices[meta.StepIndex] {
						summary.Warnings = append(summary.Warnings,
							fmt.Sprintf("duplicate step_index %d at offset %d", meta.StepIndex, offset))
					} else if prevStepIndex >= 0 && meta.StepIndex < prevStepIndex {
						summary.Warnings = append(summary.Warnings,
							fmt.Sprintf("non-monotonic step_index %d after %d at offset %d", meta.StepIndex, prevStepIndex, offset))
					}
				}
				seenIndices[meta.StepIndex] = true
				prevStepIndex = meta.StepIndex

				retained += rowCost(meta)
				if summary.TotalSteps >= l.Records || retained > l.MetadataBytes {
					return nil, ErrCompactRecordLimit
				}
				// Estimate capacity only after a sample of complete rows. A short
				// first line cannot force a maximum-size allocation. Keep the ordinary
				// per-record checks and append path when subsequent row sizes differ.
				if summary.TotalSteps == 256 && offset > 0 {
					guess := min(info.Size()/max(1, offset/256)+1, int64(l.Records), l.MetadataBytes/288, 50000)
					if guess > int64(cap(summary.Steps)) {
						rows := make([]StepMetadata, len(summary.Steps), guess)
						copy(rows, summary.Steps)
						summary.Steps = rows
						summary.snapshot.seals = slices.Grow(summary.snapshot.seals, int(guess)-len(rows))
					}
				}
				meta.owner = summary.snapshot
				meta.digest = sha256.Sum256(line)
				meta.RecordID = summary.TotalSteps
				summary.snapshot.seals = append(summary.snapshot.seals, seal(meta))
				summary.Steps = append(summary.Steps, meta)
				summary.TotalSteps++
				if meta.InputTokens > 0 || meta.CacheReadTokens > 0 {
					summary.LatestObservedInput = meta.InputTokens
					summary.LatestObservedCacheRead = meta.CacheReadTokens
					summary.LatestObservedContextSize = meta.InputTokens + meta.CacheReadTokens
				}
				summary.TotalObservedOutputTokens += meta.OutputTokens
				summary.TotalEstimated += meta.EstimatedTokens
				summary.TokensByCategory[meta.Category] += meta.EstimatedTokens
				if len(meta.TruncatedFields) > 0 {
					summary.TruncatedStepCount++
				}
			}
			offset += lineLen
			summary.ParsedBytes = offset
		}

		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("read transcript %q: %w", path, err)
		}
	}

	if summary.TruncatedStepCount > 0 {
		summary.Warnings = append(summary.Warnings,
			fmt.Sprintf("%d step(s) contain truncated fields; bytes/4 estimate undercounts full payload", summary.TruncatedStepCount))
	}

	if len(summary.Warnings) > l.Diagnostics {
		summary.Warnings = summary.Warnings[:l.Diagnostics]
	}
	fd, fe := f.Stat()
	current, pe := os.Stat(path)
	if fe != nil || pe != nil || !os.SameFile(info, fd) || !os.SameFile(info, current) || fd.Size() < info.Size() || current.Size() < info.Size() || current.Size() == info.Size() && !sameVersion(info, current) {
		return nil, errors.Join(ErrCompactSnapshotChanged, fe, pe)
	}
	return summary, ctx.Err()
}

// ParseLine parses a single trimmed JSONL record at [offset, offset+rawLen)
// and assigns recordID. Used by both ParseFile and incremental watchers.
func ParseLine(trimmed []byte, offset, rawLen int64, recordID int) (StepMetadata, error) {
	meta, err := parseLine(trimmed, offset, rawLen)
	if err != nil {
		return StepMetadata{}, err
	}
	meta.RecordID = recordID
	return meta, nil
}

func parseLine(trimmed []byte, offset, rawLen int64) (StepMetadata, error) {
	return parseContext(context.Background(), trimmed, offset, rawLen, maxJSONNestingDepth)
}
func parseContext(ctx context.Context, trimmed []byte, offset, rawLen int64, depth int) (StepMetadata, error) {
	if _, err := validateDepth(ctx, trimmed, depth); err != nil {
		return StepMetadata{}, err
	}
	var raw rawStep
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return StepMetadata{}, err
	}

	var toolNames []string
	if len(raw.ToolCalls) > 0 && string(raw.ToolCalls) != "null" {
		var calls []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw.ToolCalls, &calls); err == nil {
			for _, c := range calls {
				if c.Name != "" {
					toolNames = append(toolNames, c.Name)
				}
			}
		}
	}

	category := classifyStep(raw, len(toolNames) > 0)
	estTokens := EstimateTokens(len(raw.Content) + len(raw.Thinking) + len(raw.ToolCalls))
	if estTokens == 0 && raw.OutputTokens > 0 {
		estTokens = raw.OutputTokens
	}

	return StepMetadata{
		StepIndex:       raw.StepIndex,
		Source:          raw.Source,
		Type:            raw.Type,
		Status:          raw.Status,
		CreatedAt:       raw.CreatedAt,
		Model:           raw.Model,
		ExitCode:        raw.ExitCode,
		InputTokens:     raw.InputTokens,
		CacheReadTokens: raw.CacheReadTokens,
		OutputTokens:    raw.OutputTokens,
		EstimatedTokens: estTokens,
		Category:        category,
		ToolNames:       toolNames,
		TruncatedFields: raw.TruncatedFields,
		Span: ByteSpan{
			Offset: offset,
			Length: rawLen,
		},
	}, nil
}

// EstimateRecoveredStep returns an estimate only when the matching full
// record contains all the fields that were truncated in the compact log.
func EstimateRecoveredStep(compact StepMetadata, payload []byte) (int, bool) {
	if len(compact.TruncatedFields) == 0 {
		return 0, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return 0, false
	}
	var stepIndex *int
	if err := json.Unmarshal(fields["step_index"], &stepIndex); err != nil || stepIndex == nil || *stepIndex != compact.StepIndex {
		return 0, false
	}
	for _, name := range compact.TruncatedFields {
		value, ok := fields[name]
		if !ok || bytes.Equal(value, []byte("null")) {
			return 0, false
		}
	}
	full, err := parseLine(payload, 0, int64(len(payload)))
	if err != nil || len(full.TruncatedFields) != 0 || (compact.Type != "" && full.Type != compact.Type) {
		return 0, false
	}
	return full.EstimatedTokens, true
}

func classifyStep(raw rawStep, hasToolCalls bool) Category {
	switch raw.Type {
	case "USER_INPUT":
		return CategoryUserInput
	case "GENERIC":
		return CategoryToolResult
	case "PLANNER_RESPONSE":
		if hasToolCalls {
			return CategoryToolCall
		}
		if raw.Thinking != "" && raw.Content == "" {
			return CategoryThinking
		}
		return CategoryResponse
	default:
		return CategoryOther
	}
}

// LoadRawPayload lazily reads the exact raw JSON record at span from path
// without loading the rest of the file into memory.
func LoadRawPayload(path string, span ByteSpan) ([]byte, error) {
	if span.Offset < 0 || span.Length <= 0 {
		return nil, fmt.Errorf("invalid byte span [%d:+%d]", span.Offset, span.Length)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %q: %w", path, err)
	}
	if span.Offset >= info.Size() || span.Length > info.Size()-span.Offset {
		return nil, fmt.Errorf("byte span [%d:+%d] out of bounds for %q (size %d)", span.Offset, span.Length, path, info.Size())
	}

	buf := make([]byte, span.Length)
	n, err := f.ReadAt(buf, span.Offset)
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read span [%d:+%d] from %q: %w", span.Offset, span.Length, path, err)
	}
	if int64(n) < span.Length {
		return nil, fmt.Errorf("short read [%d:+%d] from %q: got %d bytes", span.Offset, span.Length, path, n)
	}
	return bytes.TrimSpace(buf[:n]), nil
}

// BuildStepSpanIndex scans a companion transcript_full.jsonl file and returns
// a map from step_index to ByteSpan for lazy untruncated payload lookup.
func BuildStepSpanIndex(fullPath string) (map[int]ByteSpan, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("open full transcript %q: %w", fullPath, err)
	}
	defer f.Close()

	index := make(map[int]ByteSpan)
	reader := bufio.NewReaderSize(f, 64*1024)
	var offset int64

	for {
		line, err := ReadFrame(context.Background(), reader, 4<<20)
		if len(line) > 0 {
			lineLen := int64(len(line))
			trimmed := TrimJSONSpace(line)
			if len(trimmed) > 0 {
				ordinal, jsonErr := HeaderStep(context.Background(), trimmed)
				if jsonErr != nil {
					if err == io.EOF && line[len(line)-1] != '\n' {
						break
					}
					return nil, fmt.Errorf("index line at offset %d: %w", offset, jsonErr)
				}
				index[ordinal] = ByteSpan{
					Offset: offset,
					Length: lineLen,
				}
			}
			offset += lineLen
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("read full transcript %q: %w", fullPath, err)
		}
	}

	return index, nil
}

// BuildFullIndex scans transcript_full.jsonl and records both step_index
// (preserving duplicates) and 0-based RecordID byte spans.
func BuildFullIndex(fullPath string) (*FullIndex, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("open full transcript %q: %w", fullPath, err)
	}
	defer f.Close()

	idx := &FullIndex{
		ByStep:     make(map[int][]ByteSpan),
		ByRecordID: make(map[int]ByteSpan),
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	var offset int64
	recordID := 0

	for {
		line, err := ReadFrame(context.Background(), reader, 4<<20)
		if len(line) > 0 {
			lineLen := int64(len(line))
			trimmed := TrimJSONSpace(line)
			if len(trimmed) > 0 {
				ordinal, jsonErr := HeaderStep(context.Background(), trimmed)
				if jsonErr != nil {
					if err == io.EOF && line[len(line)-1] != '\n' {
						break
					}
					return nil, fmt.Errorf("index line at offset %d: %w", offset, jsonErr)
				}
				span := ByteSpan{Offset: offset, Length: lineLen}
				idx.ByStep[ordinal] = append(idx.ByStep[ordinal], span)
				idx.ByRecordID[recordID] = span
				recordID++
			}
			offset += lineLen
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("read full transcript %q: %w", fullPath, err)
		}
	}

	return idx, nil
}

// AddSpan records a live full-log index entry.
func (i *FullIndex) AddSpan(step, record int, span ByteSpan) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.ByStep[step] = append(i.ByStep[step], span)
	i.ByRecordID[record] = span
}

// LoadStepPayloadWithFullIndex resolves a step's payload using FullIndex,
// handling duplicate step_index values by falling back to RecordID order and
// emitting an explicit ambiguity warning.
func LoadStepPayloadWithFullIndex(transcriptPath, fullPath string, hasFull bool, idx *FullIndex, step StepMetadata) (payload []byte, fromFull bool, fallbackReason string, err error) {
	if len(step.TruncatedFields) == 0 {
		raw, rerr := LoadRawPayload(transcriptPath, step.Span)
		return raw, filepath.Base(transcriptPath) == "transcript_full.jsonl", "", rerr
	}
	if !hasFull {
		raw, rerr := LoadRawPayload(transcriptPath, step.Span)
		return raw, false, "transcript_full.jsonl unavailable; showing compact record", rerr
	}
	if idx == nil {
		raw, rerr := LoadRawPayload(transcriptPath, step.Span)
		return raw, false, "full transcript index unavailable; showing compact record", rerr
	}

	idx.mu.RLock()
	spans := idx.ByStep[step.StepIndex]
	count := len(spans)
	var first ByteSpan
	if count == 1 {
		first = spans[0]
	}
	recSpan, hasRecord := idx.ByRecordID[step.RecordID]
	idx.mu.RUnlock()
	if count == 1 {
		raw, rerr := LoadRawPayload(fullPath, first)
		if rerr != nil {
			rawCompact, cerr := LoadRawPayload(transcriptPath, step.Span)
			return rawCompact, false, fmt.Sprintf("failed to load from transcript_full.jsonl (%v); showing compact record", rerr), cerr
		}
		return raw, true, "", nil
	}

	if count > 1 {
		if hasRecord {
			raw, rerr := LoadRawPayload(fullPath, recSpan)
			if rerr == nil {
				var check struct {
					StepIndex int `json:"step_index"`
				}
				if json.Unmarshal(raw, &check) == nil && check.StepIndex == step.StepIndex {
					return raw, true, fmt.Sprintf("uncertain match: duplicate step_index %d (%d matches in full transcript); matched by record order", step.StepIndex, count), nil
				}
			}
		}
		rawCompact, cerr := LoadRawPayload(transcriptPath, step.Span)
		return rawCompact, false, fmt.Sprintf("ambiguous duplicate step_index %d (%d matches in full transcript); showing compact record", step.StepIndex, count), cerr
	}

	raw, rerr := LoadRawPayload(transcriptPath, step.Span)
	return raw, false, fmt.Sprintf("step_index %d not found in transcript_full.jsonl; showing compact record", step.StepIndex), rerr
}

// ResolveCompanionFullPath checks whether a sibling transcript_full.jsonl
// exists next to transcriptPath.
func ResolveCompanionFullPath(transcriptPath string) (string, bool) {
	if filepath.Base(transcriptPath) == "transcript_full.jsonl" {
		return transcriptPath, true
	}
	candidate := filepath.Join(filepath.Dir(transcriptPath), "transcript_full.jsonl")
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() {
		return "", false
	}
	return candidate, true
}

// LoadStepPayload lazily loads the raw JSON payload for step. When the step
// has truncated_fields and a sibling transcript_full.jsonl exists, it resolves
// the untruncated record by step_index, falling back to transcriptPath if the
// full transcript is missing or does not contain step_index.
func LoadStepPayload(transcriptPath string, step StepMetadata) (payload []byte, fromFull bool, fallbackReason string, err error) {
	fullPath, hasFull := ResolveCompanionFullPath(transcriptPath)
	var index map[int]ByteSpan
	if len(step.TruncatedFields) > 0 && hasFull {
		var ierr error
		index, ierr = BuildStepSpanIndex(fullPath)
		if ierr != nil {
			raw, rerr := LoadRawPayload(transcriptPath, step.Span)
			return raw, false, fmt.Sprintf("failed to index transcript_full.jsonl (%v); showing compact record", ierr), rerr
		}
	}
	return LoadStepPayloadWithIndex(transcriptPath, fullPath, hasFull, index, step)
}

// LoadStepPayloadWithIndex lazily loads the raw JSON payload for step using a
// pre-built fullIndex so repeated TUI navigation does not re-scan transcript_full.jsonl.
func LoadStepPayloadWithIndex(transcriptPath, fullPath string, hasFull bool, fullIndex map[int]ByteSpan, step StepMetadata) (payload []byte, fromFull bool, fallbackReason string, err error) {
	if len(step.TruncatedFields) > 0 {
		if !hasFull {
			raw, rerr := LoadRawPayload(transcriptPath, step.Span)
			return raw, false, "transcript_full.jsonl unavailable; showing compact record", rerr
		}
		if fullIndex == nil {
			raw, rerr := LoadRawPayload(transcriptPath, step.Span)
			return raw, false, "full transcript index unavailable; showing compact record", rerr
		}
		fullSpan, exists := fullIndex[step.StepIndex]
		if !exists {
			raw, rerr := LoadRawPayload(transcriptPath, step.Span)
			return raw, false, fmt.Sprintf("step_index %d not found in transcript_full.jsonl; showing compact record", step.StepIndex), rerr
		}
		raw, rerr := LoadRawPayload(fullPath, fullSpan)
		if rerr != nil {
			rawCompact, cerr := LoadRawPayload(transcriptPath, step.Span)
			return rawCompact, false, fmt.Sprintf("failed to load from transcript_full.jsonl (%v); showing compact record", rerr), cerr
		}
		return raw, true, "", nil
	}

	raw, rerr := LoadRawPayload(transcriptPath, step.Span)
	return raw, filepath.Base(transcriptPath) == "transcript_full.jsonl", "", rerr
}
