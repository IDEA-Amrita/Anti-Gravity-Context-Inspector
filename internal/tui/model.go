package tui

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/charmbracelet/bubbles/viewport"

	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/matrix"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/session"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/transcript"
	"github.com/IDEA-Amrita/Anti-Gravity-Context-Inspector/internal/watcher"
)

// ScreenMode distinguishes the interactive session picker from the two-pane inspector.
type ScreenMode int

const (
	ScreenInspector ScreenMode = iota
	ScreenPicker
)

// Options configures optional TUI features such as live monitoring and session discovery.
type Options struct {
	Runtime  context.Context // Cancel outstanding reloads on program exit.
	Live     bool
	LogRoots []string
	ASCII    bool
}

// FocusPane identifies which pane currently receives navigation keys.
type FocusPane int

const (
	FocusMatrix FocusPane = iota
	FocusInspector
)

// InputMode identifies modal input states in the TUI.
type InputMode int

const (
	ModeNormal InputMode = iota
	ModeSearch
	ModeHelp
)

// PayloadLoadedMsg carries an asynchronously loaded raw JSON payload.
// Seq is compared against Model.payloadSeq to discard stale responses.
type PayloadLoadedMsg struct {
	Seq               uint64
	Raw               string
	RecoveredEstimate *int
	Index             *transcript.FullIndex
	RecordID          int
	SanitizedRaw      string
	FromFull          bool
	FallbackReason    string
	DisplayTruncated  bool
	Err               error
}

// Model holds all state for the AGCI Bubble Tea application.
type Model struct {
	transcriptPath   string
	sessionName      string
	summary          *transcript.SessionSummary
	stepByRecordID   map[int]transcript.StepMetadata
	compactEstimates map[int]int

	fullPath       string
	hasFull        bool
	fullIndex      *transcript.FullIndex
	fullIndexReady bool

	grid          *matrix.Grid
	tokensPerCell int // 0 = adaptive

	cursorRow        int
	cursorCol        int
	matrixScrollRow  int
	selectedRecordID int
	cellRecordPos    int

	filterCategory transcript.Category // "" = all
	focus          FocusPane
	mode           InputMode

	searchCancel   context.CancelFunc
	searchSeq      uint64
	searchInput    string
	searchQuery    string
	searchMatches  []int // matching RecordIDs
	searchMatchPos int

	inspectorVP               viewport.Model
	inspectorHOffset          int
	inspectorLoading          bool
	inspectorErr              error
	inspectorPlainRaw         string
	inspectorCopyRaw          string
	inspectorRawLines         []string
	inspectorFromFull         bool
	inspectorFallback         string
	inspectorDisplayTruncated bool
	rawJSONMode               bool
	wordWrap                  bool
	asciiGlyphs               bool
	payloadSeq                uint64

	width     int
	height    int
	statusMsg string

	screen    ScreenMode
	opts      Options
	hasPicker bool

	// Session picker state
	sessions          []session.SessionInfo
	filteredSessions  []session.SessionInfo
	pickerCursor      int
	pickerScroll      int
	pickerSearching   bool
	pickerSearchInput string
	pickerQuery       string
	pickerWarnings    []string
	pickerErr         error

	// Live monitoring state
	liveEnabled     bool
	livePaused      bool
	followLatest    bool
	newRecordsCount int
	lastRefreshAt   time.Time
	pendingRefresh  *watcher.Config
	recovery        *compactRecovery
	watcherCancel   context.CancelFunc
	watcherCh       <-chan watcher.UpdateEvent
	watcherActive   bool
}

// NewModel initializes a Model from a parsed SessionSummary.
func NewModel(transcriptPath string, summary *transcript.SessionSummary) Model {
	return NewModelWithOptions(transcriptPath, summary, Options{})
}

// NewModelWithOptions initializes a Model with live-monitoring or discovery options.
func NewModelWithOptions(transcriptPath string, summary *transcript.SessionSummary, opts Options) Model {
	if summary == nil {
		summary = &transcript.SessionSummary{
			FilePath:         transcriptPath,
			TokensByCategory: make(map[transcript.Category]int),
		}
	}
	stepMap := make(map[int]transcript.StepMetadata, len(summary.Steps))
	for _, s := range summary.Steps {
		stepMap[s.RecordID] = s
	}

	fullPath, hasFull := transcript.ResolveCompanionFullPath(transcriptPath)
	sessionName := filepath.Base(filepath.Dir(transcriptPath))
	if sessionName == "." || sessionName == "/" {
		sessionName = filepath.Base(transcriptPath)
	}

	vp := viewport.New(40, 15)

	m := Model{
		transcriptPath:   transcriptPath,
		sessionName:      SanitizeTerminalText(sessionName),
		summary:          summary,
		stepByRecordID:   stepMap,
		fullPath:         fullPath,
		hasFull:          hasFull,
		selectedRecordID: -1,
		inspectorVP:      vp,
		width:            100,
		height:           30,
		screen:           ScreenInspector,
		opts:             opts,
		liveEnabled:      opts.Live,
		asciiGlyphs:      opts.ASCII || os.Getenv("AGCI_ASCII") == "1",
	}
	if len(summary.Steps) > 0 {
		m.selectedRecordID = summary.Steps[0].RecordID
		m.payloadSeq = 1
		m.inspectorLoading = true
	}
	m.rebuildGrid()
	return m
}

// NewPickerModel initializes the TUI on the interactive session picker screen.
func NewPickerModel(opts Options) Model {
	return Model{
		screen:      ScreenPicker,
		hasPicker:   true,
		opts:        opts,
		liveEnabled: opts.Live,
		inspectorVP: viewport.New(40, 15),
		width:       100,
		height:      30,
	}
}
