package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/matrix"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/session"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

var (
	version = "0.1.0-mvp"
	commit  = "dev"
	date    = "unknown"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "agci: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return runLegacy(args, stdout, stderr)
	}

	subcmd := args[0]
	switch subcmd {
	case "summary":
		return runSummary(args[1:], stdout)
	case "matrix":
		return runMatrix(args[1:], stdout)
	case "inspect":
		return runInspect(args[1:], stdout)
	case "sessions":
		return runSessions(args[1:], stdout)
	case "tui":
		return runTUI(args[1:])
	case "-v", "--version", "version":
		fmt.Fprintf(stdout, "agci %s (commit %s, built %s)\n", version, commit, date)
		return nil
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		if len(args[0]) > 0 && args[0][0] == '-' {
			return runLegacy(args, stdout, stderr)
		}
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", subcmd)
	}
}

func runLegacy(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("agci", flag.ContinueOnError)
	flags.SetOutput(stderr)
	file := flags.String("file", "", "select an exact compact transcript")
	id := flags.String("session", "", "select an exact conversation ID")
	check := flags.Bool("check", false, "print the selected compact transcript path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	invalid := false
	flags.Visit(func(f *flag.Flag) {
		if (f.Name == "file" || f.Name == "session") && f.Value.String() == "" {
			invalid = true
		}
	})
	if invalid {
		return fmt.Errorf("-file and -session require a non-empty value")
	}
	paths, err := session.Select(context.Background(), session.Options{File: *file, ID: *id})
	if err != nil {
		return err
	}
	if *check {
		_, err = fmt.Fprintln(stdout, paths.Compact)
		return err
	}
	return runTUI([]string{"--transcript", paths.Compact})
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "AGCI (Anti-Gravity Context Inspector)")
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  agci [-file PATH | -session ID] [-check]")
	fmt.Fprintln(w, "  agci summary  --transcript <path>")
	fmt.Fprintln(w, "  agci matrix   --transcript <path> [--width 40] [--tokens-per-cell 0]")
	fmt.Fprintln(w, "  agci inspect  --transcript <path> --step <step_index>")
	fmt.Fprintln(w, "  agci sessions [--log-root <dir>]")
	fmt.Fprintln(w, "  agci tui      [--transcript <path> | --latest | --session <id>] [--log-root <dir>] [--live] [--ascii]")
	fmt.Fprintln(w, "  agci --version | --help")
}

func runSummary(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("summary", flag.ContinueOnError)
	path := fs.String("transcript", "", "Path to Antigravity JSONL transcript")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return fmt.Errorf("--transcript is required")
	}

	summary, err := transcript.ParseFile(*path)
	if err != nil {
		return err
	}
	fullPath, hasFull := transcript.ResolveCompanionFullPath(*path)

	fmt.Fprintf(stdout, "Transcript: %s\n", summary.FilePath)
	fmt.Fprintf(stdout, "Total Steps: %d\n", summary.TotalSteps)
	fmt.Fprintf(stdout, "Accounting Mode: %s\n", summary.AccountingMode)
	fmt.Fprintf(stdout, "Observed Context (latest turn): %d tokens (input=%d, cache_read=%d)\n",
		summary.LatestObservedContextSize, summary.LatestObservedInput, summary.LatestObservedCacheRead)
	fmt.Fprintf(stdout, "Observed Output (sum across turns): %d tokens\n", summary.TotalObservedOutputTokens)
	fmt.Fprintf(stdout, "Estimated Payload (bytes/4 approx): %d tokens\n", summary.TotalEstimated)
	fmt.Fprintf(stdout, "Truncated Records: %d\n", summary.TruncatedStepCount)
	if hasFull {
		fmt.Fprintf(stdout, "Full Transcript: available (%s)\n", fullPath)
	} else {
		fmt.Fprintln(stdout, "Full Transcript: unavailable (compact records only)")
	}

	fmt.Fprintln(stdout, "\nCategory Distribution (estimated payload tokens):")
	cats := make([]string, 0, len(summary.TokensByCategory))
	for c := range summary.TokensByCategory {
		cats = append(cats, string(c))
	}
	sort.Strings(cats)
	for _, c := range cats {
		fmt.Fprintf(stdout, "  %-12s %d\n", c, summary.TokensByCategory[transcript.Category(c)])
	}

	fmt.Fprintln(stdout, "\nNotes & Warnings:")
	fmt.Fprintln(stdout, "  - bytes/4 is an approximation; observed model input_tokens represent cumulative prompt snapshots per turn.")
	for _, w := range summary.Warnings {
		fmt.Fprintf(stdout, "  - %s\n", w)
	}
	return nil
}

func runMatrix(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("matrix", flag.ContinueOnError)
	path := fs.String("transcript", "", "Path to Antigravity JSONL transcript")
	width := fs.Int("width", 40, "Grid width in cells")
	tpc := fs.Int("tokens-per-cell", 0, "Tokens per cell (0 = adaptive)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return fmt.Errorf("--transcript is required")
	}

	summary, err := transcript.ParseFile(*path)
	if err != nil {
		return err
	}
	grid := matrix.BuildGrid(summary, matrix.Config{
		Width:         *width,
		TokensPerCell: *tpc,
	})

	fmt.Fprintf(stdout, "Matrix: %dx%d (%d cells, %d tokens/cell, %d total estimated tokens)\n",
		grid.Cols, grid.Rows, len(grid.Cells), grid.TokensPerCell, grid.TotalTokens)
	fmt.Fprintln(stdout, "Legend: U=user_input  T=thinking  R=response  C=tool_call  O=tool_result  .=other  !=truncated")

	if len(grid.Cells) == 0 {
		fmt.Fprintln(stdout, "(empty session)")
		return nil
	}

	for r := 0; r < grid.Rows; r++ {
		fmt.Fprintf(stdout, "%03d | ", r)
		for c := 0; c < grid.Cols; c++ {
			cell, ok := grid.CellAt(r, c)
			if !ok {
				break
			}
			fmt.Fprint(stdout, glyphForCell(cell))
		}
		fmt.Fprintln(stdout)
	}
	return nil
}

func glyphForCell(c matrix.Cell) string {
	if c.HasTruncated {
		return "!"
	}
	switch c.Category {
	case transcript.CategoryUserInput:
		return "U"
	case transcript.CategoryThinking:
		return "T"
	case transcript.CategoryResponse:
		return "R"
	case transcript.CategoryToolCall:
		return "C"
	case transcript.CategoryToolResult:
		return "O"
	default:
		return "."
	}
}

func runInspect(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	path := fs.String("transcript", "", "Path to Antigravity JSONL transcript")
	stepIdx := fs.Int("step", -1, "step_index to inspect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return fmt.Errorf("--transcript is required")
	}
	if *stepIdx < 0 {
		return fmt.Errorf("--step must be >= 0")
	}

	summary, err := transcript.ParseFile(*path)
	if err != nil {
		return err
	}

	var target *transcript.StepMetadata
	for i := range summary.Steps {
		if summary.Steps[i].StepIndex == *stepIdx {
			target = &summary.Steps[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("step_index %d not found in %s", *stepIdx, *path)
	}

	payload, fromFull, fallbackReason, err := transcript.LoadStepPayload(*path, *target)
	if err != nil {
		return err
	}

	sourceLabel := "compact (transcript.jsonl)"
	if fromFull {
		sourceLabel = "full (transcript_full.jsonl)"
	}

	fmt.Fprintf(stdout, "Step Index: %d | Type: %s | Category: %s | Estimated Tokens: %d\n",
		target.StepIndex, target.Type, target.Category, target.EstimatedTokens)
	fmt.Fprintf(stdout, "Payload Source: %s | Span: [%d:+%d]\n",
		sourceLabel, target.Span.Offset, target.Span.Length)
	if fallbackReason != "" {
		fmt.Fprintf(stdout, "Fallback Notice: %s\n", fallbackReason)
	}

	var pretty bytes.Buffer
	if err := json.Indent(&pretty, payload, "", "  "); err == nil {
		fmt.Fprintln(stdout, pretty.String())
	} else {
		fmt.Fprintln(stdout, string(payload))
	}
	return nil
}

func runSessions(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	logRoot := fs.String("log-root", "", "Override Antigravity log root directory")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var opts session.DiscoveryOptions
	if *logRoot != "" {
		opts.LogRoots = []string{*logRoot}
	}

	sessions, warnings, err := session.Discover(opts)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		fmt.Fprintln(stdout, "No Antigravity transcript sessions found.")
	} else {
		fmt.Fprintf(stdout, "%-38s  %-19s  %10s  %s\n", "SESSION ID", "LAST ACTIVITY", "SIZE", "FULL")
		for _, s := range sessions {
			fullLabel := "compact"
			if s.HasFull {
				fullLabel = "full"
			}
			fmt.Fprintf(stdout, "%-38s  %-19s  %9dB  %s\n",
				s.ID, s.ModTime.Format("2006-01-02 15:04:05"), s.SizeBytes, fullLabel)
		}
	}
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	return nil
}

func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	path := fs.String("transcript", "", "Path to Antigravity JSONL transcript")
	latest := fs.Bool("latest", false, "Open the most recently modified discovered session")
	sessID := fs.String("session", "", "Open a specific discovered session by ID")
	logRoot := fs.String("log-root", "", "Override Antigravity log root directory")
	live := fs.Bool("live", false, "Enable incremental live transcript monitoring")
	ascii := fs.Bool("ascii", false, "Use ASCII matrix glyphs instead of Unicode dots")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var opts tui.Options
	opts.Live = *live
	opts.ASCII = *ascii
	if *logRoot != "" {
		opts.LogRoots = []string{*logRoot}
	}

	selectors := 0
	for _, selected := range []bool{*path != "", *latest, *sessID != ""} {
		if selected {
			selectors++
		}
	}
	if selectors > 1 || fs.NArg() != 0 {
		return fmt.Errorf("choose one transcript selector")
	}
	runtimeCtx, stop := context.WithCancel(context.Background())
	defer stop()
	opts.Runtime = runtimeCtx
	var m tui.Model
	switch {
	case *path != "":
		summary, err := transcript.ParseFile(*path)
		if err != nil {
			return err
		}
		m = tui.NewModelWithOptions(*path, summary, opts)
	case *latest:
		info, _, err := session.FindLatest(session.DiscoveryOptions{LogRoots: opts.LogRoots})
		if err != nil {
			return err
		}
		summary, err := transcript.ParseFile(info.TranscriptPath)
		if err != nil {
			return err
		}
		m = tui.NewModelWithOptions(info.TranscriptPath, summary, opts)
	case *sessID != "":
		info, _, err := session.FindByID(*sessID, session.DiscoveryOptions{LogRoots: opts.LogRoots})
		if err != nil {
			return err
		}
		summary, err := transcript.ParseFile(info.TranscriptPath)
		if err != nil {
			return err
		}
		m = tui.NewModelWithOptions(info.TranscriptPath, summary, opts)
	default:
		m = tui.NewPickerModel(opts)
	}

	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	if _, err := p.Run(); err != nil {
		return fmt.Errorf("tui failed: %w", err)
	}
	return nil
}
