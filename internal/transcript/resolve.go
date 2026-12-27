package transcript

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
)

func truncations(data []byte, obj recordObject) ([]string, error) {
	raw, ok := rawField(data, obj, "truncated_fields")
	if !ok {
		return nil, nil
	}
	var names []string
	if json.Unmarshal(raw, &names) != nil || names == nil {
		return nil, ErrUnsupportedFieldType
	}
	for _, name := range names {
		if name == "" {
			return nil, ErrUnsupportedFieldType
		}
	}
	return names, nil
}

func validateFullFields(data []byte, obj recordObject) error {
	if _, err := truncations(data, obj); err != nil {
		return err
	}
	for _, field := range inspectableFields {
		raw, ok := rawField(data, obj, field.name)
		if !ok {
			continue
		}
		if field.bit == fieldToolCalls {
			if raw[0] != '[' && raw[0] != '{' && string(raw) != "null" {
				return ErrUnsupportedFieldType
			}
		} else if raw[0] != '"' && string(raw) != "null" {
			return ErrUnsupportedFieldType
		}
	}
	return nil
}

func sameSnapshot(want, got os.FileInfo) bool {
	return os.SameFile(want, got) && want.Size() == got.Size() && want.ModTime().Equal(got.ModTime())
}

func (r *FileReader) checkCompact(ctx context.Context, c compactRecord) error {
	select {
	case r.previewGate <- struct{}{}:
		defer func() { <-r.previewGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	_, err := r.readCompact(ctx, c)
	return err
}

// Only growth beyond the captured range is allowed. An unterminated
// selected record must retain its original end or gain a line delimiter.
func (r *FileReader) readCompact(ctx context.Context, c compactRecord) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(r.compactPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(r.compactInfo, info) || info.Size() < r.compactInfo.Size() || c.offset < 0 || c.length <= 0 || c.offset > r.compactInfo.Size()-c.length {
		return nil, ErrStaleBlockKey
	}
	data := make([]byte, c.length)
	if _, err = f.ReadAt(data, c.offset); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrStaleBlockKey
		}
		return nil, err
	}
	if sha256.Sum256(data) != c.fingerprint {
		return nil, ErrStaleBlockKey
	}
	path, err := os.Stat(r.compactPath)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, path) || path.Size() < info.Size() || (path.Size() == info.Size() && !path.ModTime().Equal(info.ModTime())) {
		return nil, ErrStaleBlockKey
	}
	if c.provisional && path.Size() > r.compactInfo.Size() {
		var suffix [2]byte
		n, err := f.ReadAt(suffix[:], c.offset+c.length)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if n == 0 || suffix[0] != '\n' && (n != 2 || suffix != [2]byte{'\r', '\n'}) {
			return nil, ErrStaleBlockKey
		}
	}
	return data, ctx.Err()
}

func openRegularFull(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrFullLogUnavailable
	}
	return os.Open(path)
}

func (r *FileReader) checkFull(f *os.File, state *fullIndexState) error {
	return r.validateCapture(f, state.info, state)
}

// A stale generation stays unusable for this reader, even if the path reverts.
func (r *FileReader) staleFull() error {
	r.fullMu.Lock()
	r.refresh.baseline = nil
	r.refresh.observed = nil
	r.fullIndex = &fullIndexState{status: fullIndexInvalid, err: ErrFullSnapshotStale}
	r.fullMu.Unlock()
	return ErrFullSnapshotStale
}

func (r *FileReader) resolveFull(ctx context.Context, c compactRecord, key BlockKey) (Payload, error) {
	select {
	case r.fullScanGate <- struct{}{}:
		defer func() { <-r.fullScanGate }()
	case <-ctx.Done():
		return Payload{}, ctx.Err()
	}
	if err := r.checkCompact(ctx, c); err != nil {
		return Payload{}, err
	}
	state, err := r.ensureFullIndex(ctx)
	if err != nil {
		return Payload{}, err
	}
	if state.status != fullIndexComplete {
		return Payload{}, ErrFullIndexIncomplete
	}
	f, err := openRegularFull(r.fullPath)
	if err != nil {
		return Payload{}, errors.Join(r.staleFull(), err)
	}
	defer f.Close()
	if err := r.checkFull(f, state); err != nil {
		return Payload{}, errors.Join(err, ctx.Err())
	}
	target := recordIdentity{step: c.step, source: c.source, typeName: c.typeName}
	match, err := state.unique(ctx, target)
	if err != nil {
		if checkErr := r.checkFull(f, state); checkErr != nil {
			return Payload{}, errors.Join(checkErr, err, ctx.Err())
		}
		return Payload{}, err
	}
	select {
	case r.previewGate <- struct{}{}:
		defer func() { <-r.previewGate }()
	case <-ctx.Done():
		return Payload{}, errors.Join(ctx.Err(), r.checkFull(f, state))
	}
	payload, err := r.retrieve(ctx, f, match, key, target)
	if err == nil {
		if r.beforeFullReturn != nil {
			r.beforeFullReturn()
		}
		_, err = r.readCompact(ctx, c)
	}
	// Even a field error depends on the generation's uniqueness proof.
	if checkErr := r.checkFull(f, state); checkErr != nil {
		return Payload{}, errors.Join(checkErr, err, ctx.Err())
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Payload{}, ctxErr
	}
	if err != nil {
		return Payload{}, err
	}
	return payload, nil
}

func (state *fullIndexState) unique(ctx context.Context, target recordIdentity) (*fullRecordMeta, error) {
	if state.status != fullIndexComplete || state.generation == 0 {
		return nil, ErrFullIndexIncomplete
	}
	var match *fullRecordMeta
	for i := range state.records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if state.records[i].identity == target {
			if match != nil {
				return nil, ErrFullMatchAmbiguous
			}
			match = &state.records[i]
		}
	}
	if match == nil {
		return nil, ErrFullMatchMissing
	}
	return match, nil
}

func (r *FileReader) retrieve(ctx context.Context, f *os.File, match *fullRecordMeta, key BlockKey, target recordIdentity) (Payload, error) {
	if r.beforeFullRead != nil {
		r.beforeFullRead()
	}
	if err := ctx.Err(); err != nil {
		return Payload{}, err
	}
	data := make([]byte, match.length)
	if _, err := f.ReadAt(data, match.offset); err != nil {
		return Payload{}, errors.Join(r.staleFull(), err)
	}
	if sha256.Sum256(data) != match.fingerprint {
		return Payload{}, r.staleFull()
	}
	obj, err := parseRecordObjectContext(ctx, data)
	if err != nil {
		return Payload{}, err
	}
	id, err := r.profile.fullIdentity(data, obj)
	if err != nil || id != target {
		return Payload{}, r.staleFull()
	}
	raw, ok := rawField(data, obj, key.Field)
	if !ok {
		return Payload{}, ErrFullFieldMissing
	}
	names, err := truncations(data, obj)
	if err != nil {
		return Payload{}, err
	}
	for _, name := range names {
		if name == key.Field {
			return Payload{}, ErrFullFieldTruncated
		}
	}
	return decodePayload(key.Field, raw)
}
