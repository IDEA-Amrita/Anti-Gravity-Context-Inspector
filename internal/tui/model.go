package tui

import (
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type model struct {
	sessionLabel string
	width        int
}

// Run starts the terminal UI for the selected transcript.
func Run(sessionLabel string) error {
	sessionLabel = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, sessionLabel)
	_, err := tea.NewProgram(model{sessionLabel: sessionLabel, width: 80}, tea.WithAltScreen()).Run()
	return err
}

func (m model) Init() tea.Cmd { return nil }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case tea.KeyMsg:
		if msg.String() == "q" || msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m model) View() string {
	if m.width <= 0 {
		return ""
	}

	header := []string{"Anti-Gravity Context Inspector", m.sessionLabel}
	for i, line := range header {
		header[i] = ansi.Truncate(line, m.width, "…")
	}

	grid := "Token grid\nTranscript reader pending"
	inspector := "Payload inspector\nNo block selected"
	panes := grid + "\n\n" + inspector
	if m.width >= 76 {
		width := (m.width - 3) / 2
		panes = lipgloss.JoinHorizontal(lipgloss.Top, lipgloss.NewStyle().Width(width).Render(grid), " │ ", inspector)
	}

	lines := strings.Split(panes, "\n")
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, m.width, "…")
	}
	return strings.Join(header, "\n") + "\n\n" + strings.Join(lines, "\n") + "\n\n" + ansi.Truncate("q  Quit", m.width, "…")
}
