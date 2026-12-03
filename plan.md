# Anti-Gravity Context Inspector · MVP implementation plan

AGCI should let a developer answer “Which tool call consumed most of this session, and what did it contain?” from one terminal screen. The first milestone should prove that interaction on a large, partially truncated transcript. Search, highlighting, and clipboard export can then use the same selection and payload reader.

The approved [AGCI specification](https://docs.google.com/document/d/1s98-RpH37WP6_4MKcegVXvyZdQ0TiISQU4cg_hmMFqA/edit?tab=t.fdlmuuwhf9m7) defines the release criteria. The implementation below uses Go and the existing Bubble Tea prototype. All transcript access is local, read-only, and compatible with a concurrent writer.

## Starting point

| Area | What the prototype does today | First change |
| --- | --- | --- |
| Launch | `main.go` accepts `-file`. Default discovery picks the newest compact transcript across the user's brain directory. | Verify how a session identifies its workspace before changing the selection rule. |
| Parsing | `parser.go` handles an incomplete trailing line, splits planner responses into blocks, and estimates tokens as UTF-8 bytes divided by four, rounded up. It retains payload strings in memory. | Give each block a stable identity and a reference to its source record. Preserve fields marked truncated even when their previews are empty. |
| Resolution | `resolveFullPayload` reopens and scans the full log from the beginning for each newly selected truncated block. The inspector calls it synchronously and discards errors. | Move reads off the input loop. Share one incremental full-log index across selections. |
| Grid | `tui.go` supports arrow and Vim navigation, pane focus, and paging. It fixes the column count at 14 and rounds every block up to at least one dot. Resolving a block changes its count while the grid and session total retain the old estimate. | Derive the grid, legend, and total from the same estimates. Preserve the selected block when weights or terminal dimensions change. |
| Tests | The two parser tests exercise a partial final line and recovery of truncated content. | Keep both as regression tests. Add a mixed session that exercises the whole selection path. |

The local prototype folder is separate from the GitHub checkout. When implementation begins, bring the Go sources, module files, and existing tests into a working branch of the repository and run `go test ./...` there. Keep the local executable out of source control.

## 1. Prove the path from a dot to a full payload

Build one synthetic fixture pair with six categories, multiple fields at one step, a truncated tool call near the end of the full log, and a partial final line. Give the full tool arguments a unique value absent from the preview. Record expected block order, payloads, and estimates independently of the parser. Generate a larger version for timing. Use these fixtures throughout development so expected results and performance measurements are repeatable.

1. **Index compact records once.** Stream complete JSON records in file order. Retain the record offset and length, step index, field, category, estimated weight, and truncation status. Use record offset plus field as the selection key within the session. Decode the selected field on demand. Keep step-level provider usage separate from per-block estimates so multi-field steps cannot count the same usage several times.
2. **Resolve by step and field.** Open the sibling full log on the first request for a truncated field. Scan forward, remembering step offsets and lengths. Serve earlier indexed steps by seeking. Decode only the requested field for display and bound the cache by bytes. Detect missing fields and ambiguous duplicate step indices. Show the compact preview and a reason when recovery fails. A later request may retry a missing record after the writer appends it.
3. **Keep input responsive.** Deliver resolution results through Bubble Tea commands. Tag each result with its session and block key. A late result may populate the cache, but only the current selection may update the inspector. Show the compact preview while loading and retain the user's scroll position when moving between dots belonging to one block.
4. **Reconcile estimates.** Start from compact text and mark unresolved previews as provisional. On recovery, apply the weight difference exactly once and recompute affected grid positions and category totals. Use the underlying payload for estimation, independent of indentation or terminal styling. Display “estimated tokens” throughout.

**Milestone check.** Select the late truncated tool call, verify the unique value and updated totals, move away during a cold read, then revisit it. The inspector must track the cursor, totals must stay stable on revisit, and instrumentation must show zero full-log reads at startup and no repeated prefix scan. Capture first-frame time, selection-to-preview time, selection-to-full-payload time, and peak resident memory here while design changes are still cheap.

## 2. Make loading predictable on real workspaces

- Keep `-file PATH` as the deterministic entry point. Add `-session ID` for an exact conversation directory. Reject simultaneous selectors with usage text. With neither flag, discover eligible sessions under `~/.gemini/antigravity/brain/<conversation-id>/.system_generated/logs/`.
- Establish workspace membership from a verified local metadata field. Test two workspaces where the newest session belongs to the other one. Choose the newest matching compact transcript by modification time with a stable ID tie-break. If metadata cannot establish membership, explain the ambiguity and offer the exact selectors. Record this as an open discovery requirement until the default succeeds on a representative workspace.
- Treat the file length observed at open as a snapshot boundary. Accept a valid final record without a newline, ignore an incomplete trailing record, and report a count of malformed interior records while retaining good neighbors. Surface file I/O errors separately. Preserve unknown step types with their original source/type label so a new event cannot silently inflate the tool-result category.
- Display media as a MIME type and size when known. Skip encoded media when rendering, estimating text, and searching. Exercise a record larger than the reader's usual buffer and an oversized attachment. Bound temporary decoding and formatting memory as well as retained memory.

**Milestone check.** Test empty and unreadable sessions, exact selectors, workspace ties, missing full logs, empty truncated previews, and absent fields. Run an append writer while opening a session. Assert that it can finish its write and that reopening sees the completed record.

## 3. Make the grid tell the truth at terminal size

Size the grid from the available rows and columns. Allocate its visible dot budget across categories in proportion to their estimated token totals, using largest-remainder rounding. Within each category, map cells to cumulative token ranges in transcript order. Tiny adjacent blocks may share a cell. Provide step-through selection within a shared cell and via the category legend for a category rounded to zero dots. Show the selected step, field, category, and estimate in the inspector.

Use the CLI category colors for system, user, agent thinking, agent text, tool invocation, and tool result. Verify the palette against a reference CLI session. Add readable category labels and a distinct selection marker. Keep the same block selected across resize and reweighting. For a narrow terminal, switch to stacked panes. Clip and scroll by terminal display width so wide characters and long lines cannot shift the layout.

**Milestone check.** Use a fixture with one large tool result and hundreds of tiny messages. Category allocations should differ from their ideal shares by less than one dot, and every block must remain reachable. Exercise `h/j/k/l`, arrows, Tab, PageUp/PageDown, resize, and the empty view. Assert that the selected key always matches the inspector header and text.

## 4. Search, inspect, and copy the same content

- **Search and filter.** Make `/` run a cancellable text search across payloads in the active category filter. Search beyond compact previews through the same resolver, including full-log-only text. Stream match keys back in batches and highlight their dots. Provide next/previous match, clear, and an explicit no-results state. Discard stale batches when the query or filter changes. Indicate incomplete coverage if a truncated field cannot be recovered.
- **Highlight and scroll.** Format JSON arguments, Markdown, and recognized source snippets for the viewport. Fall back to plain text for invalid or unknown formats. Render log-supplied terminal controls visibly so payloads cannot move the cursor or issue clipboard commands. Limit highlighting work to what the user can see.
- **Copy.** Bind `y` to the selected underlying payload, including text outside the viewport. Preserve raw JSON fields through decoding so unknown tool arguments survive display and export. Resolve a truncated selection before copying. If retrieval fails, report that the full payload is unavailable. Use a terminal clipboard mechanism with a documented support check and verify actual paste on each target environment.

**Milestone check.** Search for the full-log-only fixture value, filter to tool calls, inspect the highlighted match, press `y`, and compare the clipboard with the expected payload. Repeat with a missing full log, an unsupported clipboard, and rapid query changes during a scan.

## 5. Release gates

| Gate | Evidence required |
| --- | --- |
| Startup | Use a deterministic 200,000-estimated-token fixture mixing short turns, large outputs, media references, and truncated fields. Measure from process launch through the first usable grid and inspector frame in a pseudo-terminal. Target under 250 ms. |
| Selection | Measure keypress through the painted inspector frame. Exercise navigation in compact, cached-full, and first-time truncated blocks. Target under 20 ms for the requested payload. Report preview and complete-payload timings separately. A fast loading frame alone cannot close this gate. |
| Memory | Measure peak process RSS through startup, a late cold resolution, full-session search, and scrolling a large highlighted payload. Target under 35 MB. Track retained payload cache and largest transient decode if the process exceeds budget. |
| File integrity | Compare fixture hashes before and after inspection on static files. Use a separate concurrent-writer test for partial tails and shared reads. Confirm AGCI opens log files read-only. |
| Portability | Build one self-contained binary per target with `CGO_ENABLED=0`. Smoke-test Linux, macOS, and WSL in ANSI 256-color and TrueColor terminals, including tmux. Verify discovery, keyboard navigation, text scrolling, clipboard behavior, and terminal restoration on exit. |

Run `go test ./...` on every change and `go test -race ./...` on a supported runner for changes to resolution or search. For performance evidence, record the commit, fixture dimensions and byte sizes, CPU, OS, terminal dimensions, filesystem, and cache state. Report the median, p95, and worst observed timings across repeated runs, with cold reads identified separately. Investigate threshold misses against the original target.

**Release decision.** Ship when the eight acceptance criteria in the specification pass through the built CLI, the additional MVP interactions above work on the target terminals, and the benchmark results are reproducible. The most informative first deliverable is the measured late-tool-call fixture from milestone 1.
