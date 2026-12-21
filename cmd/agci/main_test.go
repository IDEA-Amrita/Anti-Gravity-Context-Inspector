package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLISummaryMatrixInspect(t *testing.T) {
	e01 := filepath.Join("..", "..", "evidence", "E01-basic", "transcript.jsonl")
	e03 := filepath.Join("..", "..", "evidence", "E03-large", "transcript.jsonl")

	var out, errOut bytes.Buffer
	if err := run([]string{"summary", "--transcript", e01}, &out, &errOut); err != nil {
		t.Fatalf("summary failed: %v", err)
	}
	if !strings.Contains(out.String(), "Total Steps: 6") {
		t.Errorf("unexpected summary output:\n%s", out.String())
	}

	out.Reset()
	if err := run([]string{"matrix", "--transcript", e03, "--width", "20"}, &out, &errOut); err != nil {
		t.Fatalf("matrix failed: %v", err)
	}
	if !strings.Contains(out.String(), "Matrix: 20x") || !strings.Contains(out.String(), "!") {
		t.Errorf("unexpected matrix output:\n%s", out.String())
	}

	out.Reset()
	if err := run([]string{"inspect", "--transcript", e03, "--step", "7"}, &out, &errOut); err != nil {
		t.Fatalf("inspect failed: %v", err)
	}
	if !strings.Contains(out.String(), "Payload Source: full (transcript_full.jsonl)") {
		t.Errorf("expected full transcript resolution for step 7, got:\n%s", out.String())
	}

	out.Reset()
	evidenceRoot := filepath.Join("..", "..", "evidence")
	if err := run([]string{"sessions", "--log-root", evidenceRoot}, &out, &errOut); err != nil {
		t.Fatalf("sessions failed: %v", err)
	}
	if !strings.Contains(out.String(), "E01-basic") || !strings.Contains(out.String(), "E03-large") {
		t.Errorf("expected E01-basic and E03-large in sessions output:\n%s", out.String())
	}

	out.Reset()
	if err := run([]string{"--version"}, &out, &errOut); err != nil {
		t.Fatalf("--version failed: %v", err)
	}
	if !strings.Contains(out.String(), "agci ") {
		t.Errorf("unexpected version output: %s", out.String())
	}

	out.Reset()
	if err := run([]string{"--help"}, &out, &errOut); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	if !strings.Contains(out.String(), "AGCI (Anti-Gravity Context Inspector)") {
		t.Errorf("unexpected help output: %s", out.String())
	}

	if err := run([]string{"summary", "--transcript", "/nonexistent/file.jsonl"}, &out, &errOut); err == nil {
		t.Fatal("expected error for nonexistent transcript")
	}
}
