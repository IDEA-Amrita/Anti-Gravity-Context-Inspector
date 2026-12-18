package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/session"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/tui"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var opts session.Options
	flags := flag.NewFlagSet("agci", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.File, "file", "", "open an exact path to a compact transcript")
	flags.StringVar(&opts.ID, "session", "", "open an exact Antigravity conversation ID")
	check := flags.Bool("check", false, "print the selected compact transcript path and exit")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: agci [-file PATH | -session ID] [-check]")
		fmt.Fprintln(stderr, "With no selector, open the newest conversation for the current workspace.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var emptySelector bool
	flags.Visit(func(f *flag.Flag) {
		if (f.Name == "file" || f.Name == "session") && f.Value.String() == "" {
			emptySelector = true
		}
	})
	if emptySelector || (opts.File != "" && opts.ID != "") || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}

	paths, err := session.Select(ctx, opts)
	if err != nil {
		fmt.Fprintln(stderr, "agci:", err)
		return 1
	}
	if *check {
		fmt.Fprintln(stdout, paths.Compact)
		return 0
	}
	if err := tui.Run(paths.Compact); err != nil {
		fmt.Fprintln(stderr, "agci:", err)
		return 1
	}
	return 0
}
