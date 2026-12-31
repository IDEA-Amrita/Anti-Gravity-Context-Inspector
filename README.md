# AGCI — Anti-Gravity Context Inspector

AGCI is a standalone, local-first, read-only terminal application written in Go for inspecting and debugging AI agent context usage in Google Antigravity JSONL transcripts.

## Problem Statement

Long AI-agent sessions generate large JSONL transcripts where compact logs (`transcript.jsonl`) truncate large tool calls and outputs, while full logs (`transcript_full.jsonl`) are too large to inspect manually. AGCI reconstructs an interactive **token dot-matrix** from the transcript and synchronizes each selected cell with its lazy-loaded raw JSON payload—without modifying logs, running an HTTP proxy, or loading full payloads into memory.

## Key Capabilities

- **Streaming JSONL Parser:** Handles arbitrarily large records (> 64 KB) and incomplete trailing lines without retaining large payload text in RAM.
- **Token Accounting & Categorization:** Separates observed per-turn prompt snapshots (`input_tokens + cache_read_tokens`) from additive per-step `bytes / 4` payload estimates across `user_input`, `thinking`, `response`, `tool_call`, `tool_result`, and `other`.
- **Adaptive Dot-Matrix Visualization:** Compact colored dot glyphs (`●`, `◈`, `◆`, `○`, `❖`, `▲`) with `--ascii` fallback, dynamic resolution scaling (`+`/`-`), category filtering (`f`), and $O(1)$ coordinate/step lookup across terminal resizes.
- **Lazy Compact-to-Full Payload Inspector:** Uses `ByteSpan` + `os.File.ReadAt` to load only the selected record on demand, resolving `transcript_full.jsonl` with explicit ambiguity warnings if duplicate `step_index` values occur.
- **Session Discovery & Live Monitoring:** Scopes discovery to the current user's Antigravity log directories (or `--log-root`), provides an interactive session picker, and tails active transcripts incrementally (`--live`) with truncation/rotation detection.

## Architecture

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the full architectural diagram and design trade-offs.

## Installation

### From Source (Go 1.24+)
```bash
go install ./cmd/agci
```

### Build Local Binary / Release Archives
```bash
make build      # builds dist/agci
make release    # builds linux/amd64, linux/arm64, darwin/arm64 archives + SHA256SUMS
```

To install system-wide on Ubuntu/WSL:
```bash
sudo cp dist/agci-linux-amd64 /usr/local/bin/agci
```

## Quick Start

```bash
# Check version and help
agci --version
agci --help

# Discover available sessions
agci sessions
agci sessions --log-root evidence

# Open interactive session picker
agci tui

# Open latest session with live monitoring
agci tui --latest --live

# Open a specific transcript (or with ASCII glyphs)
agci tui --transcript evidence/E03-large/transcript.jsonl
agci tui --transcript evidence/E03-large/transcript.jsonl --ascii

# Non-interactive CLI inspection
agci summary --transcript evidence/E01-basic/transcript.jsonl
agci matrix  --transcript evidence/E03-large/transcript.jsonl --width 40
agci inspect --transcript evidence/E03-large/transcript.jsonl --step 7
```

## TUI Keyboard Shortcuts

| Key | Action |
|---|---|
| `h/j/k/l` or Arrows | Move cursor in Matrix, or scroll Inspector (vertical + horizontal) when focused |
| `Tab` | Switch focus between Token Matrix and Payload Inspector |
| `Enter` | Cycle through underlying records inside an aggregated cell |
| `/` | Search record metadata and payload text in the active filter |
| `n` / `N` | Jump to next / previous search match |
| `f` | Cycle category filter |
| `+` / `-` | Increase / decrease matrix resolution (tokens per cell) |
| `w` | Toggle word-wrap in Payload Inspector |
| `J` | Toggle formatted vs raw JSON in Payload Inspector |
| `y` | Copy inspected payload to local clipboard (`clip.exe`, `wl-copy`, `xclip`, `xsel`) |
| `p` | Pause / resume live transcript monitoring |
| `F` | Toggle follow-latest mode during live monitoring |
| `r` | Refresh once while paused or offline, or retry a failed reload |
| `s` | Return to session picker (when launched with discovery) |
| `?` | Toggle keyboard shortcut help overlay |
| `q` / `Ctrl+C` | Exit AGCI |

## Supported Environments

- **Primary Verified Environment:** Ubuntu on WSL2 (`linux/amd64`, Go 1.27.5).
- **Cross-Compiled Targets (not runtime-verified on target hardware):** `linux/arm64`, `darwin/arm64`.

## Performance Results

Measured on Ubuntu/WSL2 (`i5-1340P`, Go `1.27.5`):
- **200,000-token end-to-end init:** `5.94 ms` (target `< 250 ms`)
- **200,000-token peak RSS (`/usr/bin/time -v`):** `10,112 KiB` (`~9.88 MiB`, target `< 35 MB`)
- **1,000,000-token peak RSS (`/usr/bin/time -v`):** `13,352 KiB` (`~13.04 MiB`)
- **Incremental live append (`PollOnce`):** `22.49 µs/op`

Full benchmark methodology and tables are in [docs/BENCHMARKS.md](docs/BENCHMARKS.md).

## Privacy & Security Design

- Strictly read-only: never modifies, truncates, or writes to source Antigravity logs.
- Zero network calls, HTTP proxies, or telemetry.
- Scopes default session discovery to the current user profile only.
- Strips untrusted ANSI/OSC/C0/C1 control sequences from transcript data before terminal rendering.

## Transcript Refresh

When a transcript is replaced, AGCI refreshes the selected record. If the full transcript disappears or fails validation, the inspector falls back to the compact record and restores its provisional token estimate. Press `r` while paused to check for a repaired file without resuming live monitoring.

## Known Limitations

- Inspector display is capped at `64 KiB` per record for terminal responsiveness.
- `bytes / 4` is an approximation for payload size; `output_tokens` inclusion of `thinking` tokens is model-dependent.
- Live monitoring uses bounded `300 ms` polling for WSL `/mnt/c` filesystem reliability.
- Search reports incomplete coverage when a payload is unavailable.

## Future Roadmap

- Configurable color themes and exportable session summary reports
- Native Linux/macOS runtime verification in CI
