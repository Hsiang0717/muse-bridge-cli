package tui

// TUI chat on the real gateway core (Bubble Tea). Streaming partial
// replies, tool/activity lines when live events expose them, slash
// commands wired to real state, and the real approval picker:
// server-defined options, ←/→ choose, Enter send, PgUp/PgDn details,
// Esc closes without deciding, F2 reopens. No mock backend.
//
// Subsystem layout:
//   - tui_state.go:      Bubble Tea messages & embedded state structs
//   - tui_layout.go:     viewport/composer/menu geometry, markdown & refresh
//   - tui_handlers.go:   sync rendering, shell blocks, submit & typed handlers
//   - tui_keys.go:       focus-priority keyboard dispatch chain
//   - tui_slash.go:      slash command execution & /session handlers
//   - tui_view.go:       frame composition, menus, status bar, approval box
//   - tui_completion.go: slash/@ fuzzy completion & project file index
//   - tui_hc.go:         Herdr hc status detection
//   - tui_ux.go:         chrome, header, welcome card, ANSI layout helpers

import (
	"errors"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("63"))
	userStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	museStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("63"))
	toolStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	boxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("214")).Padding(0, 1)
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	// Bash-mode prompt glyph (orange, Claude Code style).
	shellPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("208"))
)

var progCell atomic.Pointer[tea.Program]

// ErrRestartRequested signals the caller to re-exec the updated muse binary
// after the Bubble Tea program exits cleanly.
var ErrRestartRequested = errors.New("restart requested")

// ErrShutdownRequested signals the caller to run a full graceful shutdown
// (daemon, hc terminal, managed jobs) after the TUI exits cleanly.
var ErrShutdownRequested = errors.New("shutdown requested")

// WireSessionHooks binds the session package's optional image-line renderer
// to the TUI half-block preview helper. Call explicitly from cmd/muse/main.go
// or TestMain so importing internal/tui has no cross-package init side effects.
func WireSessionHooks() {
	session.OnPrepareImageLines = prepareImageLines
}

func initialTUIModel(sender *session.GatewaySender) tuiModel {
	i18n.InitFromConfig(config.LoadConfig().Lang)
	cb := newComposerBuffer()
	cb.placeholder = placeholderFor(false, 0, 0, false, 0)
	cb.Focus()
	kb, kbWarnings := loadDefaultKeybindings()
	m := tuiModel{
		sender:      sender,
		composer:    cb,
		keybindings: kb,
		tuiScrollState: tuiScrollState{
			followBottom: true,
		},
		tuiSyncState: tuiSyncState{
			events:       &subscribeSource{},
			scopedEvents: newScopedSubscribeSource(),
			seen:         map[string]bool{},
			renderedFP:   map[string]bool{},
		},
	}
	if len(kbWarnings) > 0 {
		m.setNotice(i18n.Tf("kb.warn_ignored", len(kbWarnings)))
	}
	m.lines = welcomeLines(m.sess, false, m.hc)
	m.updateBanner = mcp.UpdateBannerText(config.BuildVersion, mcp.DiskVersion(config.ExeDir()))
	if st, ok := config.ConsumeRestartState(config.MuseHomeDir(), 5*time.Minute); ok {
		var restored []string
		if len(st.MultiLines) > 0 {
			restored = append(restored, st.MultiLines...)
		}
		if st.Input != "" || len(restored) > 0 {
			restored = append(restored, st.Input)
			m.composer.SetValue(strings.Join(restored, "\n"))
		}
		if st.HasSession {
			m.restoreSession = &session.Session{
				ID:       st.SessionID,
				Title:    st.SessionTitle,
				IsThread: st.SessionID != "",
			}
		}
		if st.Input != "" || len(st.MultiLines) > 0 {
			m.setNotice(i18n.T("已重啟，草稿已還原"))
		} else {
			m.setNotice(i18n.T("已重啟至最新版本"))
		}
	}
	return m
}

func (m tuiModel) Init() tea.Cmd {
	sessCmd := initSessionCmd(m.sender)
	if m.restoreSession != nil {
		sessCmd = switchSessionCmd(m.sender, *m.restoreSession)
	}
	return tea.Batch(fetchApprovalsCmd(m.sender), fetchLocalApprovalsCmd(), tickCmd(), startEventsCmd(m),
		sessCmd, hcStatusCmd(), gitStatusCmd(config.CurrentProject()), jobsCmd())
}

func hcStatusCmd() tea.Cmd {
	return func() tea.Msg { return hcStatusMsg{status: session.DetectHCStatus()} }
}

func fileListCmd(root string) tea.Cmd {
	return func() tea.Msg {
		return fileListMsg{root: root, files: listProjectFiles(root, 5000)}
	}
}

// hasDraft reports whether the composer contains more than one line or any
// folded paste chip.
// initSessionCmd resolves the project's own session (creating it on
// first use) and loads its recent history, so project work stays out
// of the main chat by default.
func initSessionCmd(s *session.GatewaySender) tea.Cmd {
	return func() tea.Msg {
		sess, err := s.ResolveProjectSession()
		if err != nil {
			return sessionMsg{action: "init", err: err}
		}
		msgs, err := s.HistoryMessages(sess.ID, 60)
		return sessionMsg{action: "init", current: sess, history: msgs, err: err}
	}
}

func switchSessionCmd(s *session.GatewaySender, sess session.Session) tea.Cmd {
	return func() tea.Msg {
		// Title on record so a stale id can be recreated by name;
		// HistoryMessages recovers + retries on 404, and the
		// old->live remap keeps later send/sync on the new id.
		s.RegisterSessionBinding(sess, nil)
		msgs, err := s.HistoryMessages(sess.ID, 60)
		return sessionMsg{action: "switch", current: sess, history: msgs, err: err}
	}
}

func syncCmd(s *session.GatewaySender, sessionID string) tea.Cmd {
	return func() tea.Msg {
		msgs, err := s.HistoryMessages(sessionID, 30)
		return syncMsg{sessionID: sessionID, messages: msgs, err: err}
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// fetchApprovalsCmd pulls approvals once (startup / after a
// decision). Steady-state updates arrive as approvals.* events.
func fetchApprovalsCmd(s *session.GatewaySender) tea.Cmd {
	return func() tea.Msg {
		pending, err := s.Approvals()
		return approvalsMsg{pending: pending, err: err}
	}
}

// update is the TUI message router; Update (herdr_status.go) wraps
// it to report OSC 7501 Herdr status transitions.
func (m tuiModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, 20), max(msg.Height, 8)
		if !m.ready {
			m.view = viewport.New(viewport.WithWidth(max(m.width-scrollbarCols, 10)), viewport.WithHeight(max(m.height-5, 3)))
			m.ready = true
		}
		m.layout()
		m.refresh()
		return m, nil
	case hcStatusMsg:
		m.hc = msg.status
		m.refreshWelcomeHC()
		m.refresh()
		return m, nil
	case gitStatusMsg:
		if msg.status.root == config.CurrentProject() {
			m.git = msg.status
		}
		return m, nil
	case fileListMsg:
		m.filesLoading = false
		if msg.root == config.CurrentProject() {
			m.files, m.filesRoot = msg.files, msg.root
			m.refreshCompletion()
			m.refresh()
		}
		return m, nil
	case tickMsg:
		return m, m.handleTickMsg()
	case jobsMsg:
		m.applyJobsMsg(msg)
		return m, nil
	case jobKilledMsg:
		return m, m.handleJobKilledMsg(msg)
	case jobClearedMsg:
		return m, m.handleJobClearedMsg(msg)
	case activityTickMsg:
		m.activityTick++
		if m.busy {
			return m, activityTickCmd()
		}
		return m, nil
	case auditMsg:
		m.handleAuditMsg(msg)
		return m, nil
	case sessionMsg:
		return m, m.handleSessionMsg(msg)
	case eventWakeMsg:
		return m.handleEventWakeMsg(msg)
	case syncMsg:
		return m, m.handleSyncMsg(msg)
	case approvalsMsg:
		m.handleApprovalsMsg(msg)
		return m, nil
	case localApprovalsMsg:
		m.handleLocalApprovalsMsg(msg)
		return m, nil
	case localApprovalDecidedMsg:
		m.handleLocalApprovalDecidedMsg(msg)
		return m, fetchLocalApprovalsCmd()
	case localPolicyLoadedMsg:
		m.handleLocalPolicyLoadedMsg(msg)
		return m, nil
	case localPolicySavedMsg:
		m.handleLocalPolicySavedMsg(msg)
		return m, fetchLocalApprovalsCmd()
	case localApprovalModeMsg:
		if msg.err != nil {
			m.setNotice(i18n.T("授權模式更新失敗: ") + msg.err.Error())
		} else {
			m.localPending = msg.state.Pending
			m.localGrants = msg.state.Grants
			m.localPolicyStatus = msg.state.PolicyStatus
			m.localProfile = msg.state.Profile
			m.localLocked = msg.state.Locked
			m.localPausedUntil = msg.state.PausedUntil
			if msg.notice != "" {
				m.setNotice(msg.notice)
			}
		}
		m.layout()
		m.refresh()
		return m, nil
	case approvalDecidedMsg:
		m.deciding = false
		if msg.err != nil {
			m.lines = append(m.lines, toolStyle.Render(i18n.T("核准送出失敗: ")+msg.err.Error()))
		} else {
			if msg.id != "" {
				removedIdx := -1
				for i, a := range m.pending {
					if a.ID == msg.id {
						removedIdx = i
						m.pending = append(m.pending[:i], m.pending[i+1:]...)
						break
					}
				}
				if removedIdx >= 0 && m.pickerSelectedID == msg.id {
					if len(m.pending) == 0 {
						m.pickerSelectedID = ""
						m.pickerOpen = false
						m.resetApprovalPickerChoice()
					} else {
						nextIdx := removedIdx
						if nextIdx >= len(m.pending) {
							nextIdx = len(m.pending) - 1
						}
						m.pickerSelectedID = m.pending[nextIdx].ID
						m.resetApprovalPickerChoice()
						m.pickerOpen = true
					}
				}
			}
			m.lines = append(m.lines, toolStyle.Render(i18n.T("已送出核准決定: ")+msg.label))
		}
		m.layout()
		m.refresh()
		return m, fetchApprovalsCmd(m.sender)
	case partialMsg:
		if msg.gen == m.gen && msg.gen > m.cancelledGen {
			m.stream = session.SanitizeStreamingText(msg.text)
			m.refresh()
		}
		return m, nil
	case toolMsg:
		if msg.gen == m.gen && msg.gen > m.cancelledGen {
			m.tools = append(m.tools, session.SanitizeDisplayText(msg.label))
			m.refresh()
		}
		return m, nil
	case replyMsg:
		return m, m.handleReplyMsg(msg)
	case cancelReplyMsg:
		switch {
		case msg.err != nil:
			m.setNotice(i18n.T("已中斷本機顯示（雲端中斷請求失敗）"))
		case msg.cancelled:
			m.setNotice(i18n.T("已中斷雲端生成"))
		default:
			m.setNotice(i18n.T("已中斷本機顯示（雲端無進行中回合）"))
		}
		m.refresh()
		return m, nil
	case shellMsg:
		if m.busy {
			// Do not interleave into the streaming reply block
			// (refresh renders stream after lines); append as its
			// own block once the reply lands.
			m.pendingShell = append(m.pendingShell, msg)
			return m, nil
		}
		m.appendShellBlock(msg)
		m.refresh()
		return m, nil
	case editorMsg:
		if msg.err != nil {
			m.lines = append(m.lines, toolStyle.Render(i18n.T("編輯器失敗: ")+msg.err.Error()))
		} else {
			m.composer.SetValue(msg.text)
			m.enqueueNotice(i18n.T("已從編輯器載入草稿"), 6)
		}
		m.layout()
		m.refresh()
		return m, m.refreshCompletion()
	case enterConfirmMsg:
		if !m.enterPending || msg.seq != m.enterSeq {
			return m, nil
		}
		m.enterPending = false
		return m, m.handleSubmitEnter()
	case tea.PasteMsg:
		if m.approvalActive() || m.editor.open || m.jobMgr.open || m.panel.Open || m.showShortcuts || m.histSearch {
			return m, nil
		}
		_, cmd := m.handlePaste(msg)
		return m, cmd
	case tea.MouseMsg:
		return m, m.handleMouse(msg)
	case tea.KeyPressMsg:
		return m.handleKeyMsg(msg)
	}
	return m, nil
}

func cancelChatCmd(s *session.GatewaySender, sessionID string) tea.Cmd {
	if s == nil {
		return nil
	}
	return func() tea.Msg {
		cancelled, err := s.CancelChat(sessionID)
		return cancelReplyMsg{cancelled: cancelled, err: err}
	}
}

// Run launches the interactive Bubble Tea TUI using the provided sender.
// Returns ErrRestartRequested if the user invoked /restart.
func Run(sender *session.GatewaySender) error {
	if session.OnPrepareImageLines == nil {
		WireSessionHooks()
	}
	model := initialTUIModel(sender)
	p := tea.NewProgram(model)
	// The model is copied by Bubble Tea; hand it the program pointer
	// through a shared cell set before Run.
	progCell.Store(p)
	finalModel, err := p.Run()
	if err != nil {
		return err
	}
	if fm, ok := finalModel.(tuiModel); ok && fm.restartRequested {
		return ErrRestartRequested
	}
	if fm, ok := finalModel.(tuiModel); ok && fm.shutdownRequested {
		return ErrShutdownRequested
	}
	return nil
}
