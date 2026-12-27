package transcript

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestInitialFullIndexRejectsAppendDuringSnapshotAndRetries(t *testing.T) {
	first := `{"step_index":1,"source":"USER","type":"USER_INPUT","content":"synthetic prompt"}` + "\n"
	pending := `{"step_index":7,"source":"MODEL"`
	suffix := `,"type":"TOOL_INVOCATION","tool_calls":[]}` + "\n"
	r := newSyntheticReaderForFull(t, first+pending, Options{})
	key := r.Blocks()[0].Key

	setFullSnapshotCapturedTestHook(t, func(path string, size int64) {
		if size != int64(len(first)+len(pending)) {
			t.Fatalf("captured size = %d, want %d", size, len(first)+len(pending))
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.WriteString(suffix)
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append: write error = %v, close error = %v", writeErr, closeErr)
		}
	})

	if _, err := r.Resolve(context.Background(), key); !errors.Is(err, ErrFullSnapshotStale) {
		t.Fatalf("Resolve during append = %v, want %v", err, ErrFullSnapshotStale)
	}
	if state := r.fullIndexSnapshot(); state != nil {
		t.Fatalf("append during scan published stale state: %#v", state)
	}

	// Retry initial indexing, not an incremental refresh of a published index.
	if payload, err := r.Resolve(context.Background(), key); err != nil || payload.Text != "[]" {
		t.Fatalf("retry Resolve = %q, %v, want [] and nil", payload.Text, err)
	}
	state := r.fullIndexSnapshot()
	if state == nil || state.status != fullIndexComplete || len(state.records) != 2 || state.snapshotSize != int64(len(first)+len(pending)+len(suffix)) {
		t.Fatalf("retry did not publish the complete snapshot: %#v", state)
	}
	want := recordIdentity{step: 7, source: "MODEL", typeName: "TOOL_INVOCATION"}
	last := state.records[1]
	if last.identity != want || last.offset != int64(len(first)) || last.length != int64(len(pending)+len(suffix)-1) || last.present != fieldToolCalls {
		t.Fatalf("completed tail metadata = %#v, want identity %+v at offset %d with tool_calls", last, want, len(first))
	}
}
