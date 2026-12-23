package tui

// TUI chat on the real gateway core (Bubble Tea). Streaming partial
// replies, tool/activity lines when live events expose them, slash
// commands wired to real state, and the real approval picker:
// server-defined options, ←/→ choose, Enter send, PgUp/PgDn details,
// Esc closes without deciding, F2 reopens. No mock backend.
//
// Subsystem layout:
//   - tui_state.go:      Bubble Tea messages & embedded state structs
//   - tui_keys.go:       focus-priority keyboard dispatch chain
//   - tui_slash.go:      slash command execution & /session handlers
//   - tui_view.go:       frame composition, menus, status bar, approval box
//   - tui_completion.go: slash/@ fuzzy completion & project file index
//   - tui_hc.go:         Herdr hc status detection
//   - tui_ux.go:         chrome, header, welcome card, ANSI layout helpers

import (
	"errors"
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

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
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
	cb.placeholder = placeholderFor(false, 0, false, 0)
	cb.Focus()
	m := tuiModel{
		sender:   sender,
		composer: cb,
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
		sessCmd, hcStatusCmd(), jobsCmd())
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
func (m *tuiModel) hasDraft() bool {
	return m.composer.LineCount() > 1 || m.composer.HasPaste()
}

// composerInputWidth is the available text width inside the composer.
func (m tuiModel) composerInputWidth() int {
	margin := 2 // compact: "> "
	if m.composerFramed() {
		margin = 6 // framed: "│ > " + " │"
	}
	return max(m.width-margin, 10)
}

// composerRows is the visible row count of the composer (1..maxRows),
// clamped so the viewport always retains at least 1 row.
// Must not depend on compMenuRows/optionMenuRows (they subtract draftRowCount).
func (m tuiModel) composerRows() int {
	maxRows := composerMaxRows(m.height)
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	if avail := m.height - chrome; avail < maxRows {
		maxRows = max(avail, 1)
	}
	return m.composer.VisibleRowCount(m.composerInputWidth(), maxRows)
}

// draftRowCount returns the extra rows occupied by the composer beyond the
// single baseline input row already counted in composerChromeRows().
func (m *tuiModel) draftRowCount() int {
	return max(m.composerRows()-1, 0)
}

// expandedDraft is the SINGLE exit boundary expanding all structured paste
// chips back to raw text. Every outbound path (submitText, queue, history,
// shellCmd, Ctrl+G editor, /restart RestartState) MUST route through it.
func (m tuiModel) expandedDraft() string {
	return m.composer.ExpandAll()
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
	banner := mcp.UpdateBannerText(config.BuildVersion, mcp.DiskVersion(config.ExeDir()))
	if banner != m.updateBanner {
		m.updateBanner = banner
		m.layout()
	}
}

// readingMaxWidth caps the centered conversation column on wide
// terminals (Editorial Studio layout) for comfortable reading.
const readingMaxWidth = 104

// chatAreaWidth is the horizontal width available to the chat pane
// (reading column + centering margin + scrollbar), excluding any
// open right-hand telemetry sidebar.
func (m tuiModel) chatAreaWidth() int {
	if m.sidebarVisible() {
		return max(m.width-sidebarWidth, 20)
	}
	return max(m.width, 12)
}

// chatLeftOffset returns the left margin used to center the reading
// column on wide terminals. Shared by rendering and mouse selection.
func (m tuiModel) chatLeftOffset() int {
	avail := m.chatAreaWidth() - scrollbarCols
	if avail > readingMaxWidth+4 {
		return (avail - readingMaxWidth) / 2
	}
	return 0
}

// chatContentWidth is the wrapped viewport content width.
func (m tuiModel) chatContentWidth() int {
	avail := m.chatAreaWidth() - scrollbarCols
	if avail > readingMaxWidth+4 {
		return readingMaxWidth
	}
	return max(avail, 10)
}

// scrollbarX is the 0-based terminal column of the scrollbar glyph.
func (m tuiModel) scrollbarX() int {
	return max(m.chatAreaWidth()-1, 0)
}

// composerFramed reports whether the terminal is large enough to
// render the rounded bordered composer box instead of compact mode.
func (m tuiModel) composerFramed() bool {
	return m.height >= 12 && m.width >= 36
}

// composerChromeRows returns rows reserved at the bottom for the
// composer + footer (4 when framed: top border, input, bottom
// border, footer; 3 when compact: divider, input, footer).
func (m tuiModel) composerChromeRows() int {
	if m.composerFramed() {
		return 4
	}
	return 3
}

// compFramed reports whether the floating completion menu renders
// with a top+bottom rounded card border.
func (m tuiModel) compFramed() bool {
	return m.height >= 14 && m.width >= 40
}

// compMenuRows returns the exact terminal rows occupied by the
// completion menu (0 when closed).
func (m tuiModel) compMenuRows() int {
	if !m.comp.Open {
		return 0
	}
	if m.compFramed() {
		return m.compVisibleCount() + 2
	}
	return m.compVisibleCount() + 1
}

// layout sizes the viewport around header, completion menu, draft
// lines, input, and footer so the total height always equals the
// terminal height, even on very short terminals.
func (m *tuiModel) layout() {
	if !m.ready {
		return
	}
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	h := m.height - chrome - m.compMenuRows() - m.optionMenuRows() - m.draftRowCount()
	if h < 1 {
		h = 1
	}
	m.view.SetWidth(m.chatContentWidth())
	m.view.SetHeight(h)
	m.composer.SetWidth(m.composerInputWidth())
	m.composer.SetMaxRows(m.composerRows())
}

func (m *tuiModel) compVisibleCount() int {
	n := len(m.comp.Items)
	if n == 0 {
		n = 1 // "no matches / loading" line
	}
	if n > 8 {
		n = 8
	}
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	borderRows := 1
	if m.compFramed() {
		borderRows = 2
	}
	if maxMenu := m.height - chrome - m.optionMenuRows() - m.draftRowCount() - borderRows - 1; n > maxMenu {
		n = max(maxMenu, 1)
	}
	return n
}

// renderMarkdown renders assistant markdown wrapped to the
// viewport width (glamour defaults to 80, which truncates on
// narrow terminals and wastes wide ones).
func (m *tuiModel) renderMarkdown(text string) string {
	width := m.view.Width()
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
		ph = i18n.T("輸入本機指令，Enter 執行 · Esc 離開本機指令模式")
	}
	ph = strings.Split(ph, "\n")[0]
	if m.width > 0 {
		ph = truncateLine(ph, max(m.width-4, 10))
	}
	m.composer.placeholder = ph
}

// refreshCompletion recomputes the menu from the current input.
// Returns a command when the project file list needs loading.
func (m *tuiModel) refreshCompletion() tea.Cmd {
	if m.shellMode || m.showShortcuts || m.panel.Open || m.editor.open || m.approvalActive() {
		m.comp = completionState{}
		m.layout()
		return nil
	}
	lineIdx, value, cursorRune, _ := m.composer.CurrentLineCompletionCtx()
	if value == m.compDismissed {
		m.comp = completionState{}
		m.layout()
		return nil
	}
	m.compDismissed = ""
	prevKind, prevQuery, prevIdx := m.comp.Kind, m.comp.Query, m.comp.Idx
	m.ensureSkills()
	projects, currentProj := config.ListProjects()
	st := detectCompletionCtx(value, cursorRune, m.files, m.skills, menuContext{
		projects: projects, currentProj: currentProj,
		sessions: m.knownSessions, currentSess: m.sess.ID,
		bellOn:            m.bellOnReply,
		diffExpanded:      m.diffExpanded,
		jobs:              m.jobs,
		localProfile:      m.localProfile,
		localPolicyStatus: m.localPolicyStatus,
		localLocked:       m.localLocked,
		localPausedUntil:  m.localPausedUntil,
		localPendingCount: len(m.localPending),
		localGrantsCount:  len(m.localGrants),
	})
	// Slash completion only applies on a single-line buffer starting at line 0.
	if st.Open && st.Kind == compSlash && (lineIdx > 0 || m.composer.HasNewline()) {
		st = completionState{}
	}
	if st.Open && st.Kind == prevKind && st.Query == prevQuery && prevIdx < len(st.Items) {
		st.Idx = prevIdx
	}
	m.comp = st
	m.layout()
	if st.Open && st.Kind == compFile && m.filesRoot != config.CurrentProject() && !m.filesLoading {
		m.filesLoading = true
		return fileListCmd(config.CurrentProject())
	}
	return nil
}

// applySelectedCompletion inserts the selected menu item.
func (m *tuiModel) applySelectedCompletion() {
	if !m.comp.Open || len(m.comp.Items) == 0 {
		return
	}
	item := m.comp.Items[m.comp.Idx]
	_, lineText, _, _ := m.composer.CurrentLineCompletionCtx()
	insert := item.Insert
	if m.comp.Kind == compFile && strings.Contains(insert, " ") &&
		!strings.HasSuffix(insert, "/") {
		insert = "@\"" + strings.TrimPrefix(insert, "@") + "\""
	}
	if m.comp.Kind == compFile && !strings.HasSuffix(insert, "/") {
		insert += " "
	}
	if !m.composer.ReplaceLineRuneSpan(m.comp.Start, m.comp.End, insert) {
		// Fallback when no chip conflicts.
		value, cursor := applyCompletion(lineText, m.comp, item)
		m.composer.SetValue(value)
		m.composer.SetCursor(cursor)
	}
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

// renderSync appends unseen synced messages exactly once. Layers:
// message_id (dedupeSync), interrupted-partial replacement, own
// send/reply echo consumption by normalized content, and a content
// fingerprint + seq watermark for unstable IDs. A genuinely new
// message (higher seq) with identical text still renders.
func (m *tuiModel) renderSync(msgs []session.SyncMessage) int {
	if m.renderedFP == nil {
		m.renderedFP = map[string]bool{}
	}
	added := 0
	for _, msg := range session.DedupeSync(msgs, m.seen) {
		// Prompt state first: even when dedupe below skips
		// rendering (own-reply echo), the widget payload that
		// makes the prompt interactive only arrives here.
		m.noteSyncMessageForOptions(msg)
		fpText := msg.Text
		for _, a := range msg.Attachments {
			// Attachment-only messages share empty text; keep their
			// fingerprints distinct by filename.
			fpText += "\x00att:" + a.Filename
		}
		if len(msg.PresentationLines) > 0 {
			fpText = msg.ID + "\x00" + strings.Join(msg.PresentationLines, "\x00")
		}
		if len(msg.Images) > 0 {
			// Image events carry no text; fingerprint by identity so
			// distinct images never collide on the empty-text hash.
			fpText = msg.ID
			for _, img := range msg.Images {
				fpText += "\x00" + img.URLPath
			}
		}
		fp := session.ContentFingerprint(msg.Role, fpText)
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
		text, info := session.SanitizeDisplay(msg.Text, msg.Widgets)
		srcLabel := displaySourceLabel(msg.Source)
		var headerLine string
		if msg.Role == "user" {
			if ev, ok := parseMuseJobEvent(text); ok {
				headerLine = renderSystemEventHeader(ev.displayLabel(), ev.Status)
				text = formatJobEventSummary(ev)
			} else if aev, ok := parseMuseApprovalEvent(msg.Text); ok {
				headerLine = renderSystemEventHeader(aev.displayLabel(), aev.headerStatus())
				text = formatApprovalEventSummary(aev)
			} else if strings.TrimSpace(text) == "" && strings.Contains(msg.Text, "[MUSE-APPROVAL-EVENT]") {
				headerLine = renderSystemEventHeader(i18n.T("本機授權事件"), "")
				text = i18n.T("本機授權事件")
			} else {
				viaHC := info.ViaHC
				hcFrom := info.HCFrom
				if !viaHC || hcFrom == "" {
					if from, ok := session.HCSentSender(text); ok {
						viaHC = true
						if hcFrom == "" {
							hcFrom = from
						}
					}
				}
				switch {
				case viaHC:
					headerLine = renderAgentHeader(hcFrom)
				case srcLabel != "":
					headerLine = renderUserHeader(" · " + srcLabel)
				default:
					headerLine = renderUserHeader("")
				}
			}
			if info.AgentsFiles > 0 {
				// One-line stand-in; never render the block itself.
				indicator := session.AgentsLoadedIndicator(info.AgentsFiles)
				if text == "" {
					text = indicator
				} else {
					text = indicator + "\n" + text
				}
			}
		} else if msg.Role == "assistant" {
			if msg.Source == "背景" {
				headerLine = renderProactiveHeader()
			} else if srcLabel != "" {
				headerLine = renderMuseHeaderWithSuffix(" · " + srcLabel)
			} else {
				headerLine = renderMuseHeader(false)
			}
		} else {
			suffix := ""
			if srcLabel != "" {
				suffix = " · " + srcLabel
			}
			headerLine = style.Render(label + suffix)
		}
		if msg.Role == "assistant" && text != "" {
			text = m.renderMarkdown(text)
		} else if msg.Role == "user" && text != "" {
			text = indentMessageBody(text)
		}
		m.lines = append(m.lines, headerLine)
		if text != "" {
			m.lines = append(m.lines, text)
		}
		for _, w := range msg.Widgets {
			m.lines = append(m.lines, statusStyle.Render(session.WidgetSummary(w)))
		}
		for _, l := range session.AttachmentLines(msg.Attachments) {
			m.lines = append(m.lines, statusStyle.Render(l))
		}
		if len(msg.ImageLines) > 0 {
			m.lines = append(m.lines, msg.ImageLines...)
		} else if len(msg.Images) > 0 {
			m.lines = append(m.lines, imageCaptionLines(msg.Images)...)
		}
		for i, l := range msg.PresentationLines {
			m.lines = append(m.lines, renderPresentationLine(l, i))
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
func fetchApprovalsCmd(s *session.GatewaySender) tea.Cmd {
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

// expandMentions notes @path attachments using the shared mention parser.
// Images and binary docs are auto-uploaded via chat.stream items / fs.write;
// normal source files remain lightweight paths for Muse to read via file MCP.
func expandMentions(text string) []string {
	var notes []string
	for _, p := range session.ExtractMentionPaths(text) {
		notes = append(notes, attachInfo(p))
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
	display = session.SanitizeDisplayText(display)
	notes := expandMentions(display)

	autoUploads, skippedSensitive := session.CollectAutoUploadMentions(display, config.CurrentProject())
	var attachPaths []string
	seenAttach := map[string]bool{}
	addAttach := func(p string) {
		key := strings.ToLower(p)
		if !seenAttach[key] {
			seenAttach[key] = true
			attachPaths = append(attachPaths, p)
		}
	}
	for _, p := range m.pendingAttachments {
		addAttach(p)
		notes = append(notes, attachInfo(p)+i18n.T("（上傳）"))
	}
	m.pendingAttachments = nil
	for _, p := range autoUploads {
		addAttach(p)
	}
	for _, sp := range skippedSensitive {
		notes = append(notes, i18n.T("⚠ 跳過敏感檔案（不上傳）: ")+session.SanitizeDisplayText(sp))
	}

	shownDisplay := display
	if shownDisplay == "" && len(attachPaths) > 0 {
		shownDisplay = i18n.T("（送出附件）")
	}

	m.resetScrollToBottom()
	m.lines = append(m.lines, renderUserHeader(""), indentMessageBody(shownDisplay))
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
	full := session.OutgoingMessage(text, false)
	go func() {
		reply, err := sender.SendStreamWithAttachmentsIn(sessionID, full, attachPaths, 600*time.Second,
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

func (m *tuiModel) refresh() {
	content := strings.Join(m.lines, "\n")
	if m.busy || m.stream != "" || len(m.tools) > 0 {
		content += "\n" + renderMuseHeader(m.busy) + "\n"
		for _, t := range m.tools {
			content += renderToolLine(t) + "\n"
		}
		content += indentMessageBody(m.stream)
	}
	if m.approvalActive() {
		content += "\n" + m.approvalBox()
	} else if m.localApprovalActive() {
		content += "\n" + m.localApprovalBox()
	}
	// Last defense: whatever path produced these lines (slash
	// output, shell blocks, errors, labels), no internal marker
	// reaches the screen, selection, or export raw.
	content = session.SanitizeDisplayText(content)
	// Wrap every line to the viewport width so long CJK text,
	// welcome paths, and tool lines wrap instead of being cut off
	// at the right edge. contentLines is the wrapped coordinate
	// space, keeping mouse selection aligned with what's shown.
	if m.view.Width() > 0 {
		var wrapped []string
		for _, l := range strings.Split(content, "\n") {
			wrapped = append(wrapped, wrapLine(l, m.view.Width())...)
		}
		content = strings.Join(wrapped, "\n")
	}
	m.contentLines = strings.Split(content, "\n")
	changed := content != m.lastContent
	wasNear := m.followBottom ||
		isNearBottom(m.view.YOffset(), m.view.TotalLineCount(), m.view.Height())
	oldOffset := m.view.YOffset()
	m.view.SetContent(content)
	total := m.view.TotalLineCount()
	switch {
	case changed && wasNear:
		m.view.GotoBottom()
		m.resetScrollToBottom()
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
		m.refreshJobsControlFromDisk()
		return m, nil
	case jobKilledMsg:
		return m, m.handleJobKilledMsg(msg)
	case jobsControlDataMsg:
		m.handleJobsControlDataMsg(msg)
		return m, nil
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
			m.notice = i18n.T("已從編輯器載入草稿")
			m.noticeTicks = 6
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
		if m.approvalActive() || m.editor.open || m.panel.Open || m.showShortcuts || m.histSearch {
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

func (m *tuiModel) handleTickMsg() tea.Cmd {
	cmds := []tea.Cmd{tickCmd(), auditCmd(), jobsCmd(), fetchLocalApprovalsCmd()}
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
	// idle (60s safety net), faster during warm activity or
	// interrupted turns, exponential backoff on sync errors, plus
	// one-shot post-event debounce if an event arrived before the
	// reply committed to history.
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
	return tea.Batch(cmds...)
}

func (m *tuiModel) handleAuditMsg(msg auditMsg) {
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
			m.recentDiffs = append([]mcp.DiffEntry(nil), msg.diffs[start:]...)
		}
		return
	}
	shown := false
	for _, d := range msg.diffs {
		if !d.At.After(m.lastDiffAt) {
			continue
		}
		m.recordDiffEntry(d)
		if m.diffExpanded {
			m.lines = append(m.lines, toolStyle.Render(i18n.T("  ± 修改檔案 ")+session.SanitizeDisplayText(d.Path)))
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
}

func (m *tuiModel) handleSessionMsg(msg sessionMsg) tea.Cmd {
	if msg.err != nil && msg.action != "init" {
		m.setNotice(i18n.T("session 操作失敗: ") + msg.err.Error())
		m.refresh()
		return nil
	}
	switch msg.action {
	case "list":
		m.knownSessions = msg.list
		items := []panelItem{
			{Label: "default", Desc: i18n.T("回專案 agent（與 hc 共用）"), Action: "/session default"},
			{Label: "main", Desc: i18n.T("主對話"), Action: "/session main"},
			{Label: "new …", Desc: i18n.T("開 sub-agent 實例（接著打名稱）"), Insert: "/session new "},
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
				desc += i18n.T("（目前）")
			}
			items = append(items, panelItem{
				Label: sess.Label(), Desc: desc,
				Action: "/session " + sess.ID, Current: cur,
			})
		}
		m.openPanel(i18n.T("/session 切換 agent 實例"), nil, items, preselect)
	case "init", "switch":
		m.resetScrollToBottom()
		if msg.err != nil {
			// Fall back to main chat rather than blocking the TUI.
			m.sess = session.Session{Title: "main"}
			m.sessReady = true
			if m.scopedEvents != nil {
				m.scopedEvents.setSession("")
			}
			m.lines = append(m.lines, toolStyle.Render(
				i18n.T("專案 session 連接失敗，暫用主對話: ")+msg.err.Error()))
			m.refresh()
			return syncCmd(m.sender, "")
		}
		m.sess = msg.current
		m.sessReady = true
		if m.scopedEvents != nil {
			m.scopedEvents.setSession(msg.current.ID)
		}
		m.setNotice(i18n.T("已切換 session: ") + msg.current.Label())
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
		m.resetOptions()
		m.resetSessionSync(time.Now())
		m.lines = welcomeLinesForWidth(m.sess, true, m.hc, max(m.view.Width(), 40))
		m.updatePlaceholder()
		// Show the tail of history; mark everything seen.
		msgs := msg.history
		if len(msgs) > 20 {
			for _, old := range msgs[:len(msgs)-20] {
				if old.Role == "user" && old.Seq > m.lastUserSeq {
					m.lastUserSeq = old.Seq
				}
				m.seen[old.ID] = true
				m.renderedFP[session.ContentFingerprint(old.Role, old.Text)] = true
				m.maxSyncSeq = max(m.maxSyncSeq, old.Seq)
			}
			msgs = msgs[len(msgs)-20:]
		}
		m.renderSync(msgs)
		if len(msg.history) == 0 {
			m.lines = append(m.lines, statusStyle.Render(i18n.T("  （這個 session 還沒有訊息）")), "")
		}
	}
	m.refresh()
	return nil
}

func (m tuiModel) handleEventWakeMsg(msg eventWakeMsg) (tea.Model, tea.Cmd) {
	if msg.ev.HasPending {
		// approvals.snapshot / approvals.* carry the pending list
		// directly; reuse the approvals handler.
		return m.update(approvalsMsg{pending: msg.ev.Pending})
	}
	if !msg.reconnected && m.sess.ID != "" && msg.ev.SessionID != "" &&
		msg.ev.SessionID != m.sess.ID {
		return m, nil // activity in another session
	}
	now := time.Now()
	if msg.ev.HasModelLock {
		m.modelLocked = msg.ev.ModelLocked
		m.modelLockInfo = session.SanitizeDisplayText(msg.ev.ModelLockInfo)
	}
	if msg.ev.HasSubagentCount {
		m.activeSubagents = msg.ev.ActiveSubagents
	}
	if msg.ev.RemoteStatus != "" || msg.ev.RemoteDetail != "" {
		if label, active := formatRemoteActivity(msg.ev.RemoteStatus, msg.ev.RemoteDetail); active {
			m.remoteActivity = label
			m.remoteActivityAt = now
			m.lastActivityAt = now
		} else {
			m.remoteActivity = ""
			m.remoteActivityAt = time.Time{}
		}
	}
	if msg.ev.StatusOnly && !msg.reconnected {
		return m, nil
	}
	if !m.sessReady {
		return m, nil
	}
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
}

func (m *tuiModel) handleSyncMsg(msg syncMsg) tea.Cmd {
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
			return syncCmd(m.sender, m.sess.ID)
		}
		return nil // stale sync from before a switch/send
	}
	if msg.err != nil {
		m.syncErrCount++
		if !m.syncErrShown {
			m.syncErrShown = true
			m.setNotice(i18n.T("同步暫時失敗，將自動退避重試"))
			m.refresh()
		}
		return nil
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
		return syncCmd(m.sender, m.sess.ID)
	}
	return nil
}

func (m *tuiModel) handleApprovalsMsg(msg approvalsMsg) {
	if msg.err != nil {
		if !m.lastPollError {
			m.approvalErr = msg.err.Error()
		}
		m.lastPollError = true
		return
	}
	m.lastPollError = false
	prevCount := len(msg.pending)
	oldCount := len(m.pending)
	prevID := m.pickerSelectedID
	prevIdx := m.selectedOfficialPendingIndex()
	m.pending = msg.pending
	if len(m.pending) == 0 {
		m.pickerOpen = false
		m.pickerSelectedID = ""
		m.resetApprovalPickerChoice()
	} else {
		found := false
		if prevID != "" {
			for _, a := range m.pending {
				if a.ID == prevID {
					found = true
					break
				}
			}
		}
		if !found {
			nextIdx := prevIdx
			if nextIdx < 0 {
				nextIdx = 0
			}
			if nextIdx >= len(m.pending) {
				nextIdx = len(m.pending) - 1
			}
			m.pickerSelectedID = m.pending[nextIdx].ID
			if !m.deciding {
				m.pickerOpen = true
				m.resetScrollToBottom()
				m.resetApprovalPickerChoice()
				m.comp = completionState{}
				m.layout()
			}
		} else if prevCount != oldCount && !m.pickerOpen && !m.deciding {
			m.pickerOpen = true
			m.pickerOpenedAt = time.Now()
			m.resetScrollToBottom()
			m.comp = completionState{}
			m.layout()
		}
	}
	m.updatePlaceholder()
	m.refresh()
}

func (m *tuiModel) handleReplyMsg(msg replyMsg) tea.Cmd {
	if msg.gen != m.gen || msg.gen <= m.cancelledGen {
		// Esc-interrupted: the reply may still land in history
		// and will show via sync; do not render it twice here.
		return syncCmd(m.sender, m.sess.ID)
	}
	cleanReply := session.SanitizeDisplayText(msg.text)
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
		m.lines = append(m.lines, errorStyle.Render("error: "+session.SanitizeDisplayText(msg.err.Error())))
	}
	m.lines = append(m.lines, "")
	m.stream, m.tools, m.busy = "", nil, false
	m.remoteActivity = ""
	m.remoteActivityAt = time.Time{}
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
	return tea.Batch(cmds...)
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
