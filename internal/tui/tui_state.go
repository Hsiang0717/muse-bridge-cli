package tui

// TUI Bubble Tea message types and cohesive embedded state structs for
// tuiModel. Grouping the 80+ fields by subsystem gives each TUI feature
// explicit ownership and single-call lifecycle reset methods (e.g., on
// session switch) while preserving direct field access via embedding.

import (
	"time"

	"charm.land/bubbles/v2/viewport"

	"muse/internal/mcp"
	"muse/internal/protocol"
	"muse/internal/session"
)

type partialMsg struct {
	gen  int
	text string
}

type toolMsg struct {
	gen   int
	label string
}

type replyMsg struct {
	gen  int
	text string
	err  error
}

type cancelReplyMsg struct {
	cancelled bool
	err       error
}

type hcStatusMsg struct{ status session.HCStatus }

type fileListMsg struct {
	root  string
	files []projectFile
}

type approvalsMsg struct {
	pending []protocol.Approval
	err     error
}

type approvalDecidedMsg struct {
	id    string
	label string
	err   error
}

type tickMsg struct{}

// enterConfirmMsg fires after enterConfirmDelay to distinguish a normal
// submit Enter from a paste burst newline arriving without bracketed paste.
type enterConfirmMsg struct {
	seq int
}

// sessionMsg carries async /session results.
type sessionMsg struct {
	action  string // "list", "switch", "init"
	list    []session.Session
	current session.Session
	history []session.SyncMessage
	err     error
}

// syncMsg carries idle history sync results.
type syncMsg struct {
	sessionID string
	messages  []session.SyncMessage
	err       error
}

// tuiScrollState owns viewport auto-follow, wrapped content coordinate
// space, and mouse/keyboard text selection (tui_scroll.go, tui_select.go).
type tuiScrollState struct {
	followBottom bool
	newBelow     bool
	lastContent  string
	lastTotal    int
	contentLines []string
	sel          textSelection
}

func (s *tuiScrollState) resetScrollToBottom() {
	s.followBottom = true
	s.newBelow = false
}

// tuiComposeState owns input history, multiline draft, busy queue,
// Ctrl+R reverse search, shell mode, and completion bell (tui_features.go,
// tui_shellmode.go).
type tuiComposeState struct {
	history     []string
	histIdx     int
	queue              []string  // messages queued while busy
	stashedDraft       string    // Ctrl+S stashed draft (expanded raw text)
	stashedShell       bool      // shellMode saved alongside stashedDraft
	histSearch         bool      // Ctrl+R reverse history search active
	histQuery          string
	histMatch          int
	histSaved          string // draft saved when search started
	lastReply          string // for /export copy
	bellOnReply        bool
	shellMode          bool      // bash mode: prompt !, input is a local command
	pendingAttachments []string  // staged files for next message (@file)
	enterPending       bool      // waiting briefly to confirm Enter is not a paste newline
	enterSeq           int       // generation counter for enterConfirmMsg
	pasteBurstUntil    time.Time // active paste-burst window (treats Enter as newline)
	pasteBurstActive   bool      // true while accumulating a rapid paste burst
	pasteBurstStart    int       // cell offset where active paste burst started
}

// tuiSyncState owns session binding, multi-layer deduplication, and
// event-driven / adaptive history reconciliation (tui_dedupe.go, tui_events.go).
type tuiSyncState struct {
	sess           session.Session
	sessReady      bool
	seen           map[string]bool
	syncTick       int
	echoes         []echoEntry
	renderedFP     map[string]bool
	maxSyncSeq     int64
	pendingPartial *partialBlock
	pendingShell   []shellMsg
	syncErrShown   bool
	events         *subscribeSource
	scopedEvents   *scopedSubscribeSource // session-scoped task/agent/delta events
	syncInFlight   bool
	syncPending    bool
	syncFromEvent  bool
	syncErrCount   int
	lastSyncAt       time.Time
	lastActivityAt   time.Time
	syncFollowUpAt   time.Time
	remoteActivity   string
	remoteActivityAt time.Time
	modelLocked      bool
	modelLockInfo    string
	activeSubagents  int // task.status active_subagent_count, 0 = none/unknown
}

// resetSessionSync clears per-session deduplication, watermark, and error
// state whenever the TUI initializes or switches to a different session.
func (s *tuiSyncState) resetSessionSync(now time.Time) {
	s.seen = map[string]bool{}
	s.echoes = nil
	s.renderedFP = map[string]bool{}
	s.maxSyncSeq = 0
	s.pendingPartial = nil
	s.pendingShell = nil
	s.syncErrCount = 0
	s.syncErrShown = false
	s.syncFromEvent = false
	s.syncFollowUpAt = time.Time{}
	s.lastSyncAt = now
	s.remoteActivity = ""
	s.remoteActivityAt = time.Time{}
	s.activeSubagents = 0
}

// tuiApprovalState owns the approval picker modal (approvals.go).
type tuiApprovalState struct {
	pending          []protocol.Approval
	pickerOpen       bool
	pickerIdx        int
	pickerDetail     bool
	pickerOpenedAt   time.Time
	pickerSelectedID string
	deciding         bool
	approvalErr      string
	lastPollError    bool
}

func (s tuiApprovalState) selectedOfficialPendingIndex() int {
	if len(s.pending) == 0 {
		return -1
	}
	if s.pickerSelectedID != "" {
		for i, a := range s.pending {
			if a.ID == s.pickerSelectedID {
				return i
			}
		}
	}
	return 0
}

func (m *tuiModel) resetApprovalPickerChoice() {
	m.pickerIdx = 0
	m.pickerDetail = false
	m.pickerOpenedAt = time.Now()
}

func (m *tuiModel) selectApprovalByOffset(delta int) bool {
	if len(m.pending) <= 1 {
		return false
	}
	cur := m.selectedOfficialPendingIndex()
	next := (cur + delta + len(m.pending)) % len(m.pending)
	if next == cur {
		return false
	}
	m.pickerSelectedID = m.pending[next].ID
	m.resetApprovalPickerChoice()
	return true
}

func (s tuiApprovalState) approvalActive() bool {
	return s.pickerOpen && len(s.pending) > 0
}

// tuiOptionState owns interactive App option prompts (tui_options.go).
type tuiOptionState struct {
	activeOptions    *optionPrompt
	answeredWidgets  map[string]bool
	dismissedWidgets map[string]bool
	lastUserSeq      int64
}

func (s *tuiOptionState) resetOptions() {
	s.activeOptions = nil
	s.answeredWidgets = map[string]bool{}
	s.dismissedWidgets = map[string]bool{}
	s.lastUserSeq = 0
}

// tuiActivityState owns spinner timing, audit entries, and local-edit
// diff history (tui_activity.go, diff.go).
type tuiActivityState struct {
	busySince    time.Time
	activityTick int
	auditEntries []auditEntry
	lastDiffAt   time.Time
	diffInit     bool
	diffExpanded bool
	recentDiffs  []mcp.DiffEntry
}

func (s *tuiActivityState) recordDiffEntry(d mcp.DiffEntry) {
	s.lastDiffAt = d.At
	s.recentDiffs = append(s.recentDiffs, d)
	if len(s.recentDiffs) > 20 {
		s.recentDiffs = s.recentDiffs[len(s.recentDiffs)-20:]
	}
}

// tuiOverlayState owns menus, panels, shortcuts overlay, skills cache,
// file completion list, and Herdr status (tui_menu.go, tui_panel.go, tui_hc.go).
type tuiOverlayState struct {
	skills          []session.AgentSkill
	skillsProject   string
	skillsLoaded    bool
	knownSessions   []session.Session // cached for /session submenu
	comp            completionState
	panel           panelState // command menu/panel overlay (tui_panel.go)
	compDismissed   string     // input value when Esc closed the menu
	showShortcuts   bool
	shortcutsOffset int
	sidebarOpen     bool
	hc              session.HCStatus
	git             gitStatus
	files           []projectFile
	filesRoot       string
	filesLoading    bool
	placeholderTick int
}

type tuiModel struct {
	sender *session.GatewaySender

	composer composerBuffer
	view     viewport.Model
	lines  []string
	stream string
	tools  []string
	jobs   []tuiJob // background jobs from the persisted store (tui_jobs.go)
	jobMgr jobManagerState
	busy   bool
	width  int
	height int
	ready  bool

	notice       string // active footer toast (head of noticeQueue)
	noticeTicks  int
	noticeQueue  []toastItem // bounded FIFO ring queue behind active toast
	keybindings  keybindingsConfig
	updateBanner string // newer exe on disk (update.go); never auto-restart TUI

	gen          int // send generation, for Esc interrupt
	cancelledGen int

	// Herdr OSC 7501 status (herdr_status.go)
	herdrState string // last reported state
	herdrErr   bool   // last reply errored

	// /restart and /shutdown state (restart.go, shutdown.go)
	restartRequested  bool
	shutdownRequested bool
	restoreSession    *session.Session

	tuiScrollState
	tuiComposeState
	tuiSyncState
	tuiApprovalState
	tuiLocalApprovalState
	tuiOptionState
	tuiActivityState
	tuiOverlayState
}
