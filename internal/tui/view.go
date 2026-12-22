package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func (m Model) View() string {
	if m.screen == ScreenPicker {
		return m.renderPicker()
	}
	if m.mode == ModeHelp {
		return m.renderHelpOverlay()
	}

	leftW, rightW, bodyH := m.layoutDimensions()
	header := m.renderHeader()
	leftPane := m.renderMatrixPane(leftW, bodyH)
	rightPane := m.renderInspectorPane(rightW, bodyH)
	body := lipgloss.JoinHorizontal(lipgloss.Top, leftPane, rightPane)
	footer := m.renderFooter()

	return lipgloss.JoinVertical(lipgloss.Left, header, body, footer)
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
	if m.width > 0 && len(text) > m.width {
		text = text[:m.width]
	}
	return headerStyle.Width(m.width).Render(text)
}

func (m Model) renderMatrixPane(width, height int) string {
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
		b.WriteString(mutedStyle.Render("\n(no matching steps in session)"))
	} else {
		vpRows := height - 5
		if vpRows < 1 {
			vpRows = 1
		}
		endRow := m.matrixScrollRow + vpRows
		if endRow > m.grid.Rows {
			endRow = m.grid.Rows
		}
		for r := m.matrixScrollRow; r < endRow; r++ {
			fmt.Fprintf(&b, "%03d | ", r)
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
	return style.Width(width - 2).Height(height - 2).Render(b.String())
}

func (m Model) renderInspectorPane(width, height int) string {
	style := paneInactiveStyle
	if m.focus == FocusInspector {
		style = paneActiveStyle
	}

	var b strings.Builder
	b.WriteString(paneTitleStyle.Render("PAYLOAD INSPECTOR"))

	if m.selectedRecordID < 0 {
		b.WriteString("\n" + mutedStyle.Render("(empty session)"))
		return style.Width(width - 2).Height(height - 2).Render(b.String())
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

	fmt.Fprintf(&b, "  rec:%d step:%d cat:%s%s%s\n",
		step.RecordID, step.StepIndex, step.Category, aggInfo, modeBadges)
	estimateLabel := ""
	if _, recovered := m.compactEstimates[step.RecordID]; len(step.TruncatedFields) > 0 && !recovered {
		estimateLabel = " (provisional)"
	}
	fmt.Fprintf(&b, "est:%d tok%s  origin:%s  hoff:%d\n",
		step.EstimatedTokens, estimateLabel, origin, m.inspectorHOffset)
	fmt.Fprintf(&b, "%s: %d est tok  time:%s\n", step.Category,
		m.summary.TokensByCategory[step.Category], SanitizeTerminalText(step.CreatedAt))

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

	if m.inspectorLoading {
		b.WriteString(mutedStyle.Render("Loading payload..."))
	} else if m.inspectorErr != nil {
		b.WriteString(errorStyle.Render("Error: " + m.inspectorErr.Error()))
	} else {
		b.WriteString(m.inspectorVP.View())
	}

	return style.Width(width - 2).Height(height - 2).Render(b.String())
}

func (m Model) renderFooter() string {
	if m.mode == ModeSearch {
		return footerStyle.Width(m.width).Render(fmt.Sprintf("Search: /%s_   (Enter:search  Esc:cancel)", m.searchInput))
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
	if m.width > 0 && len(line) > m.width {
		line = line[:m.width]
	}
	return footerStyle.Width(m.width).Render(line)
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
  r               Manual refresh of transcript
  s               Return to session picker (when launched with discovery)
  ?               Toggle this help screen
  q / Ctrl+C      Quit AGCI

Press ?, Esc, Enter, or q to close.`
	return paneActiveStyle.Padding(1, 2).Render(help)
}
