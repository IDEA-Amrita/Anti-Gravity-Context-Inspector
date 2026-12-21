package tui

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"
)

type startWatcherSignalMsg struct{}

func (m Model) Init() tea.Cmd {
	if m.screen == ScreenPicker {
		return discoverSessionsCmd(m.opts.LogRoots)
	}

	var cmds []tea.Cmd
	if m.hasFull {
		cmds = append(cmds, buildFullIndexCmd(m.fullPath))
	}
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
		_, rightW, bodyH := m.layoutDimensions()
		m.inspectorVP.Width = maxInt(10, rightW-4)
		m.inspectorVP.Height = maxInt(4, bodyH-6)
		if m.screen == ScreenInspector {
			m.rebuildGrid()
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
		opened := NewModelWithOptions(msg.Info.TranscriptPath, msg.Summary, m.opts)
		opened.hasPicker = true
		opened.width = m.width
		opened.height = m.height
		_, rightW, bodyH := opened.layoutDimensions()
		opened.inspectorVP.Width = maxInt(10, rightW-4)
		opened.inspectorVP.Height = maxInt(4, bodyH-6)
		opened.rebuildGrid()
		return opened, opened.Init()

	case startWatcherSignalMsg:
		if m.liveEnabled && !m.livePaused && !m.watcherActive {
			return m, m.startWatcher()
		}
		return m, nil

	case WatcherEventMsg:
		var cmds []tea.Cmd
		if !m.livePaused {
			if cmd := m.applyWatcherEvent(msg.Event); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if m.watcherActive && m.watcherCh != nil && !m.livePaused {
			cmds = append(cmds, waitForWatcherCmd(m.watcherCh))
		}
		return m, tea.Batch(cmds...)

	case FullIndexLoadedMsg:
		if msg.Err == nil {
			m.fullIndex = msg.Index
			m.fullIndexReady = true
		}
		return m, nil

	case PayloadLoadedMsg:
		// Discard stale asynchronous responses from earlier selections.
		if msg.Seq != m.payloadSeq || msg.RecordID != m.selectedRecordID {
			return m, nil
		}
		m.inspectorLoading = false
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
				m.searchInput = m.searchInput[:len(m.searchInput)-1]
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
		return m, tea.Quit
	case "s":
		if m.hasPicker {
			m.stopWatcher()
			picker := NewPickerModel(m.opts)
			picker.width = m.width
			picker.height = m.height
			return picker, picker.Init()
		}
		return m, nil
	case "p":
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
		m.statusMsg = "Refreshing transcript..."
		return m, manualRefreshCmd(m.transcriptPath, m.fullPath, m.summary.ParsedBytes, m.summary.TotalSteps)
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
		if m.inspectorPlainRaw == "" {
			m.statusMsg = "Nothing to copy"
			return m, nil
		}
		msg, err := copyToLocalClipboard(m.inspectorPlainRaw)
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
		return m, nil
	case "/":
		m.mode = ModeSearch
		m.searchInput = ""
		return m, nil
	case "n":
		return m, m.jumpToSearchMatch(1)
	case "N":
		return m, m.jumpToSearchMatch(-1)
	case "f":
		return m, m.cycleFilter()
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
	leftW, _, _ := m.layoutDimensions()
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		if msg.X < leftW {
			return m, m.moveCursor(-1, 0)
		}
		m.inspectorVP.LineUp(3)
		return m, nil
	case tea.MouseButtonWheelDown:
		if msg.X < leftW {
			return m, m.moveCursor(1, 0)
		}
		m.inspectorVP.LineDown(3)
		return m, nil
	case tea.MouseButtonLeft:
		if msg.Action != tea.MouseActionPress {
			return m, nil
		}
		if msg.X < leftW {
			m.focus = FocusMatrix
			// Matrix content starts at Y=3 (header=1, border=1, title=1) and X=7 (border=1, "000 | "=6).
			row := m.matrixScrollRow + (msg.Y - 3)
			col := msg.X - 7
			if row >= 0 && col >= 0 {
				if cell, ok := m.grid.CellAt(row, col); ok {
					m.cursorRow = row
					m.cursorCol = col
					m.ensureCursorVisible()
					if cell.PrimaryRecordID != m.selectedRecordID {
						m.selectedRecordID = cell.PrimaryRecordID
						m.cellRecordPos = 0
						return m, m.triggerPayloadLoad()
					}
				}
			}
		} else {
			m.focus = FocusInspector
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
