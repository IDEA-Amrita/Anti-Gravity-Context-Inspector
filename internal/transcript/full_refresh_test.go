package transcript

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const refreshedCalls = `[ { "full": "🚀", "value":1.00 } ]`

var refreshTarget = strings.Replace(exactTool, "[]", refreshedCalls, 1)
var unrelated = strings.Replace(exactTool, "7", "8", 1)

func resolveWant(t *testing.T, r *FileReader, want error) {
	t.Helper()
	p, err := r.Resolve(context.Background(), r.Blocks()[0].Key)
	if !errors.Is(err, want) || want == nil && p.Text != refreshedCalls || want != nil && p.Text != "" {
		t.Fatalf("got %q, %v want %v", p.Text, err, want)
	}
}

func compareRebuild(t *testing.T, r *FileReader, data string, want error) {
	t.Helper()
	fresh := newSyntheticReaderForFull(t, data, r.opts)
	resolveWant(t, fresh, want)
	a, b := r.fullIndexSnapshot(), fresh.fullIndexSnapshot()
	if a == nil || b == nil || a.digest != sha256.Sum256([]byte(data)) || a.digest != b.digest || a.stableEnd != int64(strings.LastIndexByte(data, '\n')+1) || a.stableEnd != b.stableEnd || a.committedFrames != strings.Count(data, "\n") || a.hasTail != (a.stableEnd < int64(len(data))) || a.status != b.status || a.logicalBytes != b.logicalBytes || !reflect.DeepEqual(a.records, b.records) {
		t.Fatalf("refresh %+v rebuild %+v", a, b)
	}
}

func TestRefreshCardinality(t *testing.T) {
	for _, dup := range []string{refreshTarget, strings.Replace(exactTool, "tool_calls", "absent", 1)} {
		r := newSyntheticReaderForFull(t, unrelated, Options{})
		blocks := r.Blocks()
		resolveWant(t, r, ErrFullMatchMissing)
		data := unrelated
		for i, extra := range []string{refreshTarget, unrelated + unrelated, unrelated, dup} {
			old := r.fullIndexSnapshot()
			appendReviewRecord(t, r.fullPath, extra)
			resolveWant(t, r, ErrFullSnapshotStale)
			if _, err := r.fullIndexSnapshot().unique(context.Background(), recordIdentity{}); !errors.Is(err, ErrFullIndexIncomplete) {
				t.Fatal(err)
			}
			want := error(nil)
			if i == 3 {
				want = ErrFullMatchAmbiguous
			}
			resolveWant(t, r, want)
			next := r.fullIndexSnapshot()
			if next.generation != old.generation+1 || next.verifiedBytes != int64(len(data)) || next.parsedBytes != int64(len(extra)) || next.parsedFrames != strings.Count(extra, "\n") || !reflect.DeepEqual(old.records, next.records[:len(old.records)]) || &old.records[0] == &next.records[0] {
				t.Fatal("metadata reuse or scan range")
			}
			data += extra
			compareRebuild(t, r, data, want)
			if !reflect.DeepEqual(blocks, r.Blocks()) {
				t.Fatal("blocks changed")
			}
		}
	}
}

func TestRefreshBoundary(t *testing.T) {
	line := strings.TrimSuffix(refreshTarget, "\n")
	for _, tt := range []struct {
		name, tail, extra string
		want              error
	}{
		{"lf", line, "\n", nil}, {"crlf", line, "\r\n", nil}, {"splitCR", line + "\r", "\n", nil},
		{"space", line, " \t\n", nil}, {"concatenation", line, exactTool, ErrFullIndexIncomplete},
		{"object", line[:12], line[12:] + "\n" + unrelated, nil},
		{"utf8", line[:strings.Index(line, "🚀")+1], line[strings.Index(line, "🚀")+1:] + "\n", nil},
		{"literal", `{"a":tr`, `ue,"step_index":8,"source":"B","type":"C"}` + "\n" + refreshTarget, nil},
		{"escape", `{"a":"\u2`, `63a","step_index":8,"source":"B","type":"C"}` + "\n" + refreshTarget, nil},
		{"blank", line, "\n\n", ErrFullIndexIncomplete}, {"bad", line, "\nbad\n", ErrFullIndexIncomplete},
		{"pending duplicate", line, "\n" + line, ErrFullIndexIncomplete},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, unrelated+tt.tail, Options{})
			resolveWant(t, r, ErrFullIndexIncomplete)
			resolveWant(t, r, ErrFullIndexIncomplete)
			appendReviewRecord(t, r.fullPath, tt.extra)
			resolveWant(t, r, tt.want)
			s := r.fullIndexSnapshot()
			if s.stableEnd < int64(len(unrelated)) || s.verifiedBytes != int64(len(unrelated+tt.tail)) || s.parsedBytes != int64(len(tt.tail+tt.extra)) {
				t.Fatal("bad replay range")
			}
			compareRebuild(t, r, unrelated+tt.tail+tt.extra, tt.want)
			if tt.want == nil {
				m := s.records[1]
				wantLine := line
				if tt.name == "space" {
					wantLine += " \t"
				}
				if tt.name == "literal" || tt.name == "escape" {
					m = s.records[2]
				}
				wantOffset := strings.Index(unrelated+tt.tail+tt.extra, wantLine)
				if m.offset != int64(wantOffset) || m.length != int64(len(wantLine)) || m.fingerprint != sha256.Sum256([]byte(wantLine)) || m.identity != (recordIdentity{step: 7, source: "MODEL", typeName: "TOOL_INVOCATION"}) || m.present != fieldToolCalls {
					t.Fatalf("metadata %+v", m)
				}
			} else if s.hasTail {
				appendReviewRecord(t, r.fullPath, "\n")
				resolveWant(t, r, ErrFullMatchAmbiguous)
			} else {
				appendReviewRecord(t, r.fullPath, unrelated)
				resolveWant(t, r, ErrFullIndexIncomplete)
			}
		})
	}
}

func TestRefreshLimits(t *testing.T) {
	line := strings.TrimSuffix(refreshTarget, "\n")
	for _, tt := range []struct {
		name         string
		opts         Options
		first, extra string
		want         error
	}{
		{"record", Options{MaxFullRecordBytes: int64(len(line))}, line, "\n", nil},
		{"over", Options{MaxFullRecordBytes: int64(len(line))}, line, " \n", ErrFullRecordTooLarge},
		{"frames", Options{MaxFullRecords: 2}, unrelated + line, "\n", nil},
		{"more", Options{MaxFullRecords: 2}, unrelated + line, "\n" + unrelated, ErrFullRecordLimit},
		{"snapshot", Options{MaxFullSnapshotBytes: int64(len(refreshTarget))}, line, "\n", nil},
		{"snapshot over", Options{MaxFullSnapshotBytes: int64(len(refreshTarget))}, line, "\n ", ErrFullSnapshotLimit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newSyntheticReaderForFull(t, tt.first, tt.opts)
			resolveWant(t, r, ErrFullIndexIncomplete)
			appendReviewRecord(t, r.fullPath, tt.extra)
			resolveWant(t, r, tt.want)
			if tt.want != nil && r.fullIndexSnapshot().status == fullIndexComplete {
				t.Fatal("published over limit")
			}
		})
	}
	long := strings.Replace(unrelated, "MODEL", strings.Repeat("Q", 4096), 1)
	data := strings.Repeat(long, 100) + refreshTarget
	oracle := newSyntheticReaderForFull(t, data, Options{})
	resolveWant(t, oracle, nil)
	for _, delta := range []int64{0, 1} {
		r := newSyntheticReaderForFull(t, long, Options{MaxFullIndexBytes: oracle.fullIndexSnapshot().logicalBytes - delta})
		resolveWant(t, r, ErrFullMatchMissing)
		appendReviewRecord(t, r.fullPath, data[len(long):])
		resolveWant(t, r, ErrFullSnapshotStale)
		if delta == 0 {
			resolveWant(t, r, nil)
			compareRebuild(t, r, data, nil)
		} else {
			resolveWant(t, r, ErrFullIndexLimit)
		}
	}
}

func TestRefreshInvalidation(t *testing.T) {
	for _, mode := range []string{"rewrite", "delimiter", "shrink", "replace", "remove", "rollback", "same size", "pending bytes"} {
		t.Run(mode, func(t *testing.T) {
			data := unrelated + refreshTarget
			if mode == "pending bytes" {
				data += "{"
			}
			r := newSyntheticReaderForFull(t, data, Options{})
			if mode == "pending bytes" {
				resolveWant(t, r, ErrFullIndexIncomplete)
			} else {
				resolveWant(t, r, nil)
			}
			stamp := r.fullIndexSnapshot().info.ModTime()
			write := func(data string) {
				if err := os.WriteFile(r.fullPath, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "rewrite":
				write(strings.Replace(data, "MODEL", "OTHER", 1) + unrelated)
				resolveWant(t, r, ErrFullSnapshotStale)
			case "pending bytes":
				write(data[:len(data)-1] + "[" + unrelated)
			case "delimiter":
				write(strings.Replace(data, "\n", " ", 1) + unrelated)
				resolveWant(t, r, ErrFullSnapshotStale)
			case "shrink":
				write(unrelated)
			case "replace":
				if err := os.Rename(writeSyntheticCompact(t, data), r.fullPath); err != nil {
					t.Fatal(err)
				}
			case "remove":
				if err := os.Remove(r.fullPath); err != nil {
					t.Fatal(err)
				}
			case "rollback":
				appendReviewRecord(t, r.fullPath, unrelated+unrelated)
				resolveWant(t, r, ErrFullSnapshotStale)
				write(data + unrelated)
			case "same size":
				if err := os.Chtimes(r.fullPath, stamp, stamp.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			resolveWant(t, r, ErrFullSnapshotStale)
			write(data + unrelated)
			if err := os.Chtimes(r.fullPath, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			resolveWant(t, r, ErrFullSnapshotStale)
		})
	}
}

func TestRefreshPendingSequence(t *testing.T) {
	r := newSyntheticReaderForFull(t, "", Options{})
	resolveWant(t, r, ErrFullMatchMissing)
	data := ""
	for _, piece := range []string{refreshTarget[:4], refreshTarget[4:15], refreshTarget[15 : len(refreshTarget)-1], "\r", "\n"} {
		if data == "" {
			appendReviewRecord(t, r.fullPath, piece)
			resolveWant(t, r, ErrFullSnapshotStale)
		} else {
			appendReviewRecord(t, r.fullPath, piece)
		}
		data += piece
		want := error(ErrFullIndexIncomplete)
		if piece == "\n" {
			want = nil
		}
		resolveWant(t, r, want)
		compareRebuild(t, r, data, want)
	}
}

func TestRefreshCompactCompatibility(t *testing.T) {
	compact := strings.Replace(exactTool, "[]", `["local"]`, 1)
	other := strings.Replace(compact, "7", "8", 1)
	compact = strings.Replace(compact, `"tool_calls":`, `"truncated_fields":["tool_calls"],"tool_calls":`, 1)
	ctx := context.Background()
	r, err := NewFileReader(ctx, writeSyntheticCompact(t, compact+other), t.TempDir(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	b := r.Blocks()
	r.refresh.checkpoint = func(string) { t.Fatal("unexpected full scan") }
	if _, err := r.Resolve(ctx, b[0].Key); !errors.Is(err, ErrMatchingUnsupported) || !errors.Is(err, ErrResolutionUnsupported) {
		t.Fatal(err)
	}
	for i := range b {
		p, e := r.Preview(ctx, b[i].Key)
		if e != nil || p.Text != `["local"]` {
			t.Fatal(p, e)
		}
	}
	p, e := r.Resolve(ctx, b[1].Key)
	if e != nil || p.Text != `["local"]` || r.fullIndexSnapshot() != nil {
		t.Fatal(p, e)
	}
}

func FuzzRefreshSplit(f *testing.F) {
	f.Add([]byte(refreshTarget), uint16(17))
	f.Add([]byte(refreshTarget+unrelated), uint16(len(refreshTarget)))
	f.Add([]byte("bad\n"+refreshTarget), uint16(2))
	f.Fuzz(func(t *testing.T, data []byte, split uint16) {
		if len(data) > 8192 {
			return
		}
		cut := int(split) % (len(data) + 1)
		r := newSyntheticReaderForFull(t, string(data[:cut]), Options{})
		ctx := context.Background()
		_, _ = r.Resolve(ctx, r.Blocks()[0].Key)
		old := r.fullIndexSnapshot()
		if old == nil || cut == len(data) || old.status == fullIndexInvalid && !old.replayable {
			return
		}
		appendReviewRecord(t, r.fullPath, string(data[cut:]))
		read := func(reader *FileReader) (Payload, error) { return reader.Resolve(ctx, reader.Blocks()[0].Key) }
		if old.status == fullIndexComplete {
			if _, err := read(r); !errors.Is(err, ErrFullSnapshotStale) {
				t.Fatal(err)
			}
		}
		p, e := read(r)
		fresh := newSyntheticReaderForFull(t, string(data), Options{})
		q, other := read(fresh)
		a, b := r.fullIndexSnapshot(), fresh.fullIndexSnapshot()
		if p.Text != q.Text || errors.Is(e, ErrFullIndexIncomplete) != errors.Is(other, ErrFullIndexIncomplete) || a == nil || b == nil || a.status != b.status || a.digest != b.digest || a.stableEnd != b.stableEnd || !reflect.DeepEqual(a.records, b.records) {
			t.Fatalf("split=%d %v vs %v", cut, e, other)
		}
	})
}
func TestRefreshRestoredPrefix(t *testing.T) {
	r := newSyntheticReaderForFull(t, refreshTarget, Options{})
	resolveWant(t, r, nil)
	data := refreshTarget + unrelated
	if err := os.WriteFile(r.fullPath, []byte(strings.Replace(data, "MODEL", "OTHER", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	resolveWant(t, r, ErrFullSnapshotStale)
	resolveWant(t, r, ErrFullSnapshotStale)
	if err := os.WriteFile(r.fullPath, []byte(data+unrelated), 0600); err != nil {
		t.Fatal(err)
	}
	resolveWant(t, r, ErrFullSnapshotStale)
}

func TestRefreshPayloadSemantics(t *testing.T) {
	compact := strings.Replace(exactTool, "[]", `["preview"]`, 1)
	compact = strings.Replace(compact, `"tool_calls":`, `"truncated_fields":["content","thinking","tool_calls"],"tool_calls":`, 1)
	base := newSyntheticReaderForFull(t, unrelated, Options{})
	ctx := context.Background()
	r, err := newSyntheticCompositeFileReader(ctx, writeSyntheticCompact(t, compact), base.fullPath, Options{})
	if err != nil {
		t.Fatal(err)
	}
	resolveWant(t, r, ErrFullMatchMissing)
	record := strings.Replace(refreshTarget, `"tool_calls":`, `"content":"雪\n","thinking":"\u263A","tool_calls":`, 1)
	appendReviewRecord(t, r.fullPath, record)
	resolveWant(t, r, ErrFullSnapshotStale)
	for i, want := range []string{"雪\n", "☺", refreshedCalls} {
		p, err := r.Resolve(ctx, r.Blocks()[i].Key)
		if err != nil || p.Text != want {
			t.Fatal(i, p, err)
		}
	}
}

func TestRefreshMalformedPrefixCannotHeal(t *testing.T) {
	for _, line := range []string{"\n", "bad\n", strings.Replace(exactTool, "7", "null", 1)} {
		r := newSyntheticReaderForFull(t, line+"{", Options{})
		resolveWant(t, r, ErrFullIndexIncomplete)
		appendReviewRecord(t, r.fullPath, "}\n"+refreshTarget)
		resolveWant(t, r, ErrFullIndexIncomplete)
		if r.fullIndexSnapshot().generation != 1 {
			t.Fatal("invalid prefix was reused")
		}
	}
}

func TestRefreshCapturedRangeIsImmutable(t *testing.T) {
	r := newSyntheticReaderForFull(t, refreshTarget, Options{})
	resolveWant(t, r, nil)
	old := r.fullIndexSnapshot()
	frozen := *old
	records := append([]fullRecordMeta(nil), old.records...)
	for i := 0; i < 24; i++ {
		appendReviewRecord(t, r.fullPath, unrelated)
		resolveWant(t, r, ErrFullSnapshotStale)
		resolveWant(t, r, nil)
		if !reflect.DeepEqual(*old, frozen) || !reflect.DeepEqual(old.records, records) {
			t.Fatal("changed prior generation")
		}
	}
	compareRebuild(t, r, refreshTarget+strings.Repeat(unrelated, 24), nil)
}
