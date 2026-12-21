# Changelog

All notable changes to AGCI (Anti-Gravity Context Inspector) are documented in this file.

## [0.1.0-mvp] - 2026-12-21

### Added
- **Milestone 1:** Go module, streaming JSONL parser (`internal/transcript`), token categorization, `ByteSpan` lazy loading via `ReadAt`, and `transcript_full.jsonl` resolution.
- **Milestone 2:** Terminal-independent dot-matrix layout engine (`internal/matrix`) with adaptive resolution scaling and `agci summary | matrix | inspect` CLI commands.
- **Milestone 3:** Interactive two-pane Bubble Tea + Lip Gloss terminal UI (`internal/tui`) with synchronized matrix navigation, aggregated cell cycling, search (`/`/`n`/`N`), category filtering (`f`), resolution zoom (`+`/`-`), and `agci tui`.
- **Milestone 4:** Current-user session discovery (`internal/session`), interactive session picker, incremental live transcript watcher (`internal/watcher`) with truncation/replacement detection, and `--latest`, `--session`, `--log-root`, `--live` flags.
- **Milestone 5:** Duplicate `step_index` ambiguity detection (`FullIndex`), ANSI/control-sequence sanitization, $O(k)$ watcher delta indexing, colored dot glyphs with `--ascii` fallback, word-wrap (`w`), raw/formatted JSON toggle (`J`), local clipboard export (`y`), and mouse support.
- **Milestone 6:** `--version` flag, cross-platform release build targets (`Makefile`), GitHub Actions CI, `.gitignore`, `docs/ARCHITECTURE.md`, `docs/BENCHMARKS.md`, and `CONTRIBUTING.md`.
