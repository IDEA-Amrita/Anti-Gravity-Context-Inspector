package transcript

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestSelectionSeal(t *testing.T) {
	ctx := context.Background()
	r, _ := setupResolver(t, good)
	writeLog(t, r.path, preview+strings.Replace(preview, "...", "XYZ", 1))
	for _, mutate := range []func([]StepMetadata){
		func(a []StepMetadata) { a[0], a[1] = a[1], a[0]; a[0].RecordID = 0; a[1].RecordID = 1 },
		func(a []StepMetadata) { a[0], a[1] = a[1], a[0] },
		func(a []StepMetadata) { a[0].RecordID = 1 },
		func(a []StepMetadata) { a[0].Category = CategoryToolCall },
		func(a []StepMetadata) { a[0].Source = "foreign" },
		func(a []StepMetadata) { a[0].Type = "foreign" },
		func(a []StepMetadata) { a[0].Span.Offset++ },
		func(a []StepMetadata) { a[0].TruncatedFields[0] = "thinking" },
		func(a []StepMetadata) { _, a[0] = setupResolver(t, good) },
	} {
		s, e := ParseFile(r.path)
		if e != nil {
			t.Fatal(e)
		}
		v, e := OpenResolver(ctx, s, r.full, Limits{})
		if e != nil {
			t.Fatal(e)
		}
		original := s.Steps[0]
		original.TruncatedFields = slices.Clone(original.TruncatedFields)
		mutate(s.Steps)
		if bad, e := OpenResolver(ctx, s, r.full, Limits{}); !errors.Is(e, ErrSelection) {
			t.Errorf("accepted changed summary")
			if bad != nil {
				bad.Retire()
			}
		}
		p, e := v.Resolve(ctx, s.Steps[0])
		if e == nil && s.Steps[0].RecordID == 0 {
			t.Error("accepted changed selection")
		} else if e != nil {
			assertRejected(t, p, e, ErrSelection)
		}
		original.EstimatedTokens++
		p, e = v.Resolve(ctx, original)
		if e != nil || string(p.Raw) != strings.TrimSpace(preview) {
			t.Fatal(e)
		}
		v.Retire()
	}
}

func TestAppendTransaction(t *testing.T) {
	for _, mode := range []string{"replace", "shrink", "forge", "success"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := setupResolver(t, good)
			s, e := ParseFile(r.path)
			if e != nil {
				t.Fatal(e)
			}
			old := s.snapshot
			writeLog(t, r.path, preview+preview+good)
			info, e := os.Stat(r.path)
			if e != nil {
				t.Fatal(e)
			}
			row, e := ParseAppend([]byte(good), s.ParsedBytes, 2)
			if e != nil {
				t.Fatal(e)
			}
			candidate := *s
			candidate.Steps = append(slices.Clone(s.Steps), row)
			candidate.ParsedBytes = info.Size()
			switch mode {
			case "replace":
				writeLog(t, r.path+"2", good)
				if e = os.Rename(r.path+"2", r.path); e != nil {
					t.Fatal(e)
				}
			case "shrink":
				writeLog(t, r.path, good)
			case "forge":
				candidate.Steps[2].Category = CategoryToolCall
			}
			e = candidate.AdvanceSnapshot(info)
			if mode == "success" {
				if e != nil || candidate.Steps[2].RecordID != 2 || old.life.Err() == nil {
					t.Fatal(e)
				}
				return
			}
			if e == nil || old.life.Err() != nil || len(s.Steps) != 2 || candidate.snapshot != old {
				t.Fatal("invalid publication")
			}
			fresh, e := ParseFile(r.path)
			if e != nil || len(fresh.Steps) != int(infoCount(mode)) {
				t.Fatal("reload", e)
			}
		})
	}
}
func infoCount(mode string) int {
	if mode == "forge" {
		return 3
	}
	return 1
}
func TestSchemaAuthority(t *testing.T) {
	for _, v := range []string{"123", "{}", "[]", "null"} {
		r, m := setupResolver(t, strings.Replace(good, "\"ok\"", v, 1))
		r.matches = synthetic
		p, e := r.Resolve(context.Background(), m)
		if e == nil || len(p.Raw) > 0 || p.Status == VerifiedFull {
			t.Errorf("accepted %s", v)
		}
	}
}
func TestSchemaWire(t *testing.T) {
	for _, tc := range []struct {
		field, value string
		want         error
	}{
		{"content", "123", ErrFullFieldType}, {"thinking", "[]", ErrFullFieldType}, {"thinking", "1", ErrFullFieldType}, {"content", "null", ErrFullFieldMissing}, {"other", "{}", ErrUnsupportedSelectionField}, {"tool_calls", "{}", ErrFullFieldType}, {"tool_calls", "[null]", ErrFullFieldType}, {"tool_calls", `[{"args":2}]`, ErrFullFieldType}, {"tool_calls", `[ { "name":"tool","args":{"x":1.00} } ]`, nil}, {"content", `"text"`, nil}, {"thinking", `"thought"`, nil},
	} {
		data := strings.Replace(good, "content", tc.field, 1)
		data = strings.Replace(data, "\"ok\"", tc.value, 1)
		r, _ := setupResolver(t, data)
		writeLog(t, r.path, strings.ReplaceAll(preview, "content", tc.field))
		s, e := ParseFile(r.path)
		if e != nil {
			t.Fatal(e)
		}
		v, e := OpenResolver(context.Background(), s, r.full, Limits{})
		if e != nil {
			t.Fatal(e)
		}
		v.matches = synthetic
		p, e := v.Resolve(context.Background(), s.Steps[0])
		if !errors.Is(e, tc.want) || tc.want != nil && (len(p.Raw) > 0 || p.Status == VerifiedFull) || tc.want == nil && (string(p.Raw) != strings.TrimSpace(data) || p.Status != VerifiedFull) {
			t.Fatal(tc, e)
		}
		var hook hookErrors
		v.boundary = func(stage string) {
			if stage == "fields" {
				hook.record(writeFileRaw(r.full, data+good))
			}
		}
		p, e = v.Resolve(context.Background(), s.Steps[0])
		hook.check(t)
		assertRejected(t, p, e, ErrFullSnapshotStale)
		if errors.Is(e, ErrFullFieldType) || errors.Is(e, ErrUnsupportedSelectionField) {
			t.Fatal(e)
		}
		v.Retire()
	}
}

func TestRejectedResourceAuthority(t *testing.T) {
	for _, tc := range []struct {
		l    Limits
		want error
	}{{Limits{FullBytes: 5}, ErrFullRecordTooLarge}, {Limits{Records: 1}, ErrFullRecordLimit}, {Limits{MetadataBytes: 2}, ErrFullIndexLimit}, {Limits{SnapshotBytes: 3}, ErrFullSnapshotLimit}} {
		r, m := setupResolver(t, good+good)
		r.matches = synthetic
		r.limits = tc.l.defaults()
		ctx, cancel := context.WithCancel(context.Background())
		p, e := r.Resolve(ctx, m)
		if !errors.Is(e, tc.want) || p.Raw != nil {
			t.Errorf("stable %v want %v", e, tc.want)
		}
		t.Run("cancel_and_shrink_while_open", func(t *testing.T) {
			r2, m2 := setupResolver(t, good+good)
			r2.matches = synthetic
			r2.limits = tc.l.defaults()
			ctx2, cancel2 := context.WithCancel(context.Background())
			var hook hookErrors
			r2.boundary = func(stage string) {
				if stage == "publish" {
					cancel2()
					hook.record(writeFileRaw(r2.full, ""))
				}
			}
			p2, e2 := r2.Resolve(ctx2, m2)
			hook.check(t)
			assertRejected(t, p2, e2, ErrFullSnapshotStale)
			if errors.Is(e2, tc.want) || !errors.Is(e2, context.Canceled) {
				t.Error(e2)
			}
		})
		t.Run("cancel_and_remove_while_open", func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("Windows os.Open omits FILE_SHARE_DELETE; open companion file cannot be unlinked while held open")
			}
			var hook hookErrors
			r.boundary = func(stage string) {
				if stage == "publish" {
					cancel()
					hook.record(os.Remove(r.full))
				}
			}
			p, e = r.Resolve(ctx, m)
			hook.check(t)
			assertRejected(t, p, e, ErrFullSnapshotStale)
			if errors.Is(e, tc.want) || !errors.Is(e, os.ErrNotExist) || !errors.Is(e, context.Canceled) {
				t.Error(e)
			}
		})
	}
}
func TestPhysicalWhitespace(t *testing.T) {
	r, _ := setupResolver(t, good)
	for _, pad := range []string{" ", "\t", "\v", "\f", "\u00a0"} {
		for _, body := range []string{pad + "{}", "{}" + pad} {
			for _, end := range []string{"\n", "\r\n"} {
				line := body + end
				writeLog(t, r.path, line)
				_, a := ParseFile(r.path)
				_, b := ParseAppend([]byte(line), 0, 0)
				valid := pad == " " || pad == "\t"
				if (a == nil) != valid || (b == nil) != valid {
					t.Errorf("pad %q: %v %v", pad, a, b)
				}
			}
		}
	}
	for _, bad := range []string{`{"content":"\ud800"}`, `{"content":"\udc00"}`, `{"content":"\ud800\u0041"}`} {
		writeLog(t, r.path, bad+"\n")
		if _, e := ParseFile(r.path); e == nil {
			t.Fatal("bad surrogate accepted")
		}
	}
	writeLog(t, r.path, "\n\t\r\n"+good)
	s, e := ParseFile(r.path)
	if e != nil || len(s.Steps) != 1 || s.Steps[0].Span.Offset != 4 {
		t.Fatal(e)
	}
}
func TestAppendBudgetAndRetry(t *testing.T) {
	for _, limit := range []Limits{{Records: 2}, {MetadataBytes: rowCost(StepMetadata{})*2 + 50}, {Records: 3}} {
		r, _ := setupResolver(t, good)
		s, e := ParseFileContext(context.Background(), r.path, limit)
		if e != nil {
			t.Fatal(e)
		}
		writeLog(t, r.path, preview+preview+good)
		info, e := os.Stat(r.path)
		if e != nil {
			t.Fatal(e)
		}
		row, e := ParseAppend([]byte(good), s.ParsedBytes, 2)
		if e != nil {
			t.Fatal(e)
		}
		next := *s
		next.Steps = append(slices.Clone(s.Steps), row)
		next.ParsedBytes = info.Size()
		next.Steps[2].StepIndex++
		if e = next.AdvanceSnapshot(info); e == nil || s.snapshot.life.Err() != nil {
			t.Fatal("failed validation retired current session")
		}
		next.Steps[2] = row
		e = next.AdvanceSnapshot(info)
		if limit.Records != 3 {
			if !errors.Is(e, ErrCompactRecordLimit) || s.snapshot.life.Err() != nil || len(s.Steps) != 2 {
				t.Fatal(e)
			}
		} else if e != nil || len(next.Steps) != 3 || next.Steps[2].RecordID != 2 {
			t.Fatal(e)
		}
	}
}
func TestFramingEdgeRecovery(t *testing.T) {
	for _, end := range []string{"\n", "\r\n", ""} {
		for _, n := range []int{15, 16, 17, 63, 64, 65, 65536, 3 << 20} {
			data := strings.Repeat("X", n) + end
			r := bufio.NewReaderSize(strings.NewReader(data), 16)
			line, e := ReadFrame(context.Background(), r, int64(n))
			if string(line) != data || end == "" && e != io.EOF || end != "" && e != nil {
				t.Fatal(n, e)
			}
			r = bufio.NewReaderSize(strings.NewReader(data), 16)
			if _, e = ReadFrame(context.Background(), r, int64(n-1)); !errors.Is(e, ErrRecordTooLarge) {
				t.Fatal(n, e)
			}
		}
	}
}
func TestRetirementWinners(t *testing.T) {
	for _, stage := range []string{"publish", "selected", "fields"} {
		r, m := setupResolver(t, good)
		r.matches = synthetic
		reached, release := make(chan struct{}), make(chan struct{})
		r.boundary = func(k string) {
			if k == stage {
				close(reached)
				<-release
			}
		}
		done := make(chan error, 1)
		go func() {
			p, e := r.Resolve(context.Background(), m)
			if p.Raw != nil || p.Status == VerifiedFull {
				t.Error("authority after retirement")
			}
			done <- e
		}()
		<-reached
		r.Retire()
		close(release)
		if e := <-done; !errors.Is(e, ErrRetired) || stage == "publish" && r.generation != nil {
			t.Fatal(stage, e)
		}
	}
}

func TestPhysicalWhitespaceAllPaths(t *testing.T) {
	for _, pad := range []string{"\v", "\f", "\u00a0"} {
		for _, data := range []string{pad + good, strings.TrimSpace(good) + pad + "\r\n"} {
			r, m := setupResolver(t, data)
			r.matches = synthetic
			p, e := r.Resolve(context.Background(), m)
			assertRejected(t, p, e, ErrFullIndexIncomplete)
			if _, e = BuildFullIndex(r.full); e == nil {
				t.Fatal("legacy index accepted invalid whitespace")
			}
			if _, e = BuildStepSpanIndex(r.full); e == nil {
				t.Fatal("step map accepted invalid whitespace")
			}
		}
	}
}

func TestStableResourceReopen(t *testing.T) {
	r, _ := setupResolver(t, good)
	writeLog(t, r.path, preview+preview)
	s, e := ParseFile(r.path)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = OpenResolver(context.Background(), s, r.full, Limits{MetadataBytes: 576}); !errors.Is(e, ErrCompactRecordLimit) {
		t.Fatal(e)
	}
	if _, e = ParseAppend([]byte(good), 0, 50000); !errors.Is(e, ErrCompactRecordLimit) {
		t.Fatal(e)
	}
	if _, e = CheckAppendBatch(32<<20, s.Steps[1]); !errors.Is(e, ErrCompactRecordLimit) {
		t.Fatal(e)
	}
}
