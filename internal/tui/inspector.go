package tui

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

const maxInspectorDisplayBytes = 64 * 1024

func loadPayloadCmd(
	seq uint64,
	transcriptPath, fullPath string,
	hasFull, fullIndexReady bool,
	fullIndex *transcript.FullIndex,
	step transcript.StepMetadata,
) tea.Cmd {
	return func() tea.Msg {
		idx := fullIndex
		// Index the companion only when a truncated record needs it.
		if len(step.TruncatedFields) > 0 && hasFull && !fullIndexReady {
			built, err := transcript.BuildFullIndex(fullPath)
			if err == nil {
				idx = built
			}
		}

		raw, fromFull, fallback, err := transcript.LoadStepPayloadWithFullIndex(
			transcriptPath, fullPath, hasFull, idx, step,
		)
		if err != nil {
			return PayloadLoadedMsg{
				Seq:      seq,
				RecordID: step.RecordID,
				Err:      err,
			}
		}

		var recoveredEstimate *int
		if fromFull && fallback == "" {
			if estimate, ok := transcript.EstimateRecoveredStep(step, raw); ok {
				recoveredEstimate = &estimate
			} else if len(step.TruncatedFields) > 0 {
				fallback = "Full payload could not be verified; estimate remains provisional"
			}
		}

		sanitized := SanitizeTerminalText(string(raw))
		displayTrunc := false
		if len(sanitized) > maxInspectorDisplayBytes {
			end := maxInspectorDisplayBytes
			for !utf8.RuneStart(sanitized[end]) {
				end--
			}
			sanitized = sanitized[:end] + "\n... [display bounded at 64 KiB for UI responsiveness]"
			displayTrunc = true
		}

		return PayloadLoadedMsg{
			Seq:               seq,
			RecordID:          step.RecordID,
			SanitizedRaw:      sanitized,
			Raw:               string(raw),
			RecoveredEstimate: recoveredEstimate,
			Index:             idx,
			FromFull:          fromFull,
			FallbackReason:    SanitizeTerminalText(fallback),
			DisplayTruncated:  displayTrunc,
		}
	}
}

func formatPayloadLines(sanitizedRaw string, rawMode bool) []string {
	text := sanitizedRaw
	if !rawMode {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, []byte(sanitizedRaw), "", "  "); err == nil {
			text = highlightJSON(pretty.String())
		}
	}
	return strings.Split(text, "\n")
}

func (m *Model) triggerPayloadLoad() tea.Cmd {
	if m.recovery != nil {
		return nil
	}
	if m.selectedRecordID < 0 {
		m.inspectorLoading = false
		m.inspectorRawLines = []string{"(no record selected)"}
		m.inspectorVP.SetContent("(no record selected)")
		return nil
	}
	step, ok := m.stepByRecordID[m.selectedRecordID]
	if !ok {
		return nil
	}

	m.payloadSeq++
	m.inspectorLoading = true
	m.inspectorCopyRaw = ""
	m.inspectorErr = nil
	m.inspectorFromFull = false
	m.inspectorFallback = ""
	m.inspectorDisplayTruncated = false
	m.inspectorHOffset = 0
	m.inspectorVP.GotoTop()

	return loadPayloadCmd(
		m.payloadSeq,
		m.transcriptPath,
		m.fullPath,
		m.hasFull,
		m.fullIndexReady,
		m.fullIndex,
		step,
	)
}

func (m *Model) applyInspectorViewportContent() {
	layout := m.layout()
	m.inspectorVP.Width = max(1, layout.inspectorWidth-2)
	m.inspectorVP.Height = max(1, layout.inspectorHeight-2-len(m.inspectorDetails(layout.inspectorHeight)))

	lines := m.inspectorRawLines
	if m.wordWrap || m.inspectorHOffset > 0 {
		lines = make([]string, 0, len(m.inspectorRawLines))
		for _, line := range m.inspectorRawLines {
			if m.wordWrap {
				lines = append(lines, ansi.Hardwrap(line, m.inspectorVP.Width, true))
			} else {
				lines = append(lines, ansi.Cut(line, m.inspectorHOffset, m.inspectorHOffset+m.inspectorVP.Width))
			}
		}
	}
	m.inspectorVP.SetContent(strings.Join(lines, "\n"))
}
