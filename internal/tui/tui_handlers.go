package tui

// Sync message rendering, shell block formatting, outbound submission,
// and typed Bubble Tea message handlers for the main chat view.

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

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
		cmds = append(cmds, hcStatusCmd(), gitStatusCmd(config.CurrentProject()))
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
		m.layout()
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
		} else if prevCount != oldCount && (m.pickerOpen || m.localApprovalActive()) {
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
		m.layout()
		if c := m.submitText(next); c != nil {
			cmds = append(cmds, c)
		}
	}
	return tea.Batch(cmds...)
}
