package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFullIndexOptionsDefaultsAndValidation(t *testing.T) {
	opts, err := (Options{}).withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if opts.MaxFullRecordBytes != 4<<20 {
		t.Fatalf("MaxFullRecordBytes = %d, want %d", opts.MaxFullRecordBytes, 4<<20)
	}
	if opts.MaxFullRecords != 50_000 {
		t.Fatalf("MaxFullRecords = %d, want 50000", opts.MaxFullRecords)
	}
	if opts.MaxFullIndexBytes != 8<<20 {
		t.Fatalf("MaxFullIndexBytes = %d, want %d", opts.MaxFullIndexBytes, 8<<20)
	}
	if opts.MaxFullSnapshotBytes != 512<<20 {
		t.Fatalf("MaxFullSnapshotBytes = %d, want %d", opts.MaxFullSnapshotBytes, 512<<20)
	}
	if opts.MaxIndexBytes != defaultMaxIndexBytes {
		t.Fatalf("compact MaxIndexBytes changed meaning: got %d want %d", opts.MaxIndexBytes, defaultMaxIndexBytes)
	}

	for _, tt := range []struct {
		name string
		opts Options
	}{
		{name: "record bytes", opts: Options{MaxFullRecordBytes: -1}},
		{name: "records", opts: Options{MaxFullRecords: -1}},
		{name: "index bytes", opts: Options{MaxFullIndexBytes: -1}},
		{name: "snapshot bytes", opts: Options{MaxFullSnapshotBytes: -1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.opts.withDefaults(); err == nil {
				t.Fatal("negative full-index option unexpectedly succeeded")
			}
		})
	}
}

func TestProductionMatchingFailsClosedWithoutFullLogAccess(t *testing.T) {
	record := `{"step_index":1,"source":"MODEL","type":"A","tool_calls":[],"truncated_fields":["tool_calls"]}` + "\n"
	r, err := NewFileReader(context.Background(), writeSyntheticCompact(t, record), string([]byte{'i', 'n', 'v', 'a', 'l', 'i', 'd', 0, 'p', 'a', 't', 'h'}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Resolve(context.Background(), r.Blocks()[0].Key)
	if !errors.Is(err, ErrResolutionUnsupported) || !errors.Is(err, ErrMatchingUnsupported) {
		t.Fatalf("Resolve error = %v, want resolution and production-matching unsupported", err)
	}
}

func TestStreamJSONLRangePreservesAbsoluteOffsets(t *testing.T) {
	data := []byte("one\r\ntwo\nthree")
	var got []framedRecord
	err := streamJSONLRange(context.Background(), bytes.NewReader(data), 100, 32, ErrFullRecordTooLarge, "full transcript", func(frame framedRecord) error {
		frame.data = append([]byte(nil), frame.data...)
		got = append(got, frame)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []framedRecord{
		{offset: 100, data: []byte("one"), terminated: true},
		{offset: 105, data: []byte("two"), terminated: true},
		{offset: 109, data: []byte("three"), terminated: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("frames = %#v, want %#v", got, want)
	}
}

func TestStreamJSONLRangeUsesFullRecordLimitError(t *testing.T) {
	err := streamJSONLRange(context.Background(), bytes.NewReader([]byte("12345\n")), 700, 4, ErrFullRecordTooLarge, "full transcript", func(framedRecord) error {
		t.Fatal("oversized record was visited")
		return nil
	})
	if !errors.Is(err, ErrFullRecordTooLarge) {
		t.Fatalf("stream error = %v, want %v", err, ErrFullRecordTooLarge)
	}
}

func TestSyntheticCompositeBuildsInitialFullIndexLazily(t *testing.T) {
	compact := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[],"truncated_fields":["tool_calls"]}` + "\n"
	fullRecord1 := `{"step_index":1,"source":"USER","type":"USER_INPUT","content":"hello"}`
	fullRecord2 := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[{"name":"write_file","args":{"Content":"FULL_ONLY"}}]}`
	fullPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	if err := os.WriteFile(fullPath, []byte(fullRecord1+"\n"+fullRecord2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	r, err := newSyntheticCompositeFileReader(context.Background(), writeSyntheticCompact(t, compact), fullPath, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if state := r.fullIndexSnapshot(); state != nil {
		t.Fatalf("full index built during construction: %#v", state)
	}

	_, err = r.Resolve(context.Background(), r.Blocks()[0].Key)
	if err != nil {
		t.Fatalf("Resolve error = %v", err)
	}
	state := r.fullIndexSnapshot()
	if state == nil || state.status != fullIndexComplete {
		t.Fatalf("published state = %#v, want complete", state)
	}
	if state.snapshotSize != int64(len(fullRecord1)+len(fullRecord2)+2) {
		t.Fatalf("snapshot size = %d", state.snapshotSize)
	}
	if len(state.records) != 2 {
		t.Fatalf("full records = %#v, want 2", state.records)
	}
	want := []fullRecordMeta{
		{offset: 0, length: int64(len(fullRecord1)), identity: recordIdentity{step: 1, source: "USER", typeName: "USER_INPUT"}, present: fieldContent},
		{offset: int64(len(fullRecord1) + 1), length: int64(len(fullRecord2)), identity: recordIdentity{step: 7, source: "MODEL", typeName: "TOOL_INVOCATION"}, present: fieldToolCalls},
	}
	for i := range want {
		if state.records[i].offset != want[i].offset || state.records[i].length != want[i].length ||
			state.records[i].identity != want[i].identity || state.records[i].present != want[i].present {
			t.Fatalf("record[%d] = %#v, want metadata %#v", i, state.records[i], want[i])
		}
	}
	if state.logicalBytes <= 0 || state.logicalBytes > r.opts.MaxFullIndexBytes {
		t.Fatalf("logical full index bytes = %d, limit %d", state.logicalBytes, r.opts.MaxFullIndexBytes)
	}
}

func TestSyntheticCompositeIdentityContract(t *testing.T) {
	profile := syntheticCompositeProfile{}
	tests := []struct {
		name   string
		record string
		want   recordIdentity
		valid  bool
	}{
		{name: "exact tuple with zero step", record: `{"step_index":0,"source":"MODEL","type":"A"}`, want: recordIdentity{step: 0, source: "MODEL", typeName: "A"}, valid: true},
		{name: "missing step", record: `{"source":"MODEL","type":"A"}`},
		{name: "null step", record: `{"step_index":null,"source":"MODEL","type":"A"}`},
		{name: "wrong step type", record: `{"step_index":"0","source":"MODEL","type":"A"}`},
		{name: "missing source", record: `{"step_index":0,"type":"A"}`},
		{name: "null source", record: `{"step_index":0,"source":null,"type":"A"}`},
		{name: "wrong source type", record: `{"step_index":0,"source":[],"type":"A"}`},
		{name: "missing type", record: `{"step_index":0,"source":"MODEL"}`},
		{name: "null type", record: `{"step_index":0,"source":"MODEL","type":null}`},
		{name: "wrong type type", record: `{"step_index":0,"source":"MODEL","type":{}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := []byte(tt.record)
			obj, err := parseRecordObject(data)
			if err != nil {
				t.Fatal(err)
			}
			got, err := profile.fullIdentity(data, obj)
			if tt.valid {
				if err != nil || got != tt.want {
					t.Fatalf("identity=%+v error=%v, want %+v", got, err, tt.want)
				}
				return
			}
			if !errors.Is(err, ErrUnsupportedFieldType) {
				t.Fatalf("identity=%+v error=%v, want unsupported field type", got, err)
			}
		})
	}
}

func TestSyntheticCompositeFullIndexMatchCardinality(t *testing.T) {
	target := recordIdentity{step: 7, source: "MODEL", typeName: "TOOL_INVOCATION"}
	partialCollisions := strings.Join([]string{
		`{"step_index":8,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[]}`,
		`{"step_index":7,"source":"MODEL","type":"OTHER","tool_calls":[]}`,
		`{"step_index":7,"source":"OTHER","type":"TOOL_INVOCATION","tool_calls":[]}`,
	}, "\n") + "\n"
	exact := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[]}` + "\n"

	for _, tt := range []struct {
		name        string
		full        string
		wantMatches int
	}{
		{name: "missing despite partial tuple collisions", full: partialCollisions, wantMatches: 0},
		{name: "unique exact tuple", full: partialCollisions + exact, wantMatches: 1},
		{name: "ambiguous duplicate exact tuple", full: partialCollisions + exact + exact, wantMatches: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, tt.full, Options{})
			wantErr := []error{ErrFullMatchMissing, nil, ErrFullMatchAmbiguous}[tt.wantMatches]
			payload, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
			if !errors.Is(err, wantErr) || (wantErr == nil && payload.Text != "[]") {
				t.Fatalf("Resolve = %q, %v, want error %v", payload.Text, err, wantErr)
			}

			state := r.fullIndexSnapshot()
			if state == nil || state.status != fullIndexComplete {
				t.Fatalf("full index state = %#v, want complete", state)
			}
			matches := 0
			for _, record := range state.records {
				if record.identity == target {
					matches++
				}
			}
			if matches != tt.wantMatches {
				t.Fatalf("exact identity matches = %d, want %d", matches, tt.wantMatches)
			}
		})
	}
}

func TestInitialFullIndexClassifiesIncompleteAndMalformedSnapshots(t *testing.T) {
	valid := `{"step_index":1,"source":"USER","type":"USER_INPUT","content":"ok"}`
	for _, tt := range []struct {
		name        string
		full        string
		wantStatus  fullIndexStatus
		wantError   error
		wantRecords int
	}{
		{name: "incomplete final record", full: valid + "\n" + `{"step_index":2,"source":"MODEL"`, wantStatus: fullIndexPending, wantError: ErrFullIndexIncomplete, wantRecords: 1},
		{name: "valid final record without newline", full: valid, wantStatus: fullIndexPending, wantError: ErrFullIndexIncomplete, wantRecords: 0},
		{name: "malformed terminated interior record", full: valid + "\n" + `{"step_index":2,"source":]}` + "\n" + valid + "\n", wantStatus: fullIndexInvalid, wantError: ErrMalformedRecord, wantRecords: 2},
		{name: "unsupported metadata", full: valid + "\n" + `{"step_index":null,"source":"MODEL","type":"A","content":"bad"}` + "\n", wantStatus: fullIndexInvalid, wantError: ErrUnsupportedFieldType, wantRecords: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, tt.full, Options{})
			_, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
			if !errors.Is(err, ErrFullIndexIncomplete) || !errors.Is(err, tt.wantError) {
				t.Fatalf("Resolve error = %v, want incomplete and %v", err, tt.wantError)
			}
			state := r.fullIndexSnapshot()
			if state == nil || state.status != tt.wantStatus || len(state.records) != tt.wantRecords {
				t.Fatalf("state=%#v, want status=%v records=%d", state, tt.wantStatus, tt.wantRecords)
			}
		})
	}
}

func TestInitialFullIndexResourceFailuresDoNotPublishPartialState(t *testing.T) {
	record := `{"step_index":1,"source":"USER","type":"USER_INPUT","content":"ok"}`
	for _, tt := range []struct {
		name string
		full string
		opts Options
		want error
	}{
		{name: "snapshot bytes", full: record + "\n", opts: Options{MaxFullSnapshotBytes: 1}, want: ErrFullSnapshotLimit},
		{name: "record bytes", full: record + "\n", opts: Options{MaxFullRecordBytes: int64(len(record) - 1)}, want: ErrFullRecordTooLarge},
		{name: "record count", full: record + "\n" + record + "\n", opts: Options{MaxFullRecords: 1}, want: ErrFullRecordLimit},
		{name: "index bytes", full: record + "\n", opts: Options{MaxFullIndexBytes: 1}, want: ErrFullIndexLimit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, tt.full, tt.opts)
			_, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Resolve error = %v, want %v", err, tt.want)
			}
			if state := r.fullIndexSnapshot(); state != nil {
				t.Fatalf("resource failure published partial state: %#v", state)
			}
		})
	}
}

func TestInitialFullIndexCancellationDoesNotPublish(t *testing.T) {
	content := string(bytes.Repeat([]byte("x"), 1<<20))
	full := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","content":"` + content + `"}` + "\n"
	r := newSyntheticReaderForFull(t, full, Options{})
	ctx := newCancelAfterChecksContext(50)
	_, err := r.Resolve(ctx, r.Blocks()[0].Key)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Resolve error = %v checks=%d, want context canceled", err, ctx.checks.Load())
	}
	if state := r.fullIndexSnapshot(); state != nil {
		t.Fatalf("cancellation published state: %#v", state)
	}
}

func TestInitialFullIndexDetectsPathReplacement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("replacing an open file is not portable to Windows")
	}
	full := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[]}` + "\n"
	r := newSyntheticReaderForFull(t, full, Options{})
	setFullSnapshotCapturedTestHook(t, func(path string, _ int64) {
		replacement := filepath.Join(filepath.Dir(path), "replacement.jsonl")
		if err := os.WriteFile(replacement, []byte(full), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
	})
	_, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
	if !errors.Is(err, ErrFullSnapshotStale) {
		t.Fatalf("Resolve error = %v, want %v", err, ErrFullSnapshotStale)
	}
	if state := r.fullIndexSnapshot(); state != nil {
		t.Fatalf("path replacement published state: %#v", state)
	}
}

func TestInitialFullIndexDetectsObservableEqualLengthRewrite(t *testing.T) {
	full := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[]}` + "\n"
	r := newSyntheticReaderForFull(t, full, Options{})
	setFullSnapshotCapturedTestHook(t, func(path string, size int64) {
		rewritten := strings.Replace(full, "MODEL", "OTHER", 1)
		if int64(len(rewritten)) != size {
			t.Fatalf("rewrite size=%d, want %d", len(rewritten), size)
		}
		if err := os.WriteFile(path, []byte(rewritten), 0o600); err != nil {
			t.Fatal(err)
		}
		changed := time.Now().Add(time.Hour)
		if err := os.Chtimes(path, changed, changed); err != nil {
			t.Fatal(err)
		}
	})
	_, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
	if !errors.Is(err, ErrFullSnapshotStale) {
		t.Fatalf("Resolve error = %v, want %v", err, ErrFullSnapshotStale)
	}
	if state := r.fullIndexSnapshot(); state != nil {
		t.Fatalf("observable rewrite published state: %#v", state)
	}
}

func TestSixCategoryFixtureManifestAndVariants(t *testing.T) {
	type expectedBlock struct {
		Offset    int64  `json:"offset"`
		Field     string `json:"field"`
		Category  string `json:"category"`
		Truncated bool   `json:"truncated"`
	}
	type manifest struct {
		Profile string `json:"profile"`
		Happy   struct {
			CompactBytes         int64           `json:"compact_bytes"`
			FullBytes            int64           `json:"full_bytes"`
			CompactRecordOffsets []int64         `json:"compact_record_offsets"`
			CompactRecordLengths []int64         `json:"compact_record_lengths"`
			FullRecordOffsets    []int64         `json:"full_record_offsets"`
			FullRecordLengths    []int64         `json:"full_record_lengths"`
			BlockOrder           []expectedBlock `json:"block_order"`
			FullOnlyMarkers      []string        `json:"full_only_markers"`
			FullPayloads         []struct {
				Field   string
				Raw     string
				Decoded string
			} `json:"full_payloads"`
		} `json:"happy"`
	}

	root := filepath.Join("..", "..", "testdata", "transcript", "six-category")
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var expected manifest
	if err := json.Unmarshal(read("expected.json"), &expected); err != nil {
		t.Fatal(err)
	}
	if expected.Profile != "SyntheticComposite" {
		t.Fatalf("manifest profile = %q", expected.Profile)
	}
	compact, full := read("compact.jsonl"), read("full.jsonl")
	if int64(len(compact)) != expected.Happy.CompactBytes || int64(len(full)) != expected.Happy.FullBytes {
		t.Fatalf("fixture bytes compact=%d full=%d, manifest compact=%d full=%d", len(compact), len(full), expected.Happy.CompactBytes, expected.Happy.FullBytes)
	}
	for _, marker := range expected.Happy.FullOnlyMarkers {
		if bytes.Contains(compact, []byte(marker)) || !bytes.Contains(full, []byte(marker)) {
			t.Fatalf("full-only marker %q has wrong fixture presence", marker)
		}
	}

	r, err := newSyntheticCompositeFileReader(context.Background(), filepath.Join(root, "compact.jsonl"), filepath.Join(root, "full.jsonl"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	blocks := r.Blocks()
	if len(blocks) != len(expected.Happy.BlockOrder) {
		t.Fatalf("blocks=%#v", blocks)
	}
	for i, want := range expected.Happy.BlockOrder {
		if blocks[i].Key.Offset != want.Offset || blocks[i].Key.Field != want.Field || blocks[i].Truncated != want.Truncated {
			t.Fatalf("block[%d]=%#v, want %+v", i, blocks[i], want)
		}
	}
	_, err = r.Resolve(context.Background(), blocks[4].Key)
	if err != nil {
		t.Fatalf("fixture Resolve error = %v", err)
	}
	if len(expected.Happy.FullPayloads) != 2 {
		t.Fatal("expected two full payloads")
	}
	for i, want := range expected.Happy.FullPayloads {
		key := blocks[i+4].Key
		got, err := r.Resolve(context.Background(), key)
		if err != nil || key.Field != want.Field || got.Text != want.Raw+want.Decoded {
			t.Fatalf("fixture %v: %q, %v", key, got.Text, err)
		}
	}
	state := r.fullIndexSnapshot()
	if state == nil || state.status != fullIndexComplete || len(state.records) != len(expected.Happy.FullRecordOffsets) {
		t.Fatalf("happy full state=%#v", state)
	}
	for i := range state.records {
		if state.records[i].offset != expected.Happy.FullRecordOffsets[i] || state.records[i].length != expected.Happy.FullRecordLengths[i] {
			t.Fatalf("full record[%d]=%#v", i, state.records[i])
		}
	}

	for _, prefix := range []string{"compact", "full"} {
		pending := read(prefix + "-pending.jsonl")
		if bytes.HasSuffix(pending, []byte("\n")) {
			t.Fatalf("%s pending fixture unexpectedly has a final LF", prefix)
		}
		completed := read(prefix + "-append-completed.jsonl")
		if !bytes.HasPrefix(completed, pending) {
			t.Fatalf("%s append-completed fixture does not preserve pending prefix", prefix)
		}
	}
	pendingCompactReader, err := NewFileReader(context.Background(), filepath.Join(root, "compact-pending.jsonl"), "unused-full", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !pendingCompactReader.Stats().PendingTail || len(pendingCompactReader.Blocks()) != len(expected.Happy.BlockOrder) {
		t.Fatalf("pending compact stats=%+v blocks=%#v", pendingCompactReader.Stats(), pendingCompactReader.Blocks())
	}
	pendingFull := read("full-pending.jsonl")
	pendingReader := newSyntheticReaderForFull(t, string(pendingFull), Options{})
	if _, err := pendingReader.Resolve(context.Background(), pendingReader.Blocks()[0].Key); !errors.Is(err, ErrFullIndexIncomplete) {
		t.Fatalf("pending fixture error = %v", err)
	}

	identity := recordIdentity{step: 3, source: "MODEL", typeName: "TOOL_INVOCATION"}
	for _, tt := range []struct {
		name      string
		status    fullIndexStatus
		records   int
		matches   int
		wantError error
	}{
		{name: "full-duplicate.jsonl", status: fullIndexComplete, records: 6, matches: 2, wantError: ErrFullMatchAmbiguous},
		{name: "full-missing.jsonl", status: fullIndexComplete, records: 4, matches: 0, wantError: ErrFullMatchMissing},
		{name: "full-reordered.jsonl", status: fullIndexComplete, records: 5, matches: 1},
		{name: "full-malformed.jsonl", status: fullIndexInvalid, records: 5, matches: 1, wantError: ErrFullIndexIncomplete},
	} {
		t.Run(tt.name, func(t *testing.T) {
			variantReader, err := newSyntheticCompositeFileReader(context.Background(), filepath.Join(root, "compact.jsonl"), filepath.Join(root, tt.name), Options{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = variantReader.Resolve(context.Background(), variantReader.Blocks()[4].Key)
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("Resolve error = %v, want %v", err, tt.wantError)
			}
			variant := variantReader.fullIndexSnapshot()
			if variant == nil || variant.status != tt.status || len(variant.records) != tt.records {
				t.Fatalf("variant state=%#v", variant)
			}
			matches := 0
			for _, record := range variant.records {
				if record.identity == identity {
					matches++
				}
			}
			if matches != tt.matches {
				t.Fatalf("matching identities=%d, want %d", matches, tt.matches)
			}
		})
	}
	if strings.Contains(string(compact), "SYNTHETIC_FULL_ONLY") {
		t.Fatal("compact fixture contains a full-only namespace marker")
	}
}

func TestConcurrentSyntheticResolvesPublishOneConsistentInitialIndex(t *testing.T) {
	full := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[]}` + "\n"
	r := newSyntheticReaderForFull(t, full, Options{})

	const callers = 32
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Resolve error = %v", err)
	}
	state := r.fullIndexSnapshot()
	if state == nil || state.status != fullIndexComplete || len(state.records) != 1 {
		t.Fatalf("published state = %#v", state)
	}
}

func TestSyntheticPreviewRemainsCompactOnlyAndResponsiveDuringFullScan(t *testing.T) {
	compact := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","content":"compact preview","tool_calls":[],"truncated_fields":["tool_calls"]}` + "\n"
	compactPath := writeSyntheticCompact(t, compact)

	t.Run("Preview does not access missing full path", func(t *testing.T) {
		r, err := newSyntheticCompositeFileReader(context.Background(), compactPath, filepath.Join(t.TempDir(), "missing-full.jsonl"), Options{})
		if err != nil {
			t.Fatal(err)
		}
		payload, err := r.Preview(context.Background(), r.Blocks()[0].Key)
		if err != nil || payload.Text != "compact preview" {
			t.Fatalf("Preview = %#v, %v", payload, err)
		}
		if r.fullIndexSnapshot() != nil {
			t.Fatal("Preview published a full index")
		}
	})

	t.Run("blocked full scan does not occupy compact gate", func(t *testing.T) {
		full := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","content":"full","tool_calls":[]}` + "\n"
		fullPath := filepath.Join(t.TempDir(), "full.jsonl")
		if err := os.WriteFile(fullPath, []byte(full), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := newSyntheticCompositeFileReader(context.Background(), compactPath, fullPath, Options{MaxConcurrentPayloadReads: 1})
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		setFullSnapshotCapturedTestHook(t, func(string, int64) {
			close(entered)
			<-release
		})
		resolveDone := make(chan error, 1)
		go func() {
			_, err := r.Resolve(context.Background(), r.Blocks()[1].Key)
			resolveDone <- err
		}()
		<-entered
		payload, err := r.Preview(context.Background(), r.Blocks()[0].Key)
		if err != nil || payload.Text != "compact preview" {
			t.Fatalf("Preview during full scan = %#v, %v", payload, err)
		}
		close(release)
		if err := <-resolveDone; err != nil {
			t.Fatalf("Resolve error = %v", err)
		}
	})
}

func setFullSnapshotCapturedTestHook(t *testing.T, hook func(string, int64)) {
	t.Helper()
	if fullSnapshotCapturedTestHook != nil {
		t.Fatal("full snapshot capture test hook already installed")
	}
	fullSnapshotCapturedTestHook = hook
	t.Cleanup(func() { fullSnapshotCapturedTestHook = nil })
}

func newSyntheticReaderForFull(t *testing.T, full string, opts Options) *FileReader {
	t.Helper()
	compact := `{"step_index":7,"source":"MODEL","type":"TOOL_INVOCATION","tool_calls":[],"truncated_fields":["tool_calls"]}` + "\n"
	fullPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	if err := os.WriteFile(fullPath, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := newSyntheticCompositeFileReader(context.Background(), writeSyntheticCompact(t, compact), fullPath, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
