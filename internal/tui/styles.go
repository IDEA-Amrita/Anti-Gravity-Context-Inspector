package tui

import (
	"bytes"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

var (
	colorBorderActive   = lipgloss.Color("39")  // bright cyan
	colorBorderInactive = lipgloss.Color("240") // muted gray
	colorHeaderBg       = lipgloss.Color("235")
	colorHeaderFg       = lipgloss.Color("255")
	colorMuted          = lipgloss.Color("244")
	colorWarning        = lipgloss.Color("214") // amber
	colorError          = lipgloss.Color("196") // red
	colorCursorBg       = lipgloss.Color("255")
	colorCursorFg       = lipgloss.Color("16")

	colorUserInput  = lipgloss.Color("39")  // blue/cyan
	colorThinking   = lipgloss.Color("177") // magenta
	colorResponse   = lipgloss.Color("42")  // green
	colorToolCall   = lipgloss.Color("220") // yellow
	colorToolResult = lipgloss.Color("250") // light gray/white
	colorOther      = lipgloss.Color("242") // dark gray

	headerStyle = lipgloss.NewStyle().
			Background(colorHeaderBg).
			Foreground(colorHeaderFg).
			Bold(true).
			Padding(0, 1)

	footerStyle = lipgloss.NewStyle().
			Foreground(colorMuted).
			Padding(0, 1)

	paneActiveStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorderActive)

	paneInactiveStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorBorderInactive)

	paneTitleStyle = lipgloss.NewStyle().Bold(true)

	cursorStyle = lipgloss.NewStyle().
			Background(colorCursorBg).
			Foreground(colorCursorFg).
			Bold(true)

	warningStyle = lipgloss.NewStyle().Foreground(colorWarning).Bold(true)
	errorStyle   = lipgloss.NewStyle().Foreground(colorError).Bold(true)
	mutedStyle   = lipgloss.NewStyle().Foreground(colorMuted)

	jsonKeyStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("81"))
	jsonStringStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	jsonNumberStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("215"))
	jsonBoolStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("177"))
)

func categoryColor(cat transcript.Category) lipgloss.Color {
	switch cat {
	case transcript.CategoryUserInput:
		return colorUserInput
	case transcript.CategoryThinking:
		return colorThinking
	case transcript.CategoryResponse:
		return colorResponse
	case transcript.CategoryToolCall:
		return colorToolCall
	case transcript.CategoryToolResult:
		return colorToolResult
	default:
		return colorOther
	}
}

func categorySymbol(cat transcript.Category, mixed, truncated, ascii bool) string {
	if ascii {
		if truncated {
			return "!"
		}
		if mixed {
			return "*"
		}
		switch cat {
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

	if truncated {
		return "▲"
	}
	if mixed {
		return "❖"
	}
	switch cat {
	case transcript.CategoryUserInput:
		return "●"
	case transcript.CategoryThinking:
		return "◈"
	case transcript.CategoryResponse:
		return "●"
	case transcript.CategoryToolCall:
		return "◆"
	case transcript.CategoryToolResult:
		return "○"
	default:
		return "·"
	}
}

// renderCellGlyph renders a single matrix cell preserving its category color
// even when truncated or selected.
func renderCellGlyph(cat transcript.Category, mixed, truncated, selected, ascii bool) string {
	sym := categorySymbol(cat, mixed, truncated, ascii)
	if selected {
		return cursorStyle.Render(sym)
	}
	st := lipgloss.NewStyle().Foreground(categoryColor(cat))
	if truncated {
		st = st.Bold(true).Underline(true)
	}
	return st.Render(sym)
}

// highlightJSON applies lightweight, line-by-line ANSI coloring to pretty-printed JSON.
func highlightJSON(pretty string) string {
	lines := strings.Split(pretty, "\n")
	var out bytes.Buffer
	out.Grow(len(pretty) + len(lines)*8)

	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		trimmed := strings.TrimSpace(line)
		indentLen := len(line) - len(strings.TrimLeft(line, " \t"))
		if indentLen > 0 {
			out.WriteString(line[:indentLen])
		}

		// Key-value line: `"key": value`
		if strings.HasPrefix(trimmed, "\"") {
			if colonIdx := strings.Index(trimmed, "\":"); colonIdx > 0 {
				keyPart := trimmed[:colonIdx+1]
				rest := trimmed[colonIdx+1:]
				out.WriteString(jsonKeyStyle.Render(keyPart))
				out.WriteString(":")
				valPart := strings.TrimPrefix(rest, ":")
				out.WriteString(colorJSONValue(valPart))
				continue
			}
		}
		out.WriteString(colorJSONValue(trimmed))
	}
	return out.String()
}

func colorJSONValue(val string) string {
	trimmed := strings.TrimSpace(val)
	leadSpaces := len(val) - len(strings.TrimLeft(val, " "))
	prefix := ""
	if leadSpaces > 0 {
		prefix = val[:leadSpaces]
	}

	if strings.HasPrefix(trimmed, "\"") {
		return prefix + jsonStringStyle.Render(trimmed)
	}
	if strings.HasPrefix(trimmed, "true") || strings.HasPrefix(trimmed, "false") || strings.HasPrefix(trimmed, "null") {
		return prefix + jsonBoolStyle.Render(trimmed)
	}
	if len(trimmed) > 0 && ((trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-') {
		return prefix + jsonNumberStyle.Render(trimmed)
	}
	return val
}
