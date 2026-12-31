package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func (m Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	if m.screen == ScreenPicker {
		return fitTerminal(m.renderPicker(), m.width, m.height)
	}
	if m.mode == ModeHelp {
		return fitTerminal(m.renderHelpOverlay(), m.width, m.height)
	}
	if m.width < 3 || m.height < 5 {
		return fitTerminal("AGCI", m.width, m.height)
	}

	layout := m.layout()
	var panes []string
	if layout.matrixHeight > 0 {
		panes = append(panes, m.renderMatrixPane(layout))
	}
	if layout.inspectorHeight > 0 {
		panes = append(panes, m.renderInspectorPane(layout.inspectorWidth, layout.inspectorHeight))
	}
	body := lipgloss.JoinHorizontal(lipgloss.Top, panes...)
	if layout.stacked {
		body = lipgloss.JoinVertical(lipgloss.Left, panes...)
	}
	return fitTerminal(lipgloss.JoinVertical(lipgloss.Left, m.renderHeader(), body, m.renderFooter()), m.width, m.height)
}

func fitTerminal(text string, width, height int) string {
	lines := strings.Split(text, "\n")
	lines = lines[:min(len(lines), height)]
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "")
	}
	return strings.Join(lines, "\n")
}

func renderPane(style lipgloss.Style, text string, width, height int) string {
	content := fitTerminal(strings.TrimSuffix(text, "\n"), width-2, height-2)
	return style.Width(width - 2).Height(height - 2).Render(content)
}

func (m Model) renderHeader() string {
	obs := "n/a"
	if m.summary.LatestObservedContextSize > 0 {
		obs = fmt.Sprintf("%d", m.summary.LatestObservedContextSize)
	}
	liveBadge := ""
	if m.liveEnabled {
		state := "LIVE"
		if m.livePaused {
			state = "PAUSED"
		}
		follow := ""
		if m.followLatest {
			follow = " FOLLOW"
		}
		refTime := ""
		if !m.lastRefreshAt.IsZero() {
			refTime = " @" + m.lastRefreshAt.Format("15:04:05")
		}
		liveBadge = fmt.Sprintf(" | [%s +%d%s%s]", state, m.newRecordsCount, follow, refTime)
	}
	text := fmt.Sprintf(
		"AGCI | %s | Est: %d tok | ObsCtx: %s | Steps: %d | Provisional: %d%s",
		m.sessionName,
		m.summary.TotalEstimated,
		obs,
		m.summary.TotalSteps,
		m.summary.TruncatedStepCount-len(m.compactEstimates),
		liveBadge,
	)
	return headerStyle.Width(m.width).Render(ansi.Truncate(text, max(1, m.width-2), ""))
}

func (m Model) renderMatrixPane(layout paneLayout) string {
	style := paneInactiveStyle
	if m.focus == FocusMatrix {
		style = paneActiveStyle
	}

	var b strings.Builder
	filterLabel := "ALL"
	if m.filterCategory != "" {
		filterLabel = string(m.filterCategory)
	}
	fmt.Fprintf(&b, "%s  scale:%d tok/cell  filter:%s\n",
		paneTitleStyle.Render("TOKEN MATRIX"), m.grid.TokensPerCell, filterLabel)

	if len(m.grid.Cells) == 0 {
		b.WriteString(mutedStyle.Render("(no matching steps)") + "\n")
	} else {
		endRow := m.matrixScrollRow + layout.matrixRows()
		if endRow > m.grid.Rows {
			endRow = m.grid.Rows
		}
		for r := m.matrixScrollRow; r < endRow; r++ {
			if layout.matrixPrefixWidth() > 0 {
				if r < 1000 {
					fmt.Fprintf(&b, "%03d | ", r)
				} else {
					b.WriteString("    | ")
				}
			}
			for c := 0; c < m.grid.Cols; c++ {
				cell, ok := m.grid.CellAt(r, c)
				if !ok {
					break
				}
				selected := r == m.cursorRow && c == m.cursorCol
				b.WriteString(renderCellGlyph(cell.Category, cell.MixedCategory, cell.HasTruncated, selected, m.asciiGlyphs))
			}
			b.WriteByte('\n')
		}
	}

	if m.asciiGlyphs {
		b.WriteString(mutedStyle.Render("U:user T:think R:resp C:call O:res *:mix !:trunc"))
	} else {
		b.WriteString(mutedStyle.Render("●user ◈think ●resp ◆call ○res ❖mix ▲trunc"))
	}
	return renderPane(style, b.String(), layout.matrixWidth, layout.matrixHeight)
}

func (m Model) inspectorDetails(height int) []string {
	var b strings.Builder
	b.WriteString(paneTitleStyle.Render("PAYLOAD INSPECTOR"))
	if m.selectedRecordID < 0 {
		return []string{b.String(), mutedStyle.Render("(empty session)")}
	}

	step := m.stepByRecordID[m.selectedRecordID]
	origin := "compact"
	if m.inspectorFromFull {
		origin = "full"
	}

	cell, hasCell := m.grid.CellAt(m.cursorRow, m.cursorCol)
	aggInfo := ""
	if hasCell && cell.IsAggregated() {
		aggInfo = fmt.Sprintf("  [cell %d/%d, Enter:next]", m.cellRecordPos+1, len(cell.RecordIDs))
	}

	modeBadges := ""
	if m.rawJSONMode {
		modeBadges += " [RAW]"
	}
	if m.wordWrap {
		modeBadges += " [WRAP]"
	}

	fmt.Fprintf(&b, "\nrec:%d step:%d cat:%s%s%s\n",
		step.RecordID, step.StepIndex, step.Category, aggInfo, modeBadges)
	estimateLabel := ""
	if _, recovered := m.compactEstimates[step.RecordID]; len(step.TruncatedFields) > 0 && !recovered {
		estimateLabel = " (provisional)"
	}
	fmt.Fprintf(&b, "est:%d tok%s  origin:%s  hoff:%d\n",
		step.EstimatedTokens, estimateLabel, origin, m.inspectorHOffset)
	if height >= 9 {
		fmt.Fprintf(&b, "%s: %d est tok  time:%s\n", step.Category,
			m.summary.TokensByCategory[step.Category], SanitizeTerminalText(step.CreatedAt))
	}

	if step.InputTokens > 0 || step.CacheReadTokens > 0 || step.OutputTokens > 0 {
		fmt.Fprintf(&b, "obs(turn): in=%d cache=%d out=%d\n",
			step.InputTokens, step.CacheReadTokens, step.OutputTokens)
	}
	if m.inspectorFallback != "" {
		b.WriteString(warningStyle.Render("fallback: "+m.inspectorFallback) + "\n")
	}
	if m.inspectorDisplayTruncated {
		b.WriteString(warningStyle.Render("note: display capped at 64 KiB") + "\n")
	}

	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	return lines[:min(len(lines), max(1, height-3))]
}

func (m Model) renderInspectorPane(width, height int) string {
	style := paneInactiveStyle
	if m.focus == FocusInspector {
		style = paneActiveStyle
	}
	details := m.inspectorDetails(height)
	if m.selectedRecordID >= 0 {
		switch {
		case m.inspectorLoading:
			details = append(details, mutedStyle.Render("Loading payload..."))
		case m.inspectorErr != nil:
			details = append(details, errorStyle.Render("Error: "+SanitizeTerminalText(m.inspectorErr.Error())))
		default:
			details = append(details, m.inspectorVP.View())
		}
	}
	return renderPane(style, strings.Join(details, "\n"), width, height)
}

func (m Model) renderFooter() string {
	if m.mode == ModeSearch {
		return footerStyle.Width(m.width).Render(ansi.Truncate(fmt.Sprintf("Search: /%s_   (Enter:search  Esc:cancel)", m.searchInput), max(1, m.width-2), ""))
	}
	pos := "pos:none"
	if m.selectedRecordID >= 0 {
		pos = fmt.Sprintf("pos:(%d,%d) rec:%d", m.cursorRow, m.cursorCol, m.selectedRecordID)
	}
	searchInfo := ""
	if m.searchQuery != "" {
		if len(m.searchMatches) > 0 {
			searchInfo = fmt.Sprintf(" | match %d/%d", m.searchMatchPos+1, len(m.searchMatches))
		} else {
			searchInfo = " | match 0/0"
		}
	}
	status := ""
	if m.statusMsg != "" {
		status = " | " + SanitizeTerminalText(m.statusMsg)
	}
	hints := "hjkl:move Tab:focus Enter:cell /:search f:filter +/-:scale w:wrap J:raw y:copy ?:help q:quit"
	if m.width < 80 {
		hints = "hjkl Tab Enter / f +/- w J y ? q"
	}
	line := fmt.Sprintf("%s%s | %s%s", pos, searchInfo, hints, status)
	if m.layout().stacked && m.height < 12 {
		line = "Tab:switch pane  ?:help  q:quit"
	}
	// Navigation and diagnostics can be longer than the terminal. Keep
	// the recovery action first even if navigation overwrote the status.
	if m.recovery != nil {
		line = m.recovery.notice()
		if strings.HasPrefix(m.statusMsg, line) {
			line = SanitizeTerminalText(m.statusMsg)
		}
	}
	return footerStyle.Width(m.width).Render(ansi.Truncate(line, max(1, m.width-2), ""))
}

func (m Model) renderHelpOverlay() string {
	help := `AGCI — Keyboard Shortcuts

  hjkl / Arrows   Move cursor in Matrix (or scroll Inspector when focused)
  Tab             Switch focus between Token Matrix and Payload Inspector
  Enter           Cycle underlying records in an aggregated cell
  /               Search record metadata and payload text
  n / N           Jump to next / previous search match
  f               Cycle category filter
  + / -           Adjust tokens-per-cell resolution
  w               Toggle word-wrap in Payload Inspector
  J               Toggle formatted vs raw JSON in Payload Inspector
  y               Copy inspected payload to local clipboard
  p               Pause / resume live transcript monitoring
  F               Toggle follow-latest mode during live monitoring
  r               Refresh transcript / retry failed reload
  s               Return to session picker (when launched with discovery)
  ?               Toggle this help screen
  q / Ctrl+C      Quit AGCI

Press ?, Esc, Enter, or q to close.`
	return paneActiveStyle.Padding(1, 2).Render(help)
}
