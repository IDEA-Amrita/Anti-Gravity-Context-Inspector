package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/session"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
)

// SessionsLoadedMsg carries discovered sessions for the interactive picker.
type SessionsLoadedMsg struct {
	Sessions []session.SessionInfo
	Warnings []string
	Err      error
}

// SessionOpenedMsg carries a parsed session when selected from the picker.
type SessionOpenedMsg struct {
	Info    session.SessionInfo
	Summary *transcript.SessionSummary
	Err     error
}

func discoverSessionsCmd(roots []string) tea.Cmd {
	return func() tea.Msg {
		sessions, warnings, err := session.Discover(session.DiscoveryOptions{LogRoots: roots})
		return SessionsLoadedMsg{
			Sessions: sessions,
			Warnings: warnings,
			Err:      err,
		}
	}
}

func openSessionCmd(info session.SessionInfo) tea.Cmd {
	return func() tea.Msg {
		summary, err := transcript.ParseFile(info.TranscriptPath)
		return SessionOpenedMsg{
			Info:    info,
			Summary: summary,
			Err:     err,
		}
	}
}

func (m *Model) applyPickerFilter() {
	q := strings.ToLower(strings.TrimSpace(m.pickerQuery))
	if q == "" {
		m.filteredSessions = append([]session.SessionInfo(nil), m.sessions...)
	} else {
		m.filteredSessions = m.filteredSessions[:0]
		for _, s := range m.sessions {
			if strings.Contains(strings.ToLower(s.ID), q) ||
				strings.Contains(strings.ToLower(s.TranscriptPath), q) {
				m.filteredSessions = append(m.filteredSessions, s)
			}
		}
	}
	if m.pickerCursor >= len(m.filteredSessions) {
		m.pickerCursor = maxInt(0, len(m.filteredSessions)-1)
	}
	m.ensurePickerVisible()
}

func (m *Model) ensurePickerVisible() {
	vpRows := maxInt(1, m.height-7)
	if m.pickerCursor < m.pickerScroll {
		m.pickerScroll = m.pickerCursor
	}
	if m.pickerCursor >= m.pickerScroll+vpRows {
		m.pickerScroll = m.pickerCursor - vpRows + 1
	}
	if m.pickerScroll < 0 {
		m.pickerScroll = 0
	}
}

func (m Model) handlePickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		m.stopWatcher()
		return m, tea.Quit
	}

	if m.pickerSearching {
		switch key {
		case "esc":
			m.pickerSearching = false
			m.pickerSearchInput = ""
		case "enter":
			m.pickerSearching = false
			m.pickerQuery = m.pickerSearchInput
			m.applyPickerFilter()
		case "backspace":
			if len(m.pickerSearchInput) > 0 {
				m.pickerSearchInput = m.pickerSearchInput[:len(m.pickerSearchInput)-1]
			}
		default:
			if len(msg.Runes) > 0 {
				m.pickerSearchInput += string(msg.Runes)
			}
		}
		return m, nil
	}

	switch key {
	case "q":
		m.stopWatcher()
		return m, tea.Quit
	case "r":
		m.statusMsg = "Refreshing sessions..."
		return m, discoverSessionsCmd(m.opts.LogRoots)
	case "/":
		m.pickerSearching = true
		m.pickerSearchInput = m.pickerQuery
		return m, nil
	case "j", "down":
		if m.pickerCursor+1 < len(m.filteredSessions) {
			m.pickerCursor++
			m.ensurePickerVisible()
		}
	case "k", "up":
		if m.pickerCursor > 0 {
			m.pickerCursor--
			m.ensurePickerVisible()
		}
	case "enter":
		if len(m.filteredSessions) > 0 && m.pickerCursor < len(m.filteredSessions) {
			sel := m.filteredSessions[m.pickerCursor]
			m.statusMsg = fmt.Sprintf("Opening %s...", sel.ID)
			return m, openSessionCmd(sel)
		}
	}
	return m, nil
}

func (m Model) renderPicker() string {
	header := headerStyle.Width(m.width).Render(
		fmt.Sprintf("AGCI — Session Picker | %d session(s) discovered", len(m.filteredSessions)),
	)

	var b strings.Builder
	if m.pickerErr != nil {
		b.WriteString(errorStyle.Render("Discovery error: "+m.pickerErr.Error()) + "\n")
	}
	for _, w := range m.pickerWarnings {
		b.WriteString(warningStyle.Render("warning: "+w) + "\n")
	}

	if len(m.filteredSessions) == 0 {
		b.WriteString(mutedStyle.Render("\nNo Antigravity sessions found in default locations.\n"))
		b.WriteString(mutedStyle.Render("Try:\n  agci tui --log-root <dir>\n  agci tui --transcript <path>\n\nPress 'r' to refresh or 'q' to quit.\n"))
	} else {
		fmt.Fprintf(&b, "  %-38s  %-19s  %10s  %s\n", "SESSION ID", "LAST ACTIVITY", "SIZE", "FULL")
		vpRows := maxInt(1, m.height-7)
		end := m.pickerScroll + vpRows
		if end > len(m.filteredSessions) {
			end = len(m.filteredSessions)
		}
		for i := m.pickerScroll; i < end; i++ {
			s := m.filteredSessions[i]
			prefix := "  "
			if i == m.pickerCursor {
				prefix = "> "
			}
			fullLabel := "compact"
			if s.HasFull {
				fullLabel = "full"
			}
			id := SanitizeTerminalText(s.ID)
			id = ansi.Truncate(id, 38, "...")
			line := fmt.Sprintf("%s%-38s  %-19s  %9dB  %s",
				prefix, id, s.ModTime.Format("2006-01-02 15:04:05"), s.SizeBytes, fullLabel)
			if i == m.pickerCursor {
				b.WriteString(cursorStyle.Render(line))
			} else {
				b.WriteString(line)
			}
			b.WriteByte('\n')
		}
	}

	bodyH := maxInt(6, m.height-3)
	body := paneActiveStyle.Width(maxInt(20, m.width-2)).Height(bodyH - 2).Render(b.String())

	var footer string
	if m.pickerSearching {
		footer = footerStyle.Width(m.width).Render(fmt.Sprintf("Filter sessions: /%s_  (Enter:apply  Esc:cancel)", m.pickerSearchInput))
	} else {
		footer = footerStyle.Width(m.width).Render("j/k or arrows:move  Enter:open  /:search  r:refresh  q:quit")
	}
	return header + "\n" + body + "\n" + footer
}
