# Anti-Gravity Context Inspector (AGCI)

A standalone, interactive Terminal User Interface (TUI) that bridges Anti-Gravity CLI's visual token dot grid and the underlying session transcript data.

> **Status:** Repository scaffold initialized (implementation pending).

---

## Overview

When debugging complex LLM agent workflows in the Anti-Gravity CLI, `/context` shows an aggregate dot grid of token usage, but doesn't reveal which specific tool call, file read, or reasoning block caused context bloat—and large blocks in `transcript.jsonl` are hidden behind `truncated_fields`.

**AGCI** parses local Anti-Gravity session logs read-only, reconstructs the 2D colored token dot matrix in the terminal, and pairs it with a synchronized split-pane payload inspector.

---

## Planned Features (MVP)

* **Interactive Token Dot Grid:** 2D colored dot matrix scaled to token usage across the conversation.
* **Synchronized Split-Pane Inspection:** Instantaneous (`< 20 ms`) payload preview as you move across dots or turns.
* **6-Category Color Mapping:** System Prompts, User Prompts, Agent Thinking, Agent Responses, Tool Calls, and Tool Results.
* **Vim & Keyboard Navigation:** `h/j/k/l`, arrow keys, `Tab` between panes, `PageUp`/`PageDown` scrolling.
* **Full-Payload Resolution:** Automatically resolves `truncated_fields` (`content`, `thinking`, `tool_calls`) lazily from `transcript_full.jsonl`.
* **Search, Filtering & Export:** `/` to search and highlight matching dots, category filtering, and `y` to copy the inspected payload to clipboard.
* **Session Auto-Discovery:** Launches directly into the most recent active session, with optional CLI flags for specific session IDs or log files.

---

## Guardrails & Constraints

* **Strictly Read-Only:** Never modifies, prunes, or locks active session logs (`~/.gemini/antigravity/brain/<conversation-id>/.system_generated/logs/`).
* **No Proxy / MITM:** Reads local `.jsonl` files directly—never intercepts live CLI network traffic.
* **Terminal-Native Binary:** Built with **Go + Bubble Tea** into a single self-contained executable (no Web UI / Electron).
* **Performance Target:** `< 250 ms` load time and `< 35 MB` memory for a 200,000-token session, with graceful handling of incomplete trailing JSON lines during active writes.

---

## Planned Project Structure

```text
Anti-Gravity-Context-Inspector/
├── cmd/
│   └── agci/               # CLI entry point (flags & startup)
├── internal/
│   ├── session/            # Auto-discovery of local Anti-Gravity session logs
│   ├── transcript/         # Streaming read-only JSONL parser & lazy full-log resolver
│   ├── tokens/             # Deterministic local token estimator & category classifier
│   ├── tui/                # Bubble Tea split-pane UI (dot grid, inspector, search, filter)
│   └── clipboard/          # Cross-platform clipboard export
├── docs/                   # Architecture & implementation plan
├── testdata/               # Sample/synthetic transcript fixtures
├── .gitignore
└── README.md
```
