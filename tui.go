package main

// TUI chat on the real gateway core (Bubble Tea). Streaming partial
// replies, tool/activity lines when live events expose them, slash
// commands wired to real state, and the real approval picker:
// server-defined options, ←/→ choose, Enter send, PgUp/PgDn details,
// Esc closes without deciding, F2 reopens. No mock backend.

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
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
type hcStatusMsg struct{ status hcStatus }
type fileListMsg struct {
	root  string
	files []projectFile
}
type approvalsMsg struct {
	pending []approval
	err     error
}
type approvalDecidedMsg struct {
	label string
	err   error
}
type tickMsg struct{}

// sessionMsg carries async /session results.
type sessionMsg struct {
	action  string // "list", "switch", "init"
	list    []session
	current session
	history []syncMessage
	err     error
}

// syncMsg carries idle history sync results.
type syncMsg struct {
	sessionID string
	messages  []syncMessage
	err       error
}

type tuiModel struct {
	sender *gatewaySender

	input  textinput.Model
	view   viewport.Model
	lines  []string
	stream string
	tools  []string
	busy   bool
	width  int
	// scroll state: followBottom sticks to bottom on new content;
	// newBelow shows the ↓ indicator while scrolled up.
	followBottom bool
	newBelow     bool
	lastContent  string
	lastTotal    int
	// contentLines is the rendered conversation split into lines,
	// the coordinate space for mouse text selection.
	contentLines []string
	sel          textSelection
	notice       string // transient footer notice (e.g. 已複製)
	noticeTicks  int
	updateBanner string // newer exe on disk (update.go); never auto-restart TUI
	height       int
	ready        bool

	history []string
	histIdx int

	// mainstream-CLI compose features (tui_features.go)
	queue       []string // messages queued while busy
	multiLines  []string // committed lines of a multiline draft
	histSearch  bool     // Ctrl+R reverse history search active
	histQuery   string
	histMatch   int
	histSaved   string // draft saved when search started
	lastReply   string // for /copy
	bellOnReply bool
	shellMode   bool // bash mode: prompt !, input is a local command

	// Agent Skills discovered for the current project (skills.go)
	skills        []agentSkill
	skillsProject string
	skillsLoaded  bool

	knownSessions []session // cached for /session submenu

	// completion menu + shortcut overlay + visible status
	comp            completionState
	panel           panelState // command menu/panel overlay (tui_panel.go)
	compDismissed   string     // input value when Esc closed the menu
	showShortcuts   bool
	shortcutsOffset int
	hc              hcStatus
	files           []projectFile
	filesRoot       string
	filesLoading    bool
	placeholderTick int
	gen             int // send generation, for Esc interrupt
	cancelledGen    int

	// current session (side chat); ID "" = main chat
	sess      session
	sessReady bool
	seen      map[string]bool
	syncTick  int
	// Dedupe state (tui_dedupe.go): own-send/own-reply echoes,
	// content fingerprints of rendered sync messages, sync seq
	// watermark, interrupted partial block, deferred shell output.
	echoes         []echoEntry
	renderedFP     map[string]bool
	maxSyncSeq     int64
	pendingPartial *partialBlock
	pendingShell   []shellMsg
	syncErrShown   bool
	// event-driven sync + state-aware adaptive reconcile (tui_events.go):
	// subscribe wake-ups are the fast path; adaptive safety-net sync
	// catches missed events, transient errors, and DB-commit races.
	events         *subscribeSource
	syncInFlight   bool
	syncPending    bool
	syncFromEvent  bool
	syncErrCount   int
	lastSyncAt     time.Time
	lastActivityAt time.Time
	syncFollowUpAt time.Time

	// approval picker state
	pending       []approval
	pickerOpen    bool
	pickerIdx     int
	pickerDetail  bool
	deciding      bool
	approvalErr   string
	lastPollError bool

	// Herdr OSC 7501 status (herdr_status.go)
	herdrState string // last reported state
	herdrErr   bool   // last reply errored

	// interactive choice options (tui_options.go): latest
	// unanswered App option prompt, plus answered/dismissed
	// widget IDs so a prompt can never be sent twice.
	activeOptions    *optionPrompt
	answeredWidgets  map[string]bool
	dismissedWidgets map[string]bool
	lastUserSeq      int64

	// live activity display (tui_activity.go)
	busySince    time.Time
	activityTick int
	auditEntries []auditEntry
	// local-edit diff feed (diff.go): newest diff already shown;
	// diffInit=false until first audit read so old diffs from
	// before this TUI started are not replayed.
	lastDiffAt   time.Time
	diffInit     bool
	diffExpanded bool
	recentDiffs  []diffEntry

	// /restart state (restart.go)
	restartRequested bool
	restoreSession   *session
}

func initialTUIModel(sender *gatewaySender) tuiModel {
	ti := textinput.New()
	ti.Prompt = ""
	ti.Placeholder = placeholderFor(false, 0, false, 0)
	ti.Focus()
	ti.CharLimit = 8000
	m := tuiModel{
		sender:       sender,
		events:       &subscribeSource{},
		input:        ti,
		seen:         map[string]bool{},
		renderedFP:   map[string]bool{},
		followBottom: true,
	}
	m.lines = welcomeLines(m.sess, false, m.hc)
	m.updateBanner = updateBannerText(buildVersion, diskVersion(exeDir()))
	if st, ok := consumeRestartState(exeDir(), 5*time.Minute); ok {
		if st.Input != "" {
			m.input.SetValue(st.Input)
			m.input.CursorEnd()
		}
		if len(st.MultiLines) > 0 {
			m.multiLines = st.MultiLines
		}
		if st.HasSession {
			m.restoreSession = &session{
				ID:       st.SessionID,
				Title:    st.SessionTitle,
				IsThread: st.SessionID != "",
			}
		}
		if st.Input != "" || len(st.MultiLines) > 0 {
			m.setNotice("已重啟，草稿已還原")
		} else {
			m.setNotice("已重啟至最新版本")
		}
	}
	return m
}

func (m tuiModel) Init() tea.Cmd {
	sessCmd := initSessionCmd(m.sender)
	if m.restoreSession != nil {
		sessCmd = switchSessionCmd(m.sender, *m.restoreSession)
	}
	return tea.Batch(textinput.Blink, fetchApprovalsCmd(m.sender), tickCmd(), startEventsCmd(m),
		sessCmd, hcStatusCmd())
}

func hcStatusCmd() tea.Cmd {
	return func() tea.Msg { return hcStatusMsg{status: detectHCStatus()} }
}

func fileListCmd(root string) tea.Cmd {
	return func() tea.Msg {
		return fileListMsg{root: root, files: listProjectFiles(root, 5000)}
	}
}

// draftVisibleLines caps how many committed multiline-draft lines
// show above the input; the rest collapse into a count line.
const draftVisibleLines = 3

// hasDraft reports whether committed multiline-draft lines have
// any visible content. An accidental Ctrl+J on an empty input must
// not reserve a blank draft row above the input.
func (m *tuiModel) hasDraft() bool {
	for _, l := range m.multiLines {
		if strings.TrimSpace(l) != "" {
			return true
		}
	}
	return false
}

func (m *tuiModel) draftRowCount() int {
	if !m.hasDraft() {
		return 0
	}
	return min(len(m.multiLines), draftVisibleLines)
}

// bannerRows is 1 while the update banner shows, else 0.
func (m *tuiModel) bannerRows() int {
	if m.updateBanner != "" {
		return 1
	}
	return 0
}

// bodyTop is the first conversation row: header 2 + banner?.
func (m *tuiModel) bodyTop() int { return 2 + m.bannerRows() }

// checkUpdateBanner re-reads muse-version.txt; a newer on-disk exe
// shows a banner row. The TUI is never restarted without consent.
func (m *tuiModel) checkUpdateBanner() {
	banner := updateBannerText(buildVersion, diskVersion(exeDir()))
	if banner != m.updateBanner {
		m.updateBanner = banner
		m.layout()
	}
}

// layout sizes the viewport around header, completion menu, draft
// lines, input, and footer so the total height always equals the
// terminal height, even on very short terminals.
func (m *tuiModel) layout() {
	if !m.ready {
		return
	}
	menu := 0
	if m.comp.Open {
		menu = m.compVisibleCount() + 1 // items + hint line
	}
	// header 2 + banner? + divider + input + footer = 5+banner,
	// plus menu + draft.
	h := m.height - 5 - m.bannerRows() - menu - m.optionMenuRows() - m.draftRowCount()
	if h < 1 {
		h = 1
	}
	m.view.Width = max(m.width-scrollbarCols, 10)
	m.view.Height = h
	m.input.Width = max(m.width-4, 10)
}

func (m *tuiModel) compVisibleCount() int {
	n := len(m.comp.Items)
	if n == 0 {
		n = 1 // "no matches / loading" line
	}
	if n > 8 {
		n = 8
	}
	// Keep at least one viewport line: header/footer/input take 5
	// (+banner), the menu hint takes 1, draft lines take their rows.
	if maxMenu := m.height - 5 - m.bannerRows() - m.optionMenuRows() - m.draftRowCount() - 1 - 1; n > maxMenu {
		n = max(maxMenu, 1)
	}
	return n
}

// renderMarkdown renders assistant markdown wrapped to the
// viewport width (glamour defaults to 80, which truncates on
// narrow terminals and wastes wide ones).
func (m *tuiModel) renderMarkdown(text string) string {
	width := m.view.Width
	if width <= 0 {
		width = max(m.width-scrollbarCols, 20)
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStylePath(glamourStyle),
		glamour.WithWordWrap(max(width-2, 20)),
	)
	if err != nil {
		return text
	}
	out, err := r.Render(text)
	if err != nil {
		return text
	}
	return strings.TrimRight(out, "\n")
}

func (m *tuiModel) updatePlaceholder() {
	ph := placeholderFor(m.busy, len(m.pending), m.sessReady, m.placeholderTick)
	if m.shellMode {
		ph = "輸入本機指令，Enter 執行 · Esc 離開本機指令模式"
	}
	ph = strings.Split(ph, "\n")[0]
	if m.width > 0 {
		ph = truncateLine(ph, max(m.width-4, 10))
	}
	m.input.Placeholder = ph
}

// refreshCompletion recomputes the menu from the current input.
// Returns a command when the project file list needs loading.
func (m *tuiModel) refreshCompletion() tea.Cmd {
	if m.shellMode || m.showShortcuts || m.panel.Open || (m.pickerOpen && len(m.pending) > 0) {
		m.comp = completionState{}
		m.layout()
		return nil
	}
	value := m.input.Value()
	if value == m.compDismissed {
		m.comp = completionState{}
		m.layout()
		return nil
	}
	m.compDismissed = ""
	prevKind, prevQuery, prevIdx := m.comp.Kind, m.comp.Query, m.comp.Idx
	m.ensureSkills()
	projects, currentProj := listProjects()
	st := detectCompletionCtx(value, m.input.Position(), m.files, m.skills, menuContext{
		projects: projects, currentProj: currentProj,
		sessions: m.knownSessions, currentSess: m.sess.ID,
		bellOn: m.bellOnReply,
	})
	if st.Open && st.Kind == prevKind && st.Query == prevQuery && prevIdx < len(st.Items) {
		st.Idx = prevIdx
	}
	m.comp = st
	m.layout()
	if st.Open && st.Kind == compFile && m.filesRoot != currentProject() && !m.filesLoading {
		m.filesLoading = true
		return fileListCmd(currentProject())
	}
	return nil
}

// applySelectedCompletion inserts the selected menu item.
func (m *tuiModel) applySelectedCompletion() {
	if !m.comp.Open || len(m.comp.Items) == 0 {
		return
	}
	item := m.comp.Items[m.comp.Idx]
	value, cursor := applyCompletion(m.input.Value(), m.comp, item)
	m.input.SetValue(value)
	m.input.SetCursor(cursor)
	m.compDismissed = ""
	m.refreshCompletion()
}

// refreshWelcomeHC updates the welcome block's hc line in place
// once detection finishes, so the startup block is not stale.
func (m *tuiModel) refreshWelcomeHC() {
	for i := 0; i < len(m.lines) && i < 12; i++ {
		if strings.Contains(m.lines[i], "Herdr/hc:") {
			m.lines[i] = welcomeHCLine(m.hc)
			return
		}
	}
}

// initSessionCmd resolves the project's own session (creating it on
// first use) and loads its recent history, so project work stays out
// of the main chat by default.
func initSessionCmd(s *gatewaySender) tea.Cmd {
	return func() tea.Msg {
		sess, err := s.resolveProjectSession()
		if err != nil {
			return sessionMsg{action: "init", err: err}
		}
		msgs, err := s.HistoryMessages(sess.ID, 60)
		return sessionMsg{action: "init", current: sess, history: msgs, err: err}
	}
}

func switchSessionCmd(s *gatewaySender, sess session) tea.Cmd {
	return func() tea.Msg {
		// Title on record so a stale id can be recreated by name;
		// HistoryMessages recovers + retries on 404, and the
		// old->live remap keeps later send/sync on the new id.
		s.registerSessionBinding(sess, nil)
		msgs, err := s.HistoryMessages(sess.ID, 60)
		return sessionMsg{action: "switch", current: sess, history: msgs, err: err}
	}
}

func syncCmd(s *gatewaySender, sessionID string) tea.Cmd {
	return func() tea.Msg {
		msgs, err := s.HistoryMessages(sessionID, 30)
		return syncMsg{sessionID: sessionID, messages: msgs, err: err}
	}
}

// renderSync appends unseen synced messages exactly once. Layers:
// message_id (dedupeSync), interrupted-partial replacement, own
// send/reply echo consumption by normalized content, and a content
// fingerprint + seq watermark for unstable IDs. A genuinely new
// message (higher seq) with identical text still renders.
func (m *tuiModel) renderSync(msgs []syncMessage) int {
	if m.renderedFP == nil {
		m.renderedFP = map[string]bool{}
	}
	added := 0
	for _, msg := range dedupeSync(msgs, m.seen) {
		// Prompt state first: even when dedupe below skips
		// rendering (own-reply echo), the widget payload that
		// makes the prompt interactive only arrives here.
		m.noteSyncMessageForOptions(msg)
		fp := contentFingerprint(msg.Role, msg.Text)
		if m.replacePartial(msg) {
			m.renderedFP[fp] = true
			m.maxSyncSeq = max(m.maxSyncSeq, msg.Seq)
			added++
			continue
		}
		if m.consumeEcho(msg.Role, msg.Text) {
			m.renderedFP[fp] = true
			m.maxSyncSeq = max(m.maxSyncSeq, msg.Seq)
			continue
		}
		if m.renderedFP[fp] && msg.Seq <= m.maxSyncSeq {
			continue
		}
		m.renderedFP[fp] = true
		m.maxSyncSeq = max(m.maxSyncSeq, msg.Seq)
		label := "Muse"
		style := museStyle
		// Central sanitizer for every synced message, either
		// role: internal markers never render raw.
		text, info := sanitizeDisplay(msg.Text, msg.Widgets)
		var headerLine string
		if msg.Role == "user" {
			suffix := ""
			if info.viaHC || wasSentViaHC(text) {
				suffix += "（hc）"
			}
			if msg.Source != "" {
				suffix += "（" + sanitizeDisplayText(msg.Source) + "）"
			}
			headerLine = renderUserHeader(suffix)
			if info.agentsFiles > 0 {
				// One-line stand-in; never render the block itself.
				indicator := agentsLoadedIndicator(info.agentsFiles)
				if text == "" {
					text = indicator
				} else {
					text = indicator + "\n" + text
				}
			}
		} else {
			if msg.Source != "" {
				label += "（" + sanitizeDisplayText(msg.Source) + "）"
			}
			if msg.Role == "assistant" {
				headerLine = museStyle.Render("✦ " + label)
			} else {
				headerLine = style.Render(label)
			}
		}
		if msg.Role == "assistant" && text != "" {
			text = m.renderMarkdown(text)
		}
		m.lines = append(m.lines, headerLine)
		if text != "" {
			m.lines = append(m.lines, text)
		}
		for _, w := range msg.Widgets {
			m.lines = append(m.lines, statusStyle.Render(widgetSummary(w)))
		}
		m.lines = append(m.lines, "")
		added++
	}
	return added
}

// appendShellBlock appends one !shell result as its own block at
// the end of the conversation. Output is sanitized (CR stripped,
// tabs expanded) so it cannot break line-width accounting.
func (m *tuiModel) appendShellBlock(msg shellMsg) {
	m.lines = append(m.lines, renderShellHeader(msg.cmd))
	if out := sanitizeBlockText(msg.out); out != "" {
		m.lines = append(m.lines, out)
	}
	if msg.err != nil {
		m.lines = append(m.lines, errorStyle.Render("exit: "+msg.err.Error()))
	}
	m.lines = append(m.lines, "")
}

// sanitizeBlockText strips CR and expands tabs to spaces. A raw tab
// is counted as width 0 by lipgloss but expanded by the terminal,
// which wraps the line and corrupts the Bubble Tea frame (stale
// placeholder/header lines left on screen).
func sanitizeBlockText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return expandTabs(s)
}

func expandTabs(s string) string {
	if !strings.Contains(s, "\t") {
		return s
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		switch r {
		case '\t':
			n := 4 - col%4
			b.WriteString(strings.Repeat(" ", n))
			col += n
		case '\n':
			b.WriteRune(r)
			col = 0
		default:
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}

func tickCmd() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// fetchApprovalsCmd pulls approvals once (startup / after a
// decision). Steady-state updates arrive as approvals.* events.
func fetchApprovalsCmd(s *gatewaySender) tea.Cmd {
	return func() tea.Msg {
		pending, err := s.Approvals()
		return approvalsMsg{pending: pending, err: err}
	}
}

func attachInfo(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return "attach failed: " + err.Error()
	}
	if f, err := os.Open(path); err == nil {
		defer f.Close()
		if cfg, format, err := image.DecodeConfig(f); err == nil {
			return fmt.Sprintf("attached image: %s (%s %dx%d, %d bytes)",
				filepath.Base(path), format, cfg.Width, cfg.Height, info.Size())
		}
	}
	return fmt.Sprintf("attached: %s (%d bytes)", filepath.Base(path), info.Size())
}

// expandMentions notes @path attachments. Bytes are not uploaded yet;
// the path is included in the message so Muse can read it via file MCP.
// @"path with spaces" is supported for completed paths with spaces.
func expandMentions(text string) []string {
	var notes []string
	rest := text
	for {
		i := strings.Index(rest, "@\"")
		if i < 0 {
			break
		}
		rest = rest[i+2:]
		j := strings.Index(rest, "\"")
		if j < 0 {
			break
		}
		if path := rest[:j]; path != "" {
			notes = append(notes, attachInfo(path))
		}
		rest = rest[j+1:]
	}
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, "@") && len(field) > 1 && !strings.HasPrefix(field, "@\"") {
			notes = append(notes, attachInfo(strings.Trim(field[1:], "，。、；：")))
		}
	}
	return notes
}

// submitText sends one message to Muse (shared by Enter and the
// busy queue drain). Caller guarantees not busy.
func (m *tuiModel) submitText(text string) tea.Cmd {
	return m.submitTextDisplay(text, text)
}

// submitTextDisplay sends sendText but shows display in the
// conversation (skill invocations: show /name args, send the body).
func (m *tuiModel) submitTextDisplay(display, text string) tea.Cmd {
	// Sending a real message answers any pending option prompt.
	m.expireActiveOptions()
	display = sanitizeDisplayText(display)
	notes := expandMentions(display)
	m.followBottom = true
	m.newBelow = false
	m.lines = append(m.lines, renderUserHeader(""), display)
	for _, n := range notes {
		m.lines = append(m.lines, toolStyle.Render("  📎 "+n))
	}
	m.lines = append(m.lines, "")
	m.busy = true
	m.busySince = time.Now()
	m.lastActivityAt = m.busySince
	m.herdrErr = false
	m.gen++
	gen := m.gen
	m.stream = ""
	m.tools = nil
	m.updatePlaceholder()
	m.refresh()
	prog := progCell.Load()
	sender := m.sender
	sessionID := m.sess.ID
	m.rememberEcho("user", text)
	full := outgoingMessage(text, false)
	go func() {
		reply, err := sender.SendStreamIn(sessionID, full,
			func(partial string) {
				if prog != nil {
					prog.Send(partialMsg{gen: gen, text: partial})
				}
			},
			func(label string) {
				if prog != nil {
					prog.Send(toolMsg{gen: gen, label: label})
				}
			})
		if prog != nil {
			prog.Send(replyMsg{gen: gen, text: reply, err: err})
		}
	}()
	return activityTickCmd()
}

func (m *tuiModel) slash(text string) tea.Cmd {
	m.followBottom = true
	m.newBelow = false
	parts := strings.Fields(text)
	switch parts[0] {
	case "/help":
		lines := []string{"指令（輸入 / 開選單，↑↓ 選擇，Tab 填入，Enter 確認）:", ""}
		for _, c := range allSlashCommands(m.skills) {
			label := "/" + c.Name
			if c.Args != "" {
				label += " " + c.Args
			}
			lines = append(lines, "  "+label+"  —  "+c.Desc)
		}
		lines = append(lines, "")
		lines = append(lines, shortcutLines()...)
		m.openPanel("/help 指令與快捷鍵", lines, nil, 0)
	case "/project":
		if len(parts) < 2 {
			// Switching is a menu, not chat text.
			return m.openArgMenu("/project ", "沒有專案可切換（/project <路徑> 加入）")
		}
		path, err := setProject(strings.Join(parts[1:], " "))
		if err != nil {
			m.setNotice("切換專案失敗: " + err.Error())
		} else {
			m.files, m.filesRoot = nil, ""
			m.setNotice("已切換專案: " + path + "（file MCP 根目錄已跟隨）")
			m.refresh()
			return tea.Batch(initSessionCmd(m.sender), hcStatusCmd())
		}
	case "/session":
		return m.sessionSlash(parts)
	case "/clear":
		m.clearSelection()
		m.pendingPartial = nil
		m.lines = welcomeLines(m.sess, m.sessReady, m.hc)
		m.setNotice("已清除畫面")
	case "/status":
		projects, current := listProjects()
		m.openPanel("/status 狀態", []string{
			fmt.Sprintf("專案: %s（%s，共 %d 個）", projectDisplayName(current), current, len(projects)),
			"Session: " + m.sess.label(),
			fileMCPStatusText(true),
			"Herdr/" + m.hc.text(true),
			fmt.Sprintf("待核准: %d · 其他 agent: hc send muse \"...\"", len(m.pending)),
		}, nil, 0)
	case "/attach":
		if len(parts) < 2 {
			return m.openArgMenu("/attach ", "專案裡沒有可附加的檔案")
		}
		m.setNotice(attachInfo(parts[1]) + "（路徑會隨訊息送出）")
	case "/history":
		if len(m.history) == 0 {
			m.setNotice("還沒有輸入歷史")
			break
		}
		items := make([]panelItem, len(m.history))
		for i, h := range m.history {
			items[i] = panelItem{Label: firstLine(h), Insert: h}
		}
		m.openPanel("/history 輸入歷史（Enter 填入）", nil, items, len(items)-1)
	case "/search":
		if len(parts) < 2 {
			m.input.SetValue("/search ")
			m.input.CursorEnd()
			m.setNotice("輸入關鍵字後 Enter 搜尋目前畫面")
			break
		}
		kw := strings.Join(parts[1:], " ")
		var items []panelItem
		for _, l := range m.lines {
			clean := sanitizeDisplayText(stripANSI(l))
			if strings.Contains(clean, kw) {
				items = append(items, panelItem{Label: clean})
			}
		}
		if len(items) == 0 {
			m.setNotice("找不到: " + sanitizeDisplayText(kw))
		} else {
			m.openPanel("/search "+sanitizeDisplayText(kw), nil, items, 0)
		}
	case "/export":
		arg := strings.TrimSpace(strings.TrimPrefix(text, "/export"))
		path, err := exportTranscript(m.lines, currentProject(), m.sess.label(), arg)
		if err != nil {
			m.setNotice("匯出失敗: " + err.Error())
		} else {
			m.setNotice("已匯出對話: " + path)
		}
	case "/copy":
		if m.lastReply == "" {
			m.setNotice("還沒有可複製的回覆")
		} else if err := clipboardWrite(sanitizeDisplayText(m.lastReply)); err != nil {
			m.setNotice("複製失敗: " + err.Error())
		} else {
			m.setNotice("已複製上一則回覆到剪貼簿")
		}
	case "/theme":
		if len(parts) < 2 {
			return m.openArgMenu("/theme ", "主題選單無法開啟")
		}
		if applyTheme(parts[1]) {
			m.setNotice("主題: " + parts[1] + "（已套用）")
		} else {
			m.setNotice(themeUsageText())
		}
	case "/diff":
		arg := ""
		if len(parts) >= 2 {
			arg = strings.ToLower(parts[1])
		}
		switch arg {
		case "expand", "on":
			m.diffExpanded = true
			m.setNotice("Diff 顯示: 自動展開（新修改生效）")
		case "collapse", "off":
			m.diffExpanded = false
			m.setNotice("Diff 顯示: 預設摺疊（用 /diff 檢視細節）")
		case "":
			if len(m.recentDiffs) == 0 {
				m.setNotice("還沒有檔案修改紀錄")
			} else {
				var panelLines []string
				for i := len(m.recentDiffs) - 1; i >= 0; i-- {
					d := m.recentDiffs[i]
					add, del := diffStats(d.Lines)
					header := toolStyle.Render("⚙ " + sanitizeDisplayText(d.Path))
					if add > 0 || del > 0 {
						header += "  " + successStyle.Render(fmt.Sprintf("+%d", add)) + " " + errorStyle.Render(fmt.Sprintf("-%d", del))
					}
					if !d.At.IsZero() {
						header += subtleStyle.Render("  " + d.At.Local().Format("15:04:05"))
					}
					panelLines = append(panelLines, header)
					panelLines = append(panelLines, formatDiffBodyLines(d)...)
					panelLines = append(panelLines, "")
				}
				m.openPanel("/diff 近期修改", panelLines, nil, 0)
			}
		default:
			m.setNotice("用法: /diff [expand|collapse]")
		}
	case "/bell":
		if len(parts) < 2 {
			return m.openArgMenu("/bell ", "鈴聲選單無法開啟")
		}
		switch parts[1] {
		case "on":
			m.bellOnReply = true
		case "off":
			m.bellOnReply = false
		default:
			m.setNotice("用法: /bell [on|off]")
			m.refresh()
			return nil
		}
		state := "關"
		if m.bellOnReply {
			state = "開"
		}
		m.setNotice("回覆完成鈴聲: " + state)
	case "/agents":
		home, _ := os.UserHomeDir()
		switch {
		case len(parts) > 1 && parts[1] == "reload":
			clearAgentsInjected(m.sess.ID)
			m.setNotice("AGENTS.md 將在下一則訊息重新注入")
		case len(parts) > 1 && parts[1] == "view":
			m.openPanel("/agents 常駐指令", agentsStatusLines(currentProject(), home), nil, 0)
		case len(parts) > 1:
			m.setNotice("用法: /agents [view|reload]")
		default:
			return m.openArgMenu("/agents ", "常駐指令選單無法開啟")
		}
	case "/skills":
		m.reloadSkills()
		if len(parts) > 1 {
			if sk, ok := findSkill(m.skills, parts[1]); ok {
				return m.invokeSkill(sk, strings.Join(parts[2:], " "))
			}
			m.setNotice("找不到 skill: " + parts[1] + "（/skills 看清單）")
			break
		}
		if len(m.skills) == 0 {
			home, _ := os.UserHomeDir()
			lines := []string{"沒有找到 Agent Skills。放置位置（任一即可）:", ""}
			for _, r := range skillRoots(currentProject(), home) {
				lines = append(lines, "  "+filepath.Join(r.Dir, "<名稱>", "SKILL.md"))
			}
			m.openPanel("/skills Agent Skills", lines, nil, 0)
			break
		}
		return m.openArgMenu("/skills ", "沒有找到 Agent Skills")
	case "/skill":
		m.reloadSkills()
		if len(parts) < 2 {
			return m.openArgMenu("/skill ", "沒有找到 Agent Skills")
		}
		sk, ok := findSkill(m.skills, parts[1])
		if !ok {
			m.setNotice("找不到 skill: " + parts[1] + "（/skills 看清單）")
			break
		}
		return m.invokeSkill(sk, strings.Join(parts[2:], " "))
	case "/restart":
		st := restartState{
			Input:        restartDraftInput(m.input.Value()),
			MultiLines:   append([]string(nil), m.multiLines...),
			Project:      currentProject(),
			SessionID:    m.sess.ID,
			SessionTitle: m.sess.Title,
			HasSession:   m.sessReady,
		}
		_ = saveRestartState(exeDir(), st)
		m.restartRequested = true
		return tea.Quit
	case "/quit", "/exit":
		return tea.Quit
	default:
		// /<skill-name> [args] for non-conflicting skills.
		m.ensureSkills()
		name := strings.TrimPrefix(parts[0], "/")
		if sk, ok := findSkill(m.skills, name); ok && !builtinSlashNames()[sk.Name] {
			return m.invokeSkill(sk, strings.Join(parts[1:], " "))
		}
		for _, cc := range loadCustomCommands(currentProject()) {
			if strings.EqualFold(cc.Name, name) {
				args := strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
				expanded := expandCustomCommand(cc, args)
				if m.busy {
					m.expireActiveOptions()
					m.queue = append(m.queue, expanded)
					m.setNotice("已排入佇列（/" + cc.Name + "）")
					m.refresh()
					return nil
				}
				return m.submitText(expanded)
			}
		}
		m.setNotice("未知指令: " + parts[0] + "（/help 看說明）")
	}
	m.refresh()
	return nil
}

// sessionSlash handles /session list|new <name>|<name|id>|default|main.
//
// Session model: a session is an agent instance, not a channel. The
// project's default instance is shared by this TUI and the hc
// terminal (agent messages appear here live, labelled （hc）).
// /session new <name> spawns a sub-agent instance with its own
// context; /session <name> switches this view to that instance;
// /session default returns to the project agent. Switching the view
// never rebinds the project default, so the hc terminal keeps
// talking to the project agent. Gateway calls run as tea.Cmd so the
// UI never blocks.
func (m *tuiModel) sessionSlash(parts []string) tea.Cmd {
	sender := m.sender
	if len(parts) < 2 || parts[1] == "list" {
		return func() tea.Msg {
			list, err := sender.ListSessions()
			return sessionMsg{action: "list", list: list, err: err}
		}
	}
	if parts[1] == "new" {
		name := strings.Join(parts[2:], " ")
		if name == "" {
			m.input.SetValue("/session new ")
			m.input.CursorEnd()
			m.setNotice("輸入 sub-agent 名稱後 Enter 建立")
			m.refresh()
			return nil
		}
		return func() tea.Msg {
			sess, err := sender.StartSession(name)
			if err != nil {
				return sessionMsg{action: "switch", err: err}
			}
			sender.registerSessionBinding(sess, nil)
			return sessionMsg{action: "switch", current: sess}
		}
	}
	if parts[1] == "default" || parts[1] == "project" {
		return initSessionCmd(sender)
	}
	arg := strings.Join(parts[1:], " ")
	return func() tea.Msg {
		sess, err := sender.ResolveSession(arg, false)
		if err != nil {
			return sessionMsg{action: "switch", err: err}
		}
		msgs, err := sender.HistoryMessages(sess.ID, 60)
		return sessionMsg{action: "switch", current: sess, history: msgs, err: err}
	}
}

func (m *tuiModel) refresh() {
	content := strings.Join(m.lines, "\n")
	if m.busy || m.stream != "" || len(m.tools) > 0 {
		content += "\n" + renderMuseHeader(m.busy) + "\n"
		for _, t := range m.tools {
			content += toolStyle.Render("  ⚙ "+t) + "\n"
		}
		content += m.stream
	}
	if m.pickerOpen && len(m.pending) > 0 {
		content += "\n" + m.approvalBox()
	}
	// Last defense: whatever path produced these lines (slash
	// output, shell blocks, errors, labels), no internal marker
	// reaches the screen, selection, or export raw.
	content = sanitizeDisplayText(content)
	// Wrap every line to the viewport width so long CJK text,
	// welcome paths, and tool lines wrap instead of being cut off
	// at the right edge. contentLines is the wrapped coordinate
	// space, keeping mouse selection aligned with what's shown.
	if m.view.Width > 0 {
		var wrapped []string
		for _, l := range strings.Split(content, "\n") {
			wrapped = append(wrapped, wrapLine(l, m.view.Width)...)
		}
		content = strings.Join(wrapped, "\n")
	}
	m.contentLines = strings.Split(content, "\n")
	changed := content != m.lastContent
	wasNear := m.followBottom ||
		isNearBottom(m.view.YOffset, m.view.TotalLineCount(), m.view.Height)
	oldOffset := m.view.YOffset
	m.view.SetContent(content)
	total := m.view.TotalLineCount()
	switch {
	case changed && wasNear:
		m.view.GotoBottom()
		m.followBottom = true
		m.newBelow = false
	case changed:
		// Scrolled up: keep position, flag new content below.
		m.view.SetYOffset(oldOffset)
		if total > m.lastTotal || m.stream != "" {
			m.newBelow = true
		}
		m.syncFollowState()
	case m.followBottom:
		m.view.GotoBottom()
	default:
		m.view.SetYOffset(oldOffset)
		m.syncFollowState()
	}
	m.lastContent = content
	m.lastTotal = total
}

// approvalBox renders the real picker: server options, ←/→ + Enter.
// Inner width is capped to the viewport so the border never
// overflows; long titles/details/options wrap inside the box.
func (m *tuiModel) approvalBox() string {
	a := m.pending[0]
	inner := max(m.view.Width-4, 20) // border 2 + padding 2
	var lines []string
	lines = append(lines, wrapLine(warnStyle.Render("⚠ 核准請求: ")+accentStyle.Render(sanitizeDisplayText(a.Title)), inner)...)
	if m.pickerDetail && a.Detail != "" {
		for _, dl := range strings.Split(sanitizeDisplayText(a.Detail), "\n") {
			lines = append(lines, wrapLine(dl, inner)...)
		}
	}
	// Options flow onto multiple lines when they don't fit one row.
	row := ""
	for i, opt := range a.Options {
		var seg string
		num := fmt.Sprintf("[%d]", i+1)
		if i == m.pickerIdx {
			seg = selectedRowStyle.Render(" › " + num + " " + sanitizeDisplayText(opt.Label) + " ")
		} else {
			seg = optionNumStyle.Render(num) + " " + statusStyle.Render(sanitizeDisplayText(opt.Label))
		}
		if row != "" && lipgloss.Width(row)+2+lipgloss.Width(seg) > inner {
			lines = append(lines, row)
			row = ""
		}
		if row != "" {
			row += "  "
		}
		row += seg
	}
	if row != "" {
		lines = append(lines, wrapLine(row, inner)...)
	}
	lines = append(lines, wrapLine(subtleStyle.Render(
		"←/→/↑/↓/Tab 選 · 數字鍵直選 · Enter 送出 · PgUp/PgDn 細節 · Esc 返回/關閉（不決定）· F2 重開"), inner)...)
	var b strings.Builder
	b.WriteString(strings.Join(lines, "\n"))
	if len(m.pending) > 1 {
		b.WriteString("\n" + statusStyle.Render(fmt.Sprintf("還有 %d 個待核准", len(m.pending)-1)))
	}
	return boxStyle.Width(inner).Render(b.String())
}

// update is the TUI message loop; Update (herdr_status.go) wraps
// it to report OSC 7501 Herdr status transitions.
func (m tuiModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, 20), max(msg.Height, 8)
		if !m.ready {
			m.view = viewport.New(max(m.width-scrollbarCols, 10), max(m.height-5, 3))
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
	case fileListMsg:
		m.filesLoading = false
		if msg.root == currentProject() {
			m.files, m.filesRoot = msg.files, msg.root
			m.refreshCompletion()
			m.refresh()
		}
		return m, nil
	case tickMsg:
		cmds := []tea.Cmd{tickCmd(), auditCmd()}
		if m.noticeTicks > 0 {
			m.noticeTicks--
			if m.noticeTicks == 0 {
				m.notice = ""
			}
		}
		m.syncTick++
		m.placeholderTick++
		m.updatePlaceholder()
		// hc presence can change (terminal started/killed): recheck
		// every ~10s so the header never lies for long.
		if m.syncTick%5 == 0 {
			cmds = append(cmds, hcStatusCmd())
			// A cloud deploy may have swapped the exe on disk.
			m.checkUpdateBanner()
		}
		// State-aware adaptive reconciliation: near-zero traffic while
		// idle (60s safety net), faster during warm activity (8s) or
		// interrupted turns (5s), exponential backoff on sync errors,
		// plus one-shot 2s post-event debounce if an event arrived
		// before the reply committed to history.
		now := time.Now()
		if shouldReconcile(syncReconcileState{
			Now:            now,
			SessReady:      m.sessReady,
			Busy:           m.busy,
			InFlight:       m.syncInFlight,
			PendingPartial: m.pendingPartial != nil,
			SyncErrCount:   m.syncErrCount,
			LastSyncAt:     m.lastSyncAt,
			LastActivityAt: m.lastActivityAt,
			FollowUpAt:     m.syncFollowUpAt,
		}) {
			m.syncFollowUpAt = time.Time{}
			m.syncInFlight = true
			m.syncFromEvent = false
			m.lastSyncAt = now
			cmds = append(cmds, syncCmd(m.sender, m.sess.ID))
		}
		return m, tea.Batch(cmds...)
	case activityTickMsg:
		m.activityTick++
		if m.busy {
			return m, activityTickCmd()
		}
		return m, nil
	case auditMsg:
		m.auditEntries = msg.entries
		if !m.diffInit {
			m.diffInit = true
			for _, d := range msg.diffs {
				if d.At.After(m.lastDiffAt) {
					m.lastDiffAt = d.At
				}
			}
			if len(msg.diffs) > 0 {
				start := max(len(msg.diffs)-20, 0)
				m.recentDiffs = append([]diffEntry(nil), msg.diffs[start:]...)
			}
			return m, nil
		}
		shown := false
		for _, d := range msg.diffs {
			if !d.At.After(m.lastDiffAt) {
				continue
			}
			m.lastDiffAt = d.At
			m.recentDiffs = append(m.recentDiffs, d)
			if len(m.recentDiffs) > 20 {
				m.recentDiffs = m.recentDiffs[len(m.recentDiffs)-20:]
			}
			if m.diffExpanded {
				m.lines = append(m.lines, toolStyle.Render("  ⚙ 修改檔案 "+sanitizeDisplayText(d.Path)))
				m.lines = append(m.lines, formatDiffBodyLines(d)...)
			} else {
				m.lines = append(m.lines, formatDiffSummaryLine(d))
			}
			shown = true
		}
		if shown || recentAuditLabel(msg.entries, time.Now(), 10*time.Second) != "" {
			m.lastActivityAt = time.Now()
		}
		if shown {
			m.refresh()
		}
		return m, nil
	case sessionMsg:
		if msg.err != nil && msg.action != "init" {
			m.setNotice("session 操作失敗: " + msg.err.Error())
			m.refresh()
			return m, nil
		}
		switch msg.action {
		case "list":
			m.knownSessions = msg.list
			items := []panelItem{
				{Label: "default", Desc: "回專案 agent（與 hc 共用）", Action: "/session default"},
				{Label: "main", Desc: "主對話", Action: "/session main"},
				{Label: "new …", Desc: "開 sub-agent 實例（接著打名稱）", Insert: "/session new "},
			}
			preselect := 0
			for _, sess := range msg.list {
				if sess.Archived || sess.ID == "" {
					continue
				}
				cur := sess.ID == m.sess.ID
				if cur {
					preselect = len(items)
				}
				desc := sess.ID
				if cur {
					desc += "（目前）"
				}
				items = append(items, panelItem{
					Label: sess.label(), Desc: desc,
					Action: "/session " + sess.ID, Current: cur,
				})
			}
			m.openPanel("/session 切換 agent 實例", nil, items, preselect)
		case "init", "switch":
			m.followBottom = true
			m.newBelow = false
			if msg.err != nil {
				// Fall back to main chat rather than blocking the TUI.
				m.sess = session{Title: "main"}
				m.sessReady = true
				m.lines = append(m.lines, toolStyle.Render(
					"專案 session 連接失敗，暫用主對話: "+msg.err.Error()))
				m.refresh()
				return m, syncCmd(m.sender, "")
			}
			m.sess = msg.current
			m.sessReady = true
			m.setNotice("已切換 session: " + msg.current.label())
			if msg.current.ID != "" {
				found := false
				for i, ks := range m.knownSessions {
					if ks.ID == msg.current.ID {
						m.knownSessions[i] = msg.current
						found = true
					}
				}
				if !found {
					m.knownSessions = append(m.knownSessions, msg.current)
				}
			}
			m.clearSelection()
			m.activeOptions = nil
			m.answeredWidgets = map[string]bool{}
			m.dismissedWidgets = map[string]bool{}
			m.lastUserSeq = 0
			m.seen = map[string]bool{}
			m.echoes = nil
			m.renderedFP = map[string]bool{}
			m.maxSyncSeq = 0
			m.pendingPartial = nil
			m.pendingShell = nil
			m.syncErrCount = 0
			m.syncErrShown = false
			m.syncFromEvent = false
			m.syncFollowUpAt = time.Time{}
			m.lastSyncAt = time.Now()
			m.lines = welcomeLines(m.sess, true, m.hc)
			m.updatePlaceholder()
			// Show the tail of history; mark everything seen.
			msgs := msg.history
			if len(msgs) > 20 {
				for _, old := range msgs[:len(msgs)-20] {
					if old.Role == "user" && old.Seq > m.lastUserSeq {
						m.lastUserSeq = old.Seq
					}
					m.seen[old.ID] = true
					m.renderedFP[contentFingerprint(old.Role, old.Text)] = true
					m.maxSyncSeq = max(m.maxSyncSeq, old.Seq)
				}
				msgs = msgs[len(msgs)-20:]
			}
			m.renderSync(msgs)
			if len(msg.history) == 0 {
				m.lines = append(m.lines, statusStyle.Render("  （這個 session 還沒有訊息）"), "")
			}
		}
		m.refresh()
		return m, nil
	case eventWakeMsg:
		if msg.ev.hasPending {
			// approvals.snapshot / approvals.* carry the pending
			// list directly; reuse the approvals handler.
			return m.update(approvalsMsg{pending: msg.ev.pending})
		}
		if !m.sessReady {
			return m, nil
		}
		if !msg.reconnected && m.sess.ID != "" && msg.ev.sessionID != "" &&
			msg.ev.sessionID != m.sess.ID {
			return m, nil // activity in another session
		}
		now := time.Now()
		m.lastActivityAt = now
		if m.busy || m.syncInFlight {
			m.syncPending = true
			return m, nil
		}
		m.syncInFlight = true
		m.syncFromEvent = true
		m.syncFollowUpAt = time.Time{}
		m.lastSyncAt = now
		return m, syncCmd(m.sender, m.sess.ID)
	case syncMsg:
		fromEvent := m.syncFromEvent
		m.syncInFlight = false
		m.syncFromEvent = false
		m.lastSyncAt = time.Now()
		if msg.sessionID != m.sess.ID || m.busy {
			if m.syncPending && !m.busy && m.sessReady {
				m.syncPending = false
				m.syncInFlight = true
				m.syncFromEvent = true
				m.lastSyncAt = time.Now()
				return m, syncCmd(m.sender, m.sess.ID)
			}
			return m, nil // stale sync from before a switch/send
		}
		if msg.err != nil {
			m.syncErrCount++
			if !m.syncErrShown {
				m.syncErrShown = true
				m.setNotice("同步暫時失敗，將自動退避重試")
				m.refresh()
			}
			return m, nil
		}
		m.syncErrCount = 0
		m.syncErrShown = false
		added := m.renderSync(msg.messages)
		if added > 0 {
			m.lastActivityAt = time.Now()
			m.syncFollowUpAt = time.Time{}
			m.refresh()
		} else if fromEvent && !m.syncPending && m.syncFollowUpAt.IsZero() {
			// Event arrived before the reply was committed to history:
			// schedule one short follow-up check (non-repeating).
			m.syncFollowUpAt = time.Now().Add(syncFollowUpDelay)
		}
		if m.syncPending {
			m.syncPending = false
			m.syncInFlight = true
			m.syncFromEvent = true
			m.syncFollowUpAt = time.Time{}
			m.lastSyncAt = time.Now()
			return m, syncCmd(m.sender, m.sess.ID)
		}
		return m, nil
	case approvalsMsg:
		if msg.err != nil {
			if !m.lastPollError {
				m.approvalErr = msg.err.Error()
			}
			m.lastPollError = true
			return m, nil
		}
		m.lastPollError = false
		changed := len(msg.pending) != len(m.pending) ||
			(len(msg.pending) > 0 && len(m.pending) > 0 && msg.pending[0].ID != m.pending[0].ID)
		m.pending = msg.pending
		if len(m.pending) == 0 {
			m.pickerOpen = false
		} else if changed && !m.deciding {
			// New or changed request: (re)open and require fresh choice.
			m.pickerOpen = true
			m.followBottom = true
			m.newBelow = false
			m.pickerIdx = 0
			m.pickerDetail = false
			m.comp = completionState{}
			m.layout()
		}
		m.updatePlaceholder()
		m.refresh()
		return m, nil
	case approvalDecidedMsg:
		m.deciding = false
		if msg.err != nil {
			m.lines = append(m.lines, toolStyle.Render("核准送出失敗: "+msg.err.Error()))
		} else {
			m.lines = append(m.lines, toolStyle.Render("已送出核准決定: "+msg.label))
		}
		m.refresh()
		return m, fetchApprovalsCmd(m.sender)
	case partialMsg:
		if msg.gen != m.gen || msg.gen <= m.cancelledGen {
			return m, nil // interrupted generation
		}
		m.stream = sanitizeStreamingText(msg.text)
		m.refresh()
		return m, nil
	case toolMsg:
		if msg.gen != m.gen || msg.gen <= m.cancelledGen {
			return m, nil
		}
		m.tools = append(m.tools, sanitizeDisplayText(msg.label))
		m.refresh()
		return m, nil
	case replyMsg:
		if msg.gen != m.gen || msg.gen <= m.cancelledGen {
			// Esc-interrupted: the reply may still land in history
			// and will show via sync; do not render it twice here.
			return m, syncCmd(m.sender, m.sess.ID)
		}
		cleanReply := sanitizeDisplayText(msg.text)
		rendered := ""
		if cleanReply != "" {
			rendered = m.renderMarkdown(cleanReply)
		}
		m.lines = append(m.lines, renderMuseHeader(false))
		for _, t := range m.tools {
			m.lines = append(m.lines, toolStyle.Render("  ⚙ "+t))
		}
		if rendered != "" {
			m.lines = append(m.lines, rendered)
		}
		if msg.err != nil {
			m.herdrErr = true
			m.lines = append(m.lines, errorStyle.Render("error: "+sanitizeDisplayText(msg.err.Error())))
		}
		m.lines = append(m.lines, "")
		m.stream, m.tools, m.busy = "", nil, false
		m.rememberEcho("assistant", cleanReply)
		if cleanReply != "" {
			m.lastReply = cleanReply
		}
		for _, sh := range m.pendingShell {
			m.appendShellBlock(sh)
		}
		m.pendingShell = nil
		m.updatePlaceholder()
		m.refresh()
		cmds := []tea.Cmd{syncCmd(m.sender, m.sess.ID)}
		if m.bellOnReply {
			cmds = append(cmds, bellCmd())
		}
		// Drain the busy queue: next message sends automatically.
		if len(m.queue) > 0 {
			next := m.queue[0]
			m.queue = m.queue[1:]
			if c := m.submitText(next); c != nil {
				cmds = append(cmds, c)
			}
		}
		return m, tea.Batch(cmds...)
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
			m.lines = append(m.lines, toolStyle.Render("編輯器失敗: "+msg.err.Error()))
		} else {
			parts := strings.Split(msg.text, "\n")
			m.multiLines = parts[:len(parts)-1]
			m.input.SetValue(parts[len(parts)-1])
			m.input.CursorEnd()
			m.notice = "已從編輯器載入草稿"
			m.noticeTicks = 6
		}
		m.refresh()
		return m, m.refreshCompletion()
	case tea.MouseMsg:
		return m, m.handleMouse(msg)
	case tea.KeyMsg:
		if m.pickerOpen && len(m.pending) > 0 {
			a := m.pending[0]
			switch msg.String() {
			case "left", "up", "h", "k", "shift+tab":
				if n := len(a.Options); n > 0 {
					m.pickerIdx = (m.pickerIdx - 1 + n) % n
				}
				m.refresh()
				return m, nil
			case "right", "down", "l", "j", "tab":
				if n := len(a.Options); n > 0 {
					m.pickerIdx = (m.pickerIdx + 1) % n
				}
				m.refresh()
				return m, nil
			case "home":
				m.pickerIdx = 0
				m.refresh()
				return m, nil
			case "end":
				if n := len(a.Options); n > 0 {
					m.pickerIdx = n - 1
				}
				m.refresh()
				return m, nil
			case "1", "2", "3", "4", "5", "6", "7", "8", "9":
				if i := int(msg.String()[0] - '1'); i < len(a.Options) {
					m.pickerIdx = i
				}
				m.refresh()
				return m, nil
			case "pgup", "pgdown":
				m.pickerDetail = !m.pickerDetail
				m.refresh()
				return m, nil
			case "esc":
				if m.pickerDetail {
					m.pickerDetail = false // back one level first
				} else {
					m.pickerOpen = false // close only, does NOT decide
				}
				m.refresh()
				return m, nil
			case "enter":
				if m.deciding || len(a.Options) == 0 {
					return m, nil
				}
				opt := a.Options[m.pickerIdx]
				m.deciding = true
				m.pickerOpen = false
				sender := m.sender
				return m, func() tea.Msg {
					err := sender.Decide(a, opt)
					return approvalDecidedMsg{label: opt.Label, err: err}
				}
			case "ctrl+c":
				return m, tea.Quit
			}
			return m, nil
		}
		if handled, cmd := m.handlePanelKey(msg); handled {
			return m, cmd
		}
		// Shortcut overlay swallows keys except close/quit.
		if m.showShortcuts {
			maxOff := max(len(shortcutLines())-max(m.view.Height, 1), 0)
			switch msg.String() {
			case "esc", "?", "q":
				m.showShortcuts = false
				m.shortcutsOffset = 0
				m.layout()
				m.refresh()
			case "down", "j":
				m.shortcutsOffset = min(m.shortcutsOffset+1, maxOff)
			case "up", "k":
				m.shortcutsOffset = max(m.shortcutsOffset-1, 0)
			case "pgdown", "right", " ":
				m.shortcutsOffset = min(m.shortcutsOffset+max(m.view.Height, 1), maxOff)
			case "pgup", "left":
				m.shortcutsOffset = max(m.shortcutsOffset-max(m.view.Height, 1), 0)
			case "home", "g":
				m.shortcutsOffset = 0
			case "end", "G":
				m.shortcutsOffset = maxOff
			case "ctrl+c":
				return m, tea.Quit
			}
			return m, nil
		}
		// Ctrl+R reverse history search mode.
		if m.histSearch {
			switch msg.String() {
			case "esc", "ctrl+c":
				m.histSearch = false
				m.applyHistoryValue(m.histSaved)
				return m, m.refreshCompletion()
			case "enter":
				m.histSearch = false
				if m.histMatch >= 0 {
					m.applyHistoryValue(m.history[m.histMatch])
				}
				return m, m.refreshCompletion()
			case "ctrl+r", "up", "ctrl+p":
				m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, -1)
				return m, nil
			case "down", "ctrl+n":
				m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, 1)
				return m, nil
			case "pgup":
				m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, -5)
				return m, nil
			case "pgdown":
				m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, 5)
				return m, nil
			case "home":
				m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, -len(m.history))
				return m, nil
			case "end":
				m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, len(m.history))
				return m, nil
			case "tab":
				m.histSearch = false
				if m.histMatch >= 0 {
					m.applyHistoryValue(m.history[m.histMatch])
				}
				return m, m.refreshCompletion()
			case "backspace":
				if r := []rune(m.histQuery); len(r) > 0 {
					m.histQuery = string(r[:len(r)-1])
				}
				m.histMatch = searchHistory(m.history, m.histQuery, len(m.history)-1)
				return m, nil
			default:
				if len(msg.Runes) > 0 {
					m.histQuery += string(msg.Runes)
					m.histMatch = searchHistory(m.history, m.histQuery, len(m.history)-1)
				}
				return m, nil
			}
		}
		// Interactive option prompt (App buttons): navigation and
		// Enter/Esc only claim keys that cannot be typing. A
		// non-empty draft keeps Enter/↑↓ for compose/history, and
		// an open completion menu keeps its keys; typing a reply
		// is never blocked.
		if m.activeOptions != nil && !m.comp.Open && !m.shellMode {
			emptyDraft := strings.TrimSpace(m.input.Value()) == "" && len(m.multiLines) == 0
			switch msg.String() {
			case "ctrl+p", "ctrl+n":
				if m.moveActiveOption(msg.String()) {
					return m, nil
				}
			case "up", "down":
				if emptyDraft && m.moveActiveOption(msg.String()) {
					return m, nil
				}
			case "enter":
				if emptyDraft {
					return m, m.sendActiveOption()
				}
			case "esc":
				if emptyDraft && !m.busy && !m.sel.active {
					m.dismissActiveOptions()
					return m, nil
				}
			}
		}
		switch msg.String() {
		case "ctrl+r":
			m.histSearch = true
			m.histSaved = m.input.Value()
			m.histQuery = ""
			m.histMatch = searchHistory(m.history, "", len(m.history)-1)
			m.comp = completionState{}
			m.layout()
			return m, nil
		case "ctrl+g":
			draft := strings.Join(append(append([]string{}, m.multiLines...), m.input.Value()), "\n")
			return m, openEditorCmd(draft)
		case "ctrl+p":
			if m.comp.Open {
				break // menu navigation below handles Ctrl+P = up
			}
			// Command palette: slash menu over all commands.
			m.setShellMode(false)
			m.input.SetValue("/")
			m.input.CursorEnd()
			return m, m.refreshCompletion()
		case "ctrl+j", "alt+enter":
			// Multiline compose: commit current line, keep typing.
			m.multiLines = append(m.multiLines, m.input.Value())
			m.input.Reset()
			m.comp = completionState{}
			m.layout()
			m.notice = fmt.Sprintf("多行輸入中（%d 行，Enter 送出）", len(m.multiLines))
			m.noticeTicks = 6
			return m, nil
		}
		// Completion menu navigation takes precedence over history.
		// Unified keys (tui_menu.go): ↑↓/Ctrl+P/N wrap, PgUp/PgDn
		// page, Home/End ends, → enter submenu, ←/Shift+Tab/Esc
		// back one level before closing.
		if m.comp.Open {
			key := msg.String()
			if idx, ok := menuNav(m.comp.Idx, len(m.comp.Items), key, m.compVisibleCount()); ok {
				m.comp.Idx = idx
				return m, nil
			}
			switch key {
			case "shift+tab":
				if m.comp.Kind == compArg {
					return m, m.backToParentMenu()
				}
				if n := len(m.comp.Items); n > 0 {
					m.comp.Idx = (m.comp.Idx - 1 + n) % n
				}
				return m, nil
			case "tab":
				m.applySelectedCompletion()
				return m, m.refreshCompletion()
			case "right":
				// Enter the selected submenu / folder.
				if m.comp.Kind == compFile {
					m.applySelectedCompletion()
					return m, m.refreshCompletion()
				}
				if m.comp.Kind == compSlash && len(m.comp.Items) > 0 {
					name := strings.Fields(strings.TrimPrefix(m.comp.Items[m.comp.Idx].Insert, "/"))
					if len(name) > 0 && hasSubmenu(name[0]) {
						m.applySelectedCompletion()
						// /skills inserts "/skills" (no trailing
						// space needed for bare list); add one
						// so its submenu opens.
						if !strings.HasSuffix(m.input.Value(), " ") {
							m.input.SetValue(m.input.Value() + " ")
							m.input.CursorEnd()
						}
						return m, m.refreshCompletion()
					}
				}
				// otherwise fall through: cursor moves right
			case "left":
				if m.comp.Kind == compArg {
					return m, m.backToParentMenu()
				}
				if m.comp.Kind == compFile && strings.Contains(m.comp.Query, "/") {
					// Back up one folder level in the @ query.
					q := strings.TrimSuffix(m.comp.Query, "/")
					if i := strings.LastIndex(q, "/"); i >= 0 {
						q = q[:i+1]
					} else {
						q = ""
					}
					runes := []rune(m.input.Value())
					value := string(runes[:m.comp.Start]) + "@" + q + string(runes[m.comp.End:])
					m.input.SetValue(value)
					m.input.SetCursor(m.comp.Start + 1 + len([]rune(q)))
					return m, m.refreshCompletion()
				}
				// otherwise fall through: cursor moves left
			case "esc":
				if m.comp.Kind == compArg {
					return m, m.backToParentMenu()
				}
				m.compDismissed = m.input.Value()
				m.comp = completionState{}
				m.layout()
				return m, nil
			case "enter":
				if m.comp.Kind == compArg {
					return m, m.activateSelectedCompletion()
				}
				// Exact no-arg command executes; anything else
				// completes first (mainstream CLI behavior).
				value := strings.TrimSpace(m.input.Value())
				exactNoArg := false
				for _, c := range slashCommands {
					if value == "/"+c.Name && c.Name != "attach" &&
						c.Name != "search" && c.Name != "skill" {
						exactNoArg = true
					}
				}
				for _, cc := range loadCustomCommands(currentProject()) {
					if value == "/"+cc.Name {
						exactNoArg = true
					}
				}
				// Bare /<skill-name> executes the skill.
				m.ensureSkills()
				if sk, ok := findSkill(m.skills, strings.TrimPrefix(value, "/")); ok &&
					value == "/"+sk.Name && !builtinSlashNames()[sk.Name] {
					exactNoArg = true
				}
				if m.comp.Kind == compSlash && !exactNoArg {
					m.applySelectedCompletion()
					return m, m.refreshCompletion()
				}
				if m.comp.Kind == compFile {
					m.applySelectedCompletion()
					return m, m.refreshCompletion()
				}
				// fall through to normal Enter handling
			}
		}
		switch msg.String() {
		case "ctrl+c":
			// With a selection, Ctrl+C copies (terminal
			// convention); without one it quits as before.
			if m.sel.active && m.copySelection() {
				return m, nil
			}
			return m, tea.Quit
		case "ctrl+shift+c":
			m.copySelection()
			return m, nil
		case "shift+up", "shift+down", "shift+left", "shift+right":
			m.extendSelectionKeyboard(msg.String())
			return m, nil
		case "f2":
			if len(m.pending) > 0 {
				m.pickerOpen = true
				m.comp = completionState{}
				m.layout()
				m.refresh()
			}
			return m, nil
		case "!":
			// Bash mode: ! on an empty input switches the prompt
			// glyph to !; the ! itself is not part of the command.
			if !m.shellMode && m.input.Value() == "" && len(m.multiLines) == 0 {
				m.setShellMode(true)
				return m, nil
			}
		case "backspace":
			// Backspace on an empty bash command exits bash mode
			// (deleting the !), back to the > prompt.
			if m.shellMode && m.input.Value() == "" && len(m.multiLines) == 0 {
				m.setShellMode(false)
				return m, nil
			}
		case "?":
			if !m.shellMode && strings.TrimSpace(m.input.Value()) == "" {
				m.showShortcuts = true
				m.comp = completionState{}
				m.layout()
				return m, nil
			}
		case "pgup":
			m.view.HalfViewUp()
			m.syncFollowState()
			return m, nil
		case "pgdown":
			m.view.HalfViewDown()
			m.syncFollowState()
			return m, nil
		case "ctrl+home":
			m.gotoTop()
			return m, nil
		case "ctrl+end":
			m.gotoBottom()
			return m, nil
		case "home":
			if strings.TrimSpace(m.input.Value()) == "" {
				m.gotoTop()
				return m, nil
			}
			// otherwise let the input move its cursor
		case "end":
			if m.newBelow || !m.view.AtBottom() ||
				strings.TrimSpace(m.input.Value()) == "" {
				m.gotoBottom()
				return m, nil
			}
			// at bottom with text: let the input move its cursor
		case "esc":
			if m.sel.active {
				m.clearSelection()
				return m, nil
			}
			if m.shellMode {
				// Esc exits bash mode; the typed command stays
				// as a normal chat draft.
				m.setShellMode(false)
				return m, nil
			}
			if m.busy {
				// Interrupt display of this generation. The request
				// may still complete server-side; sync will surface
				// it in history rather than rendering it twice.
				m.cancelledGen = m.gen
				m.busy = false
				m.followBottom = true
				m.newBelow = false
				if m.stream != "" {
					start := len(m.lines)
					m.lines = append(m.lines, museStyle.Render("Muse"), m.stream,
						toolStyle.Render("（已中斷顯示；回覆完成後會取代這段）"), "")
					m.pendingPartial = &partialBlock{
						start: start, count: 4,
						norm: normalizeForDedupe(m.stream),
					}
				} else {
					m.lines = append(m.lines, toolStyle.Render("（已中斷等待回覆）"), "")
				}
				m.stream, m.tools = "", nil
				m.updatePlaceholder()
				m.refresh()
				return m, nil
			}
			if strings.TrimSpace(m.input.Value()) == "" && len(m.multiLines) == 0 && len(m.queue) > 0 {
				// Retract newest queued message back to composer.
				parts := strings.Split(m.queue[len(m.queue)-1], "\n")
				m.multiLines = parts[:len(parts)-1]
				m.input.SetValue(parts[len(parts)-1])
				m.queue = m.queue[:len(m.queue)-1]
				m.input.CursorEnd()
				m.refresh()
				return m, m.refreshCompletion()
			}
			m.input.Reset()
			m.multiLines = nil
			m.compDismissed = ""
			m.comp = completionState{}
			m.layout()
			return m, nil
		case "up":
			if len(m.history) > 0 && m.histIdx > 0 {
				m.histIdx--
				m.applyHistoryValue(m.history[m.histIdx])
				return m, m.refreshCompletion()
			}
			return m, nil
		case "down":
			if m.histIdx < len(m.history) {
				m.histIdx++
				if m.histIdx == len(m.history) {
					m.input.Reset()
					m.setShellMode(false)
				} else {
					m.applyHistoryValue(m.history[m.histIdx])
				}
				return m, m.refreshCompletion()
			}
			return m, nil
		case "enter":
			text := strings.TrimSpace(strings.Join(
				append(append([]string{}, m.multiLines...), m.input.Value()), "\n"))
			if text == "" {
				return m, nil
			}
			m.input.Reset()
			m.multiLines = nil
			m.comp = completionState{}
			m.compDismissed = ""
			m.layout()
			if m.shellMode {
				// Execute locally, then back to normal mode
				// with an empty input. History keeps the !
				// prefix so recall re-enters bash mode.
				m.setShellMode(false)
				m.history = append(m.history, "!"+text)
				m.histIdx = len(m.history)
				return m, shellCmd(text, currentProject())
			}
			m.history = append(m.history, text)
			m.histIdx = len(m.history)
			if strings.HasPrefix(text, "/") && !strings.Contains(text, "\n") {
				cmd := m.slash(text)
				return m, cmd
			}
			if strings.HasPrefix(text, "!") && !strings.Contains(text, "\n") {
				return m, shellCmd(strings.TrimSpace(text[1:]), currentProject())
			}
			if m.busy {
				// Queue like mainstream CLIs: sends automatically
				// when the current reply finishes. Queueing a real
				// message answers any pending option prompt.
				m.expireActiveOptions()
				m.queue = append(m.queue, text)
				m.lines = append(m.lines, toolStyle.Render(
					fmt.Sprintf("（已排入佇列 #%d）%s", len(m.queue), firstLine(text))))
				m.refresh()
				return m, nil
			}
			return m, m.submitText(text)
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if _, isKey := msg.(tea.KeyMsg); isKey {
		// Pasted/typed leading ! converts to bash mode.
		m.syncShellFromValue()
		if c := m.refreshCompletion(); c != nil {
			return m, tea.Batch(cmd, c)
		}
	}
	return m, cmd
}

// completionMenu renders the slash/@ menu above the input.
func (m tuiModel) completionMenu() string {
	if !m.comp.Open {
		return ""
	}
	var b strings.Builder
	if len(m.comp.Items) == 0 {
		if m.comp.Kind == compFile && m.filesLoading {
			b.WriteString(statusStyle.Render("  載入專案檔案清單…"))
		} else if m.comp.Kind == compFile {
			b.WriteString(statusStyle.Render("  沒有符合的檔案"))
		} else {
			b.WriteString(statusStyle.Render("  沒有符合的指令"))
		}
		b.WriteString("\n" + statusStyle.Render(menuHint(m.comp, m.width)))
		return b.String()
	}
	visible := m.compVisibleCount()
	start := m.compVisibleStart()
	end := min(start+visible, len(m.comp.Items))
	labels := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		labels = append(labels, m.comp.Items[i].Label)
	}
	colW := menuLabelColumnWidth(labels)
	for i := start; i < end; i++ {
		item := m.comp.Items[i]
		b.WriteString(renderAlignedMenuRow(item.Label, item.Desc, colW, i == m.comp.Idx, false, m.width) + "\n")
	}
	b.WriteString(truncateLine(subtleStyle.Render(menuHint(m.comp, m.width)), m.width))
	return b.String()
}

func (m tuiModel) View() string {
	if !m.ready {
		return "loading..."
	}
	header := headerLines(m.sess, m.sessReady, m.hc, m.width)
	for i := range header {
		header[i] = sanitizeDisplayText(header[i])
	}
	body := renderWithScrollbar(
		applySelectionHighlight(m.view.View(), m.sel, m.view.YOffset, m.view.Width),
		m.view.Width, m.view.Height,
		m.view.TotalLineCount(), m.view.YOffset)
	if m.panel.Open {
		body = m.panelView()
	} else if m.showShortcuts {
		lines := shortcutLines()
		h := max(m.view.Height, 1)
		off := min(max(m.shortcutsOffset, 0), max(len(lines)-h, 0))
		end := min(off+h, len(lines))
		shown := make([]string, 0, h)
		for _, l := range lines[off:end] {
			shown = append(shown, truncateLine(l, m.width))
		}
		for len(shown) < h {
			shown = append(shown, "")
		}
		body = strings.Join(shown, "\n")
	}
	label := activityLabel(m.busy, m.stream, m.tools, len(m.pending), m.sessReady,
		recentAuditLabel(m.auditEntries, time.Now(), 30*time.Second))
	status := activityLine(m.busy, label, time.Since(m.busySince), m.activityTick, len(m.queue))
	if m.pickerOpen {
		status = "核准請求待決定（Esc 關閉、F2 重開）"
	} else if len(m.pending) > 0 {
		status = fmt.Sprintf("%d 個核准請求待處理，按 F2 開啟", len(m.pending))
	}
	if agents := agentsSummary(m.hc.Agents); agents != "" {
		status += " · " + agents
	}
	if m.histSearch {
		match := "（無符合）"
		if m.histMatch >= 0 && m.histMatch < len(m.history) {
			match = sanitizeDisplayText(firstLine(m.history[m.histMatch]))
		}
		status = fmt.Sprintf("歷史搜尋: %s → %s（↑↓/Ctrl+R 找 · PgUp/PgDn 跳 · Enter 選取 · Esc 取消）", m.histQuery, match)
	}
	if len(m.multiLines) > 0 {
		status = fmt.Sprintf("多行草稿 %d 行 · ", len(m.multiLines)) + status
	}
	if m.notice != "" {
		status = m.notice + " · " + status
	}
	if m.newBelow {
		status = "↓ 新訊息（End 或點此回到底部） · " + status
	}
	if m.shellMode {
		status = shellPromptStyle.Render("本機指令模式（!）· Esc 離開") + " · " + status
	}
	parts := []string{header[0], header[1]}
	if m.updateBanner != "" {
		parts = append(parts, truncateLine(toolStyle.Render("  "+m.updateBanner), m.width))
	}
	parts = append(parts, body)
	if menu := m.completionMenu(); menu != "" {
		parts = append(parts, menu)
	}
	if menu := m.optionMenu(); menu != "" {
		parts = append(parts, menu)
	}
	dividerMode := "idle"
	switch {
	case m.shellMode:
		dividerMode = "shell"
	case len(m.pending) > 0:
		dividerMode = "approval"
	case m.busy:
		dividerMode = "busy"
	}
	parts = append(parts, renderComposerDivider(m.width, dividerMode))
	// Committed multiline-draft lines show above the input, capped
	// at draftVisibleLines rows (layout() reserves exactly these).
	if n := len(m.multiLines); n > 0 && m.hasDraft() {
		shown := m.multiLines
		hidden := 0
		if n > draftVisibleLines {
			hidden = n - (draftVisibleLines - 1)
			shown = m.multiLines[n-(draftVisibleLines-1):]
		}
		if hidden > 0 {
			parts = append(parts, truncateLine(subtleStyle.Render(
				fmt.Sprintf("  …（多行草稿前 %d 行）", hidden)), m.width))
		}
		for _, dl := range shown {
			parts = append(parts, truncateLine(statusStyle.Render("  "+dl), m.width))
		}
	}
	inputLine := strings.Split(m.input.View(), "\n")[0]
	var statusLeft string
	cleanStatus := sanitizeDisplayText(status)
	switch {
	case m.shellMode:
		statusLeft = "  " + cleanStatus
	case m.notice != "":
		statusLeft = "  " + noticeStyle.Render("● "+cleanStatus)
	case len(m.pending) > 0:
		statusLeft = "  " + warnStyle.Render("⚠ "+cleanStatus)
	case m.busy:
		statusLeft = "  " + titleStyle.Render(cleanStatus)
	case m.newBelow:
		statusLeft = "  " + noticeStyle.Render(cleanStatus)
	default:
		statusLeft = "  " + renderStatusDot(m.sessReady) + " " + statusStyle.Render(cleanStatus)
	}
	keyHints := renderKeyHint("?", "快捷鍵") + subtleStyle.Render(" · ") +
		renderKeyHint("/", "指令") + subtleStyle.Render(" · ") +
		renderKeyHint("@", "檔案") + subtleStyle.Render(" · ") +
		renderKeyHint("Esc", "中斷")
	parts = append(parts,
		truncateLine(m.promptGlyph()+inputLine, m.width),
		renderFooterBar(statusLeft, keyHints, m.width),
	)
	return fitFrame(parts, m.width, m.height)
}

func runTUI() int {
	sender := &gatewaySender{}
	if err := sender.ensure(); err != nil {
		fmt.Println("連線失敗:", err)
		pauseIfInteractive()
		return 1
	}
	model := initialTUIModel(sender)
	p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion())
	// The model is copied by Bubble Tea; hand it the program pointer
	// through a shared cell set before Run.
	progCell.Store(p)
	finalModel, err := p.Run()
	if err != nil {
		fmt.Println("error:", err)
		return 1
	}
	if fm, ok := finalModel.(tuiModel); ok && fm.restartRequested {
		return reexecMuse(currentExePath(), nil)
	}
	return 0
}
