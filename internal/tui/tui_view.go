package tui

// TUI rendering layer: full-frame View composition, approval modal box,
// completion menu, shortcut guide body, multiline draft preview, and
// semantic status bar.

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/i18n"
	"muse/internal/session"
)

// approvalInnerWidth computes the wrapped content width inside a rounded
// approval box (border 2 + padding 2 = 4 horizontal cols).
func approvalInnerWidth(w int) int {
	if w <= 0 {
		return 20
	}
	if w < 24 {
		return max(w-4, 1)
	}
	return w - 4
}

// pendingListWindow returns the [start, end) slice of a pending approval list
// centered around selIdx with at most maxRows visible entries.
func pendingListWindow(total, selIdx, maxRows int) (start, end int) {
	if total <= 0 || maxRows <= 0 {
		return 0, 0
	}
	if total <= maxRows {
		return 0, total
	}
	start = selIdx - maxRows/2
	if start < 0 {
		start = 0
	}
	if start+maxRows > total {
		start = total - maxRows
	}
	return start, min(total, start+maxRows)
}

// wrapOptionSegments flows styled option segments onto lines bounded by inner.
func wrapOptionSegments(segments []string, inner int) []string {
	var lines []string
	row := ""
	for _, seg := range segments {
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
	return lines
}

// capApprovalBoxLines renders an approval modal into exactly maxRows terminal
// lines, each truncated to width, keeping the header badge (head[0]) and
// options/confirm/footer (tail) pinned when middle detail must be elided.
func capApprovalBoxLines(head, body, tail []string, width, maxRows int) string {
	if maxRows <= 0 {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	if maxRows <= 2 {
		pickFirst := func(slices ...[]string) string {
			for _, sl := range slices {
				if len(sl) > 0 {
					return sl[0]
				}
			}
			return ""
		}
		line0 := truncateLine(pickFirst(head, body, tail), width)
		if maxRows == 1 {
			return line0
		}
		line1 := ""
		switch {
		case len(tail) > 0:
			line1 = tail[0]
		case len(body) > 0:
			line1 = body[len(body)-1]
		case len(head) > 1:
			line1 = head[1]
		}
		return line0 + "\n" + truncateLine(line1, width)
	}

	innerMax := maxRows - 2
	inner := approvalInnerWidth(width)
	selected := make([]string, 0, innerMax)
	if len(head)+len(body)+len(tail) <= innerMax {
		selected = append(selected, head...)
		selected = append(selected, body...)
		selected = append(selected, tail...)
	} else {
		headKeep := 0
		if len(head) > 0 && innerMax > 0 {
			headKeep = 1
		}
		rem := innerMax - headKeep
		tailKeep := min(len(tail), rem)
		midAvail := rem - tailKeep

		selected = append(selected, head[:headKeep]...)
		if midAvail > 0 {
			mid := make([]string, 0, len(head)-headKeep+len(body))
			if headKeep < len(head) {
				mid = append(mid, head[headKeep:]...)
			}
			mid = append(mid, body...)
			switch {
			case len(mid) <= midAvail:
				selected = append(selected, mid...)
			case midAvail == 1:
				selected = append(selected, subtleStyle.Render("…"))
			default:
				selected = append(selected, mid[:midAvail-1]...)
				selected = append(selected, subtleStyle.Render("…"))
			}
		}
		selected = append(selected, tail[:tailKeep]...)
	}

	bStyle := borderWarnStyle
	dashes := max(width-2, 0)
	out := make([]string, 0, maxRows)
	out = append(out, truncateLine(bStyle.Render("╭"+strings.Repeat("─", dashes)+"╮"), width))
	for i := 0; i < innerMax; i++ {
		line := ""
		if i < len(selected) {
			line = selected[i]
		}
		if inner > 0 {
			c := truncateLine(line, inner)
			if pad := inner - lipgloss.Width(c); pad > 0 {
				c += strings.Repeat(" ", pad)
			}
			out = append(out, truncateLine(bStyle.Render("│")+" "+c+" "+bStyle.Render("│"), width))
		} else {
			out = append(out, truncateLine(bStyle.Render("│")+line+bStyle.Render("│"), width))
		}
	}
	out = append(out, truncateLine(bStyle.Render("╰"+strings.Repeat("─", dashes)+"╯"), width))
	return strings.Join(out, "\n")
}

// approvalBoxSections builds head (badge), body (multi-pending list, title,
// detail), and tail (options, footer) for the active official cloud approval.
func (m *tuiModel) approvalBoxSections(inner int) (head, body, tail []string) {
	selIdx := m.selectedOfficialPendingIndex()
	a := m.pending[selIdx]
	countBadge := i18n.Tf("待確認：官方 %d 件 / 本機 %d 件", len(m.pending), len(m.localPending))
	head = append(head, wrapLine(warnStyle.Render(i18n.T("[官方雲端 · 付款／帳密／對外連線]"))+"  "+subtleStyle.Render(countBadge), inner)...)
	if len(m.pending) > 1 {
		posBadge := i18n.Tf("第 %d / %d 筆", selIdx+1, len(m.pending))
		body = append(body, wrapLine(accentStyle.Render(posBadge), inner)...)
		const maxListRows = 5
		start, end := pendingListWindow(len(m.pending), selIdx, maxListRows)
		summaryCap := max(inner-12, 16)
		for i := start; i < end; i++ {
			item := m.pending[i]
			title := strings.Join(strings.Fields(session.SanitizeDisplayText(item.Title)), " ")
			if r := []rune(title); len(r) > summaryCap {
				title = string(r[:summaryCap-1]) + "…"
			}
			rowText := fmt.Sprintf("%d. %s", i+1, title)
			if i == selIdx {
				body = append(body, wrapLine(selectedRowStyle.Render(" › "+rowText+" "), inner)...)
			} else {
				body = append(body, wrapLine(subtleStyle.Render("   "+rowText), inner)...)
			}
		}
		if start > 0 || end < len(m.pending) {
			body = append(body, wrapLine(subtleStyle.Render(i18n.Tf("   （另有 %d 筆未展開，用 [ / ] 或 PgUp/PgDn 切換）", len(m.pending)-(end-start))), inner)...)
		}
	}
	body = append(body, wrapLine(warnStyle.Render(i18n.T("⚠ 核准請求: "))+accentStyle.Render(session.SanitizeDisplayText(a.Title)), inner)...)
	if m.pickerDetail && a.Detail != "" {
		for _, dl := range strings.Split(session.SanitizeDisplayText(a.Detail), "\n") {
			body = append(body, wrapLine(dl, inner)...)
		}
	}
	segs := make([]string, 0, len(a.Options))
	for i, opt := range a.Options {
		num := fmt.Sprintf("[%d]", i+1)
		if i == m.pickerIdx {
			segs = append(segs, selectedRowStyle.Render(" › "+num+" "+session.SanitizeDisplayText(opt.Label)+" "))
		} else {
			segs = append(segs, optionNumStyle.Render(num)+" "+statusStyle.Render(session.SanitizeDisplayText(opt.Label)))
		}
	}
	tail = append(tail, wrapOptionSegments(segs, inner)...)
	footer := i18n.T("←/→/↑/↓/Tab/Home/End 選 · 1-9 直選 · i/d 細節 · Enter 送出 · Esc 返回/暫收 · F2 重開")
	if len(m.pending) > 1 {
		footer = i18n.T("[/] 或 PgUp/PgDn 切筆（重設選項） · ←/→/Tab/Home/End 選 · 1-9 直選 · i/d 細節 · Enter 送出 · Esc 返回/暫收 · F2 重開")
	}
	tail = append(tail, wrapLine(subtleStyle.Render(footer), inner)...)
	return head, body, tail
}

// approvalBox renders the full un-capped picker: server options, ←/→ + Enter.
// Inner width is capped to the viewport so the border never overflows.
func (m *tuiModel) approvalBox() string {
	inner := max(m.view.Width()-4, 20) // border 2 + padding 2
	head, body, tail := m.approvalBoxSections(inner)
	lines := make([]string, 0, len(head)+len(body)+len(tail))
	lines = append(lines, head...)
	lines = append(lines, body...)
	lines = append(lines, tail...)
	return boxStyle.Width(inner).Render(strings.Join(lines, "\n"))
}

// approvalModeLabel returns the localized lock/pause badge label, if active.
func (m tuiModel) approvalModeLabel() string {
	if m.localPausedUntil != "" {
		return i18n.T("[授權暫停中]")
	}
	if m.localLocked || m.localPolicyStatus == "corrupt" || m.localPolicyStatus == "hash_mismatch" {
		return i18n.T("[授權已鎖定]")
	}
	return ""
}

// pinnedApprovalVisible reports whether an active F2/F3 approval modal should
// render in the pinned slot (overlays always take precedence).
func (m tuiModel) pinnedApprovalVisible() bool {
	return (m.approvalActive() || m.localApprovalActive()) &&
		!m.editor.open && !m.jobMgr.open && !m.panel.Open && !m.showShortcuts
}

func (m tuiModel) activeApprovalSections(inner int) (head, body, tail []string, ok bool) {
	if m.approvalActive() && len(m.pending) > 0 {
		h, b, t := m.approvalBoxSections(inner)
		return h, b, t, true
	}
	if m.localApprovalActive() {
		h, b, t := m.localApprovalBoxSections(inner)
		return h, b, t, true
	}
	return nil, nil, nil, false
}

// pinnedApprovalRows returns the exact terminal rows reserved by the pinned
// approval modal. Must NOT call compMenuRows() or optionMenuRows() (acyclic DAG).
func (m tuiModel) pinnedApprovalRows() int {
	if !m.pinnedApprovalVisible() {
		return 0
	}
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	avail := m.height - chrome - m.queueDockRows() - m.draftRowCount() - 1
	if avail <= 0 {
		return 0
	}
	maxCap := max(m.height/2, 8)
	capRows := min(avail, maxCap)
	head, body, tail, ok := m.activeApprovalSections(approvalInnerWidth(m.width))
	if !ok {
		return 0
	}
	want := len(head) + len(body) + len(tail) + 2
	return max(min(want, capRows), 1)
}

// pinnedApprovalRowRange returns the [start, end) terminal rows of the pinned
// approval modal: below optionMenu and above queueDock. (-1, -1) when hidden.
func (m tuiModel) pinnedApprovalRowRange() (int, int) {
	rows := m.pinnedApprovalRows()
	if rows == 0 {
		return -1, -1
	}
	start := m.bodyTop() + m.view.Height() + m.compMenuRows() + m.optionMenuRows()
	return start, start + rows
}

func (m tuiModel) renderPinnedApproval(width, maxRows int) string {
	if !m.pinnedApprovalVisible() || maxRows <= 0 {
		return ""
	}
	head, body, tail, ok := m.activeApprovalSections(approvalInnerWidth(width))
	if !ok {
		return ""
	}
	return capApprovalBoxLines(head, body, tail, width, maxRows)
}

// completionMenu renders the floating rounded slash/@/submenu card
// above the composer, with category badges and fuzzy match highlight.
func (m tuiModel) completionMenu() string {
	if !m.comp.Open {
		return ""
	}
	if !m.compFramed() {
		return m.completionMenuCompact()
	}
	w := max(m.width, 40)
	innerW := max(w-4, 20) // "│ " + inner + " │"

	// Top border with contextual title + match count.
	title := i18n.T("menu.title.slash")
	switch m.comp.Kind {
	case compFile:
		title = i18n.T("menu.title.file")
	case compArg:
		if m.comp.Title != "" {
			title = "✦ " + m.comp.Title
		} else {
			title = i18n.T("menu.title.options")
		}
	}
	if len(m.comp.Items) > 0 {
		title = i18n.Tf("menu.count", title, len(m.comp.Items))
	}
	topLabel := " " + title + " "
	topRem := max(w-2-2-lipgloss.Width(topLabel), 0)
	topBorder := borderFocusStyle.Render("╭──") + accentStyle.Render(topLabel) +
		borderFocusStyle.Render(strings.Repeat("─", topRem)+"╮")

	var rows []string
	rows = append(rows, truncateLine(topBorder, w))

	if len(m.comp.Items) == 0 {
		emptyMsg := i18n.T("menu.empty.cmd")
		if m.comp.Kind == compFile && m.filesLoading {
			emptyMsg = i18n.T("menu.loading.file")
		} else if m.comp.Kind == compFile {
			emptyMsg = i18n.T("menu.empty.file")
		}
		rows = append(rows, frameMenuCardRow(statusStyle.Render("  "+emptyMsg), innerW))
	} else {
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
			row := renderAlignedMenuRowRich(item.Label, i18n.Category(item.Category), item.Desc, m.comp.Query, colW, i == m.comp.Idx, false, innerW)
			rows = append(rows, frameMenuCardRow(row, innerW))
		}
	}

	hintText := strings.TrimSpace(menuHint(m.comp, max(w-6, 12)))
	hintLabel := " " + hintText + " "
	if lipgloss.Width(hintLabel) > w-4 {
		hintLabel = " " + truncateLine(hintText, max(w-6, 4)) + " "
	}
	botRem := max(w-2-1-lipgloss.Width(hintLabel), 0)
	botBorder := borderStyle.Render("╰─") + subtleStyle.Render(hintLabel) +
		borderStyle.Render(strings.Repeat("─", botRem)+"╯")
	rows = append(rows, truncateLine(botBorder, w))
	return strings.Join(rows, "\n")
}

func frameMenuCardRow(content string, innerW int) string {
	c := truncateLine(content, innerW)
	if pad := innerW - lipgloss.Width(c); pad > 0 {
		c += strings.Repeat(" ", pad)
	}
	return borderStyle.Render("│") + " " + c + " " + borderStyle.Render("│")
}

// completionMenuCompact renders the borderless fallback for tiny terminals.
func (m tuiModel) completionMenuCompact() string {
	var b strings.Builder
	if len(m.comp.Items) == 0 {
		if m.comp.Kind == compFile && m.filesLoading {
			b.WriteString(statusStyle.Render(i18n.T("  載入專案檔案清單…")))
		} else if m.comp.Kind == compFile {
			b.WriteString(statusStyle.Render(i18n.T("  沒有符合的檔案")))
		} else {
			b.WriteString(statusStyle.Render(i18n.T("  沒有符合的指令")))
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
		b.WriteString(renderAlignedMenuRowRich(item.Label, i18n.Category(item.Category), item.Desc, m.comp.Query, colW, i == m.comp.Idx, false, m.width) + "\n")
	}
	b.WriteString(truncateLine(subtleStyle.Render(menuHint(m.comp, m.width)), m.width))
	return b.String()
}

func (m tuiModel) renderShortcutsBody() string {
	lines := shortcutLinesFor(m.effectiveKeybindings())
	h := max(m.view.Height(), 1)
	off := min(max(m.shortcutsOffset, 0), max(len(lines)-h, 0))
	end := min(off+h, len(lines))
	w := m.chatAreaWidth()
	shown := make([]string, 0, h)
	for _, l := range lines[off:end] {
		shown = append(shown, truncateLine(l, w))
	}
	for len(shown) < h {
		shown = append(shown, "")
	}
	return strings.Join(shown, "\n")
}

func (m tuiModel) buildStatusText() string {
	now := time.Now()
	label := effectiveActivityLabel(m.busy, m.stream, m.tools, len(m.pending), m.sessReady,
		recentAuditLabel(m.auditEntries, now, 30*time.Second),
		activeRemoteActivity(m.remoteActivity, m.remoteActivityAt, now))
	status := activityLine(m.busy, label, time.Since(m.busySince), m.activityTick, len(m.queue))
	if m.modelLocked {
		if m.modelLockInfo != "" {
			status += i18n.T(" · 模型鎖定(") + session.SanitizeDisplayText(m.modelLockInfo) + ")"
		} else {
			status += i18n.T(" · 模型鎖定")
		}
	}
	if m.pickerOpen {
		status = i18n.T("核准請求待決定（Esc 關閉、F2 重開）")
	} else if len(m.pending) > 0 {
		status = fmt.Sprintf(i18n.T("%d 個核准請求待處理，按 F2 開啟"), len(m.pending))
	} else if m.localApprovalActive() {
		status = i18n.T("本機授權待決定（Esc 暫收、F3 重開）")
	} else if len(m.localPending) > 0 {
		status = i18n.Tf("%d 個本機授權待處理，按 F3 開啟", len(m.localPending))
	}
	if badge := m.approvalModeLabel(); badge != "" {
		status = badge + " · " + status
	}
	if agents := activeAgentsSummary(m.hc.Agents, os.Getenv("HC_TERMINAL_ID")); agents != "" {
		status += " · " + agents
	}
	if js := runningJobsSummary(m.jobs, now); js != "" {
		status += " · " + js
	}
	if m.activeSubagents > 0 {
		status += fmt.Sprintf(" · subagent %d", m.activeSubagents)
	}
	if m.histSearch {
		match := i18n.T("（無符合）")
		if m.histMatch >= 0 && m.histMatch < len(m.history) {
			match = session.SanitizeDisplayText(session.FirstLine(m.history[m.histMatch]))
		}
		status = fmt.Sprintf(i18n.T("歷史搜尋: %s → %s（↑↓/Ctrl+R 找 · PgUp/PgDn 跳 · Enter 選取 · Esc 取消）"), m.histQuery, match)
	}
	if len(m.pendingAttachments) > 0 {
		status = fmt.Sprintf(i18n.T("附件 %d · "), len(m.pendingAttachments)) + status
	}
	if n := m.composer.LineCount(); n > 1 {
		status = fmt.Sprintf(i18n.T("多行草稿 %d 行 · "), n) + status
	}
	if m.notice != "" {
		status = m.noticeDisplayText() + " · " + status
	}
	if m.newBelow {
		status = i18n.T("↓ 新訊息（End 或點此回到底部） · ") + status
	}
	if m.shellMode {
		status = shellPromptStyle.Render(i18n.T("本機指令模式（!）· Esc 離開")) + " · " + status
	}
	return status
}

func (m tuiModel) renderStatusLeft(status string) string {
	cleanStatus := session.SanitizeDisplayText(status)
	switch {
	case m.shellMode:
		return "  " + cleanStatus
	case m.notice != "":
		return "  " + noticeStyle.Render("● "+cleanStatus)
	case len(m.pending) > 0 || len(m.localPending) > 0 || m.localApprovalActive():
		return "  " + warnStyle.Render("⚠ "+cleanStatus)
	case m.busy:
		return "  " + titleStyle.Render(cleanStatus)
	case m.localPausedUntil != "" || m.localLocked || m.localPolicyStatus == "corrupt" || m.localPolicyStatus == "hash_mismatch":
		return "  " + warnStyle.Render(cleanStatus)
	case m.newBelow:
		return "  " + noticeStyle.Render(cleanStatus)
	default:
		return "  " + renderStatusDot(m.sessReady) + " " + statusStyle.Render(cleanStatus)
	}
}

// padBodyLeft adds horizontal centering margin to each viewport row.
func padBodyLeft(body string, leftPad int) string {
	if leftPad <= 0 {
		return body
	}
	pad := strings.Repeat(" ", leftPad)
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n")
}

// renderFramedComposer wraps rendered composer rows in a rounded border card
// whose stroke color reflects the active Muse mode and shows scroll indicators.
func (m tuiModel) renderFramedComposer(mode string, cr composerRender) []string {
	w := max(m.width, 36)
	innerW := max(w-4, 16)
	bStyle := borderStyle
	tag := ""
	switch mode {
	case "shell":
		bStyle = borderShellStyle
		tag = i18n.T("mode.shell")
	case "approval":
		bStyle = borderWarnStyle
		tag = i18n.T("mode.approval")
	case "busy":
		bStyle = borderBusyStyle
		tag = i18n.T("mode.busy")
	default:
		if m.composer.Focused() {
			bStyle = borderFocusStyle
		}
	}
	if tag == "" && len(m.pendingAttachments) > 0 {
		tag = i18n.Tf("mode.attach", len(m.pendingAttachments))
	} else if tag == "" && m.composer.LineCount() > 1 {
		tag = i18n.Tf("mode.multiline", m.composer.LineCount())
	}
	if cr.HiddenAbove > 0 {
		above := " " + fmt.Sprintf(i18n.T("▲ +%d 行"), cr.HiddenAbove) + " "
		if tag != "" {
			tag = tag + above
		} else {
			tag = above
		}
	}

	var top string
	if tag != "" && w > lipgloss.Width(tag)+6 {
		rem := max(w-2-2-lipgloss.Width(tag), 0)
		top = bStyle.Render("╭──" + tag + strings.Repeat("─", rem) + "╮")
	} else {
		top = bStyle.Render("╭" + strings.Repeat("─", max(w-2, 1)) + "╮")
	}

	wrapRow := func(s string) string {
		c := truncateLine(s, innerW)
		if pad := innerW - lipgloss.Width(c); pad > 0 {
			c += strings.Repeat(" ", pad)
		}
		return bStyle.Render("│") + " " + c + " " + bStyle.Render("│")
	}

	out := make([]string, 0, len(cr.Rows)+2)
	out = append(out, truncateLine(top, w))
	for i, row := range cr.Rows {
		prefix := "  "
		if i == 0 {
			prefix = m.promptGlyph()
		}
		out = append(out, wrapRow(prefix+row))
	}
	var bot string
	if cr.HiddenBelow > 0 {
		below := " " + fmt.Sprintf(i18n.T("▼ +%d 行"), cr.HiddenBelow) + " "
		if w > lipgloss.Width(below)+6 {
			rem := max(w-2-2-lipgloss.Width(below), 0)
			bot = bStyle.Render("╰──" + below + strings.Repeat("─", rem) + "╯")
		} else {
			bot = bStyle.Render("╰" + strings.Repeat("─", max(w-2, 1)) + "╯")
		}
	} else {
		bot = bStyle.Render("╰" + strings.Repeat("─", max(w-2, 1)) + "╯")
	}
	out = append(out, truncateLine(bot, w))
	return out
}

func (m tuiModel) View() tea.View {
	if !m.ready {
		v := tea.NewView("loading...")
		v.AltScreen = true
		v.MouseMode = tea.MouseModeCellMotion
		return v
	}
	header := headerLinesWithMeta(m.sess, m.sessReady, m.hc, m.width, m.git, m.approvalModeLabel())
	for i := range header {
		header[i] = session.SanitizeDisplayText(header[i])
	}
	chatPaneW := m.chatAreaWidth()
	rawBody := applySelectionHighlight(m.view.View(), m.sel, m.view.YOffset(), m.view.Width())
	rawBody = padBodyLeft(rawBody, m.chatLeftOffset())
	body := renderWithScrollbar(
		rawBody,
		max(chatPaneW-scrollbarCols, 10), m.view.Height(),
		m.view.TotalLineCount(), m.view.YOffset())
	if m.editor.open {
		body = m.approvalEditorView()
	} else if m.jobMgr.open {
		body = m.jobManagerView()
	} else if m.panel.Open {
		body = m.panelView()
	} else if m.showShortcuts {
		body = m.renderShortcutsBody()
	}
	if m.sidebarVisible() {
		body = joinSideBySide(body, m.renderSidebar(m.view.Height()), chatPaneW, sidebarWidth, m.view.Height())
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
	if pinRows := m.pinnedApprovalRows(); pinRows > 0 {
		if pin := m.renderPinnedApproval(m.width, pinRows); pin != "" {
			parts = append(parts, pin)
		}
	}
	if dock := m.renderQueueDock(m.width); dock != "" {
		parts = append(parts, dock)
	}
	dividerMode := "idle"
	switch {
	case m.shellMode:
		dividerMode = "shell"
	case len(m.pending) > 0 || len(m.localPending) > 0 || m.localApprovalActive():
		dividerMode = "approval"
	case m.busy:
		dividerMode = "busy"
	}
	compRows := m.composerRows()
	cr := m.composer.Render(m.composerInputWidth(), compRows)
	statusLeft := m.renderStatusLeft(m.buildStatusText())
	keyHints := renderFooterHints(m)
	if m.composerFramed() {
		parts = append(parts, m.renderFramedComposer(dividerMode, cr)...)
		parts = append(parts, renderFooterBar(statusLeft, keyHints, m.width))
	} else {
		div := renderComposerDivider(m.width, dividerMode)
		if cr.HiddenAbove > 0 {
			above := " " + fmt.Sprintf(i18n.T("▲ +%d 行"), cr.HiddenAbove) + " "
			div = truncateLine(subtleStyle.Render(above)+div, m.width)
		}
		parts = append(parts, div)
		for i, row := range cr.Rows {
			prefix := "  "
			if i == 0 {
				prefix = m.promptGlyph()
			}
			parts = append(parts, truncateLine(prefix+row, m.width))
		}
		parts = append(parts, renderFooterBar(statusLeft, keyHints, m.width))
	}
	v := tea.NewView(fitFrame(parts, m.width, m.height))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	if m.composer.Focused() && !m.editor.open && !m.jobMgr.open && !m.panel.Open && !m.showShortcuts && !m.histSearch && !m.approvalActive() && !m.localApprovalActive() {
		firstInputRow := m.height - 1 - len(cr.Rows)
		offsetX := lipgloss.Width(m.promptGlyph())
		if m.composerFramed() {
			firstInputRow-- // bottom border
			offsetX += 2    // "│ "
		}
		cx := min(max(offsetX+cr.CursorCol, 0), max(m.width-1, 0))
		cy := min(max(firstInputRow+cr.CursorRow, 0), max(m.height-1, 0))
		v.Cursor = tea.NewCursor(cx, cy)
	}
	return v
}

func renderFooterHints(m tuiModel) string {
	sep := subtleStyle.Render(" · ")
	switch {
	case m.shellMode:
		keyHints := renderKeyHint("Enter", i18n.T("hint.exec")) + sep +
			renderKeyHint("Esc", i18n.T("hint.exitShell")) + sep +
			renderKeyHint("F1", i18n.T("hint.shortcuts"))
		if m.width >= sidebarMinTerminalWidth {
			keyHints += sep + renderKeyHint("Ctrl+B", i18n.T("hint.sidebar"))
		}
		return keyHints
	case m.busy:
		keyHints := renderKeyHint("Esc", i18n.T("hint.interrupt")) + sep +
			renderKeyHint("Enter", i18n.T("hint.queue"))
		if m.width >= sidebarMinTerminalWidth {
			keyHints += sep + renderKeyHint("Ctrl+B", i18n.T("hint.sidebar"))
		}
		return keyHints
	case m.composer.HasPaste():
		return renderKeyHint("Ctrl+O", i18n.T("hint.expand")) + sep +
			renderKeyHint("Ctrl+S", i18n.T("hint.stash"))
	case !m.composer.HasVisibleContent() && len(m.queue) > 0:
		return renderKeyHint("Esc", i18n.T("hint.retract")) + sep +
			renderKeyHint("?", i18n.T("hint.shortcuts")) + sep +
			renderKeyHint("@", i18n.T("hint.files"))
	case !m.composer.HasVisibleContent() && m.stashedDraft != "":
		return renderKeyHint("Ctrl+S", i18n.T("hint.restore")) + sep +
			renderKeyHint("?", i18n.T("hint.shortcuts")) + sep +
			renderKeyHint("@", i18n.T("hint.files"))
	default:
		keyHints := renderKeyHint("?", i18n.T("hint.shortcuts")) + sep +
			renderKeyHint("/", i18n.T("hint.slash")) + sep +
			renderKeyHint("@", i18n.T("hint.files"))
		if m.width >= sidebarMinTerminalWidth {
			keyHints += sep + renderKeyHint("Ctrl+B", i18n.T("hint.sidebar"))
		}
		return keyHints + sep + renderKeyHint("Esc", i18n.T("hint.interrupt"))
	}
}
