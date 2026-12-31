package tui

import (
	"fmt"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

type startWatcherSignalMsg struct{}

func (m Model) Init() tea.Cmd {
	if m.screen == ScreenPicker {
		return discoverSessionsCmd(m.opts.LogRoots)
	}

	var cmds []tea.Cmd
	if m.selectedRecordID >= 0 {
		step := m.stepByRecordID[m.selectedRecordID]
		cmds = append(cmds, loadPayloadCmd(
			m.payloadSeq,
			m.transcriptPath,
			m.fullPath,
			m.hasFull,
			false,
			nil,
			step,
		))
	}
	if m.liveEnabled {
		cmds = append(cmds, func() tea.Msg { return startWatcherSignalMsg{} })
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.screen == ScreenInspector {
			m.rebuildGrid()
			m.applyInspectorViewportContent()
		} else {
			m.ensurePickerVisible()
		}
		return m, nil

	case SessionsLoadedMsg:
		m.pickerErr = msg.Err
		m.pickerWarnings = msg.Warnings
		m.sessions = msg.Sessions
		m.applyPickerFilter()
		m.statusMsg = fmt.Sprintf("Discovered %d session(s)", len(m.sessions))
		return m, nil

	case SessionOpenedMsg:
		if msg.Err != nil {
			m.pickerErr = msg.Err
			return m, nil
		}
		m.stopWatcher()
		m.summary.RetireSelections()
		opened := NewModelWithOptions(msg.Info.TranscriptPath, msg.Summary, m.opts)
		opened.hasPicker = true
		opened.payloadSeq = m.payloadSeq + 1
		opened.searchSeq = m.searchSeq + 1
		opened.width = m.width
		opened.height = m.height
		opened.rebuildGrid()
		opened.applyInspectorViewportContent()
		return opened, opened.Init()

	case startWatcherSignalMsg:
		if m.liveEnabled && !m.livePaused && !m.watcherActive {
			return m, m.startWatcher()
		}
		return m, nil

	case reloadResult:
		cmd := m.finishRecovery(msg)
		return m, cmd
	case WatcherEventMsg:
		if m.screen != ScreenInspector || (msg.source != nil && msg.source != m.watcherCh) {
			return m, nil
		}
		if msg.refresh != nil {
			if msg.refresh != m.pendingRefresh {
				return m, nil
			}
			m.pendingRefresh = nil
			m.statusMsg = "Transcript refreshed"
		}
		var cmds []tea.Cmd
		if !m.livePaused || msg.refresh != nil {
			if cmd := m.applyWatcherEvent(msg.Event); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if msg.source != nil && m.watcherActive && m.watcherCh != nil && !m.livePaused {
			cmds = append(cmds, waitForWatcherCmd(m.watcherCh))
		}
		return m, tea.Batch(cmds...)

	case searchFinishedMsg:
		if msg.seq != m.searchSeq || m.screen != ScreenInspector {
			return m, nil
		}
		m.searchMatches = msg.matches
		if len(msg.matches) == 0 {
			m.statusMsg = fmt.Sprintf("No matches for %q", m.searchQuery)
			if msg.incomplete {
				m.statusMsg += " (some payloads unavailable)"
			}
			return m, nil
		}
		cmd := m.jumpToSearchMatch(0)
		if msg.incomplete {
			m.statusMsg += " (some payloads unavailable)"
		}
		return m, cmd

	case PayloadLoadedMsg:
		// Discard stale asynchronous responses from earlier selections.
		if m.recovery != nil || m.screen != ScreenInspector || msg.Seq != m.payloadSeq || msg.RecordID != m.selectedRecordID {
			return m, nil
		}
		m.inspectorLoading = false
		if !m.watcherActive && msg.Index != nil {
			m.fullIndex = msg.Index
			m.fullIndexReady = true
		}
		m.reconcileEstimate(msg.RecordID, msg.RecoveredEstimate)
		m.inspectorCopyRaw = msg.Raw
		m.inspectorErr = msg.Err
		m.inspectorFromFull = msg.FromFull
		m.inspectorFallback = msg.FallbackReason
		m.inspectorDisplayTruncated = msg.DisplayTruncated
		if msg.Err != nil {
			m.inspectorPlainRaw = ""
			m.inspectorRawLines = []string{SanitizeTerminalText(msg.Err.Error())}
		} else {
			m.inspectorPlainRaw = msg.SanitizedRaw
			m.inspectorRawLines = formatPayloadLines(msg.SanitizedRaw, m.rawJSONMode)
		}
		m.applyInspectorViewportContent()
		return m, nil

	case tea.MouseMsg:
		if m.screen != ScreenInspector || m.mode != ModeNormal {
			return m, nil
		}
		return m.handleMouse(msg)

	case tea.KeyMsg:
		if m.screen == ScreenPicker {
			return m.handlePickerKey(msg)
		}
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if key == "ctrl+c" {
		m.stopWatcher()
		m.cancelSearch()
		m.summary.RetireSelections()
		return m, tea.Quit
	}

	if m.mode == ModeHelp {
		if key == "?" || key == "esc" || key == "q" || key == "enter" {
			m.mode = ModeNormal
		}
		return m, nil
	}

	if m.mode == ModeSearch {
		switch key {
		case "esc":
			m.mode = ModeNormal
			m.searchInput = ""
			m.statusMsg = "Search cancelled"
		case "enter":
			m.mode = ModeNormal
			cmd := m.executeSearch(m.searchInput)
			return m, cmd
		case "backspace":
			if len(m.searchInput) > 0 {
				_, size := utf8.DecodeLastRuneInString(m.searchInput)
				m.searchInput = m.searchInput[:len(m.searchInput)-size]
			}
		default:
			if len(msg.Runes) > 0 {
				m.searchInput += string(msg.Runes)
			}
		}
		return m, nil
	}

	switch key {
	case "q":
		m.stopWatcher()
		m.cancelSearch()
		m.summary.RetireSelections()
		return m, tea.Quit
	case "s":
		if m.hasPicker {
			m.stopWatcher()
			m.summary.RetireSelections()
			picker := NewPickerModel(m.opts)
			m.cancelSearch()
			picker.payloadSeq = m.payloadSeq + 1
			picker.searchSeq = m.searchSeq + 1
			picker.width = m.width
			picker.height = m.height
			return picker, picker.Init()
		}
		return m, nil
	case "p":
		if m.recovery != nil {
			return m, nil
		}
		if !m.liveEnabled {
			m.liveEnabled = true
		}
		m.livePaused = !m.livePaused
		if m.livePaused {
			m.stopWatcher()
			m.statusMsg = "Live monitoring PAUSED"
			return m, nil
		}
		m.statusMsg = "Live monitoring RESUMED"
		return m, m.startWatcher()
	case "F":
		m.followLatest = !m.followLatest
		if m.followLatest {
			m.statusMsg = "Follow-latest ON"
		} else {
			m.statusMsg = "Follow-latest OFF"
		}
		return m, nil
	case "r":
		if m.recovery != nil {
			if !m.recovery.exhausted {
				return m, nil
			}
			m.recovery.cancel()
			cmd := m.beginRecovery()
			return m, cmd
		}
		if m.watcherActive {
			return m, nil
		}
		m.statusMsg = "Refreshing transcript..."
		cmd := m.manualRefreshCmd(watcher.ConfigFromSummary(m.summary, m.fullPath))
		return m, cmd
	case "w":
		m.wordWrap = !m.wordWrap
		m.applyInspectorViewportContent()
		if m.wordWrap {
			m.statusMsg = "Word wrap ON"
		} else {
			m.statusMsg = "Word wrap OFF"
		}
		return m, nil
	case "J":
		m.rawJSONMode = !m.rawJSONMode
		if m.inspectorPlainRaw != "" {
			m.inspectorRawLines = formatPayloadLines(m.inspectorPlainRaw, m.rawJSONMode)
			m.applyInspectorViewportContent()
		}
		if m.rawJSONMode {
			m.statusMsg = "Inspector: RAW JSON"
		} else {
			m.statusMsg = "Inspector: FORMATTED JSON"
		}
		return m, nil
	case "y":
		if m.inspectorLoading {
			m.statusMsg = "Payload is still loading"
			return m, nil
		}
		if step, ok := m.stepByRecordID[m.selectedRecordID]; ok && len(step.TruncatedFields) > 0 && !m.inspectorFromFull {
			m.statusMsg = "Full payload unavailable"
			return m, nil
		}
		if m.inspectorCopyRaw == "" {
			m.statusMsg = "Nothing to copy"
			return m, nil
		}
		msg, err := copyToLocalClipboard(m.inspectorCopyRaw)
		if err != nil {
			m.statusMsg = err.Error()
		} else {
			m.statusMsg = msg
		}
		return m, nil
	case "?":
		m.mode = ModeHelp
		return m, nil
	case "tab":
		if m.focus == FocusMatrix {
			m.focus = FocusInspector
		} else {
			m.focus = FocusMatrix
		}
		m.ensureCursorVisible()
		m.applyInspectorViewportContent()
		return m, nil
	case "/":
		m.cancelSearch()
		m.mode = ModeSearch
		m.searchInput = ""
		return m, nil
	case "n":
		return m, m.jumpToSearchMatch(1)
	case "N":
		return m, m.jumpToSearchMatch(-1)
	case "f":
		cmd := m.cycleFilter()
		if m.searchQuery != "" {
			return m, tea.Batch(cmd, m.executeSearch(m.searchQuery))
		}
		return m, cmd
	case "+", "=":
		return m, m.adjustResolution(1)
	case "-", "_":
		return m, m.adjustResolution(-1)
	case "enter":
		if m.focus == FocusMatrix {
			return m, m.cycleAggregatedRecord()
		}
		return m, nil
	}

	// Directional navigation depends on focused pane.
	if m.focus == FocusInspector {
		switch key {
		case "j", "down":
			m.inspectorVP.LineDown(1)
		case "k", "up":
			m.inspectorVP.LineUp(1)
		case "pgdown", "ctrl+d":
			m.inspectorVP.HalfViewDown()
		case "pgup", "ctrl+u":
			m.inspectorVP.HalfViewUp()
		case "l", "right":
			m.inspectorHOffset += 4
			m.applyInspectorViewportContent()
		case "h", "left":
			m.inspectorHOffset -= 4
			if m.inspectorHOffset < 0 {
				m.inspectorHOffset = 0
			}
			m.applyInspectorViewportContent()
		}
		return m, nil
	}

	switch key {
	case "h", "left":
		return m, m.moveCursor(0, -1)
	case "l", "right":
		return m, m.moveCursor(0, 1)
	case "k", "up":
		return m, m.moveCursor(-1, 0)
	case "j", "down":
		return m, m.moveCursor(1, 0)
	}

	return m, nil
}

func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	layout := m.layout()
	if msg.Y < 1 || msg.Y >= m.height-1 || msg.X < 0 || msg.X >= m.width {
		return m, nil
	}

	inMatrix := layout.matrixHeight > 0 && msg.X < layout.matrixWidth
	if layout.stacked {
		inMatrix = inMatrix && msg.Y <= layout.matrixHeight
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		if inMatrix {
			return m, m.moveCursor(-1, 0)
		}
		m.inspectorVP.LineUp(3)
	case tea.MouseButtonWheelDown:
		if inMatrix {
			return m, m.moveCursor(1, 0)
		}
		m.inspectorVP.LineDown(3)
	case tea.MouseButtonLeft:
		if msg.Action != tea.MouseActionPress {
			return m, nil
		}
		if !inMatrix {
			m.focus = FocusInspector
			return m, nil
		}
		m.focus = FocusMatrix
		// The grid follows the screen header, pane border, and matrix title.
		visibleRow := msg.Y - 3
		col := msg.X - 1 - layout.matrixPrefixWidth()
		if visibleRow < 0 || visibleRow >= layout.matrixRows() || col < 0 || col >= m.grid.Cols {
			return m, nil
		}
		row := m.matrixScrollRow + visibleRow
		if cell, ok := m.grid.CellAt(row, col); ok {
			m.cursorRow, m.cursorCol = row, col
			m.cellRecordPos = 0
			m.ensureCursorVisible()
			if cell.PrimaryRecordID != m.selectedRecordID {
				m.selectedRecordID = cell.PrimaryRecordID
				return m, m.triggerPayloadLoad()
			}
		}
	}
	return m, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
