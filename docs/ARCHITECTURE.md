# AGCI Architecture

## Overview

AGCI (Anti-Gravity Context Inspector) is a local-first, read-only Go terminal application for inspecting Google Antigravity JSONL transcripts.

```
~/.gemini/antigravity/brain/ ──► internal/session (os.Stat discovery, current user only)
                                       │
                                       ▼
transcript.jsonl ──────────────► internal/transcript (streaming bufio.Reader)
                                       ├─► SessionSummary + []StepMetadata (no large text retained)
                                       └─► ByteSpan{Offset, Length} ──► O(1) ReadAt lazy loader
                                                                           │
transcript_full.jsonl ─────────► FullIndex (ByStep + ByRecordID) ◄────────┤
                                       ▲                                   │
                                       │ O(k) FullSpanDelta                │
internal/watcher ──────────────────────┘                                   ▼
  (300ms bounded poll, offset + inode/size reset)              internal/matrix (Grid)
                                                                 ├─► []Cell (row-major)
                                                                 └─► recordToCell map
                                                                           │
                                                                           ▼
                                                               internal/tui (Bubble Tea)
                                                                 ├─► Session Picker
                                                                 ├─► Token Matrix Pane
                                                                 └─► Payload Inspector Pane
```

## Key Design Decisions

1. **Streaming Parse + Lazy `ReadAt`:** `ParseFile` uses `bufio.Reader.ReadBytes('\n')` to stream arbitrarily long JSONL lines (> 64 KB) while discarding large `content`, `thinking`, and `tool_calls` strings after byte-counting. Only `StepMetadata` and `ByteSpan{Offset, Length}` are kept in memory.
2. **Stable `RecordID` Identity:** Each parsed record receives a 0-based `RecordID`. Matrix cells, selection preservation across terminal resizes/filters/live updates, and duplicate `step_index` disambiguation all key on `RecordID`.
3. **Compact-to-Full Resolution:** `BuildFullIndex` maps both `step_index` (slice of spans) and `RecordID` in `transcript_full.jsonl`. Duplicate `step_index` matches are resolved by `RecordID` order and surfaced with an explicit uncertainty warning.
4. **Sanitized, Race-Free TUI:** Untrusted transcript text is stripped of ANSI/OSC/C0/C1 control sequences before formatting. Async payload loads carry a monotonic `payloadSeq` to discard stale responses.
