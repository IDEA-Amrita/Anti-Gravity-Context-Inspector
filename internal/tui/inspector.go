package tui

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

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
	if len(m.inspectorRawLines) == 0 {
		m.inspectorVP.SetContent("")
		return
	}

	if m.wordWrap && m.inspectorVP.Width > 4 {
		wrapped := make([]string, 0, len(m.inspectorRawLines))
		for _, line := range m.inspectorRawLines {
			wrapped = append(wrapped, wrapLine(line, m.inspectorVP.Width)...)
		}
		m.inspectorVP.SetContent(strings.Join(wrapped, "\n"))
		return
	}

	if m.inspectorHOffset <= 0 {
		m.inspectorVP.SetContent(strings.Join(m.inspectorRawLines, "\n"))
		return
	}

	shifted := make([]string, len(m.inspectorRawLines))
	for i, line := range m.inspectorRawLines {
		shifted[i] = sliceVisibleRunes(line, m.inspectorHOffset)
	}
	m.inspectorVP.SetContent(strings.Join(shifted, "\n"))
}

func wrapLine(s string, width int) []string {
	if width <= 0 || len(s) <= width {
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	vis := 0
	inEsc := false
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			inEsc = true
		}
		if inEsc {
			cur.WriteByte(s[i])
			if (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') {
				inEsc = false
			}
			i++
			continue
		}
		r := rune(s[i])
		size := 1
		if r >= 0x80 {
			for _, ru := range s[i:] {
				r = ru
				size = len(string(ru))
				break
			}
		}
		if vis >= width {
			out = append(out, cur.String())
			cur.Reset()
			vis = 0
		}
		cur.WriteRune(r)
		vis++
		i += size
	}
	out = append(out, cur.String())
	return out
}

// sliceVisibleRunes skips offset visible characters while preserving ANSI escape sequences.
func sliceVisibleRunes(s string, offset int) string {
	if offset <= 0 {
		return s
	}
	var out strings.Builder
	visible := 0
	inEsc := false
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			inEsc = true
		}
		if inEsc {
			out.WriteByte(s[i])
			if (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') {
				inEsc = false
			}
			i++
			continue
		}
		// Advance by rune.
		r := rune(s[i])
		size := 1
		if r >= 0x80 {
			for _, ru := range s[i:] {
				r = ru
				size = len(string(ru))
				break
			}
		}
		if visible >= offset {
			out.WriteRune(r)
		}
		visible++
		i += size
	}
	return out.String()
}
