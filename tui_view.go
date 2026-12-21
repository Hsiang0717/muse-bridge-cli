package main

// TUI rendering layer: full-frame View composition, approval modal box,
// completion menu, shortcut guide body, multiline draft preview, and
// semantic status bar.

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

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

func (m tuiModel) renderShortcutsBody() string {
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
			status += " · 模型鎖定(" + sanitizeDisplayText(m.modelLockInfo) + ")"
		} else {
			status += " · 模型鎖定"
		}
	}
	if m.pickerOpen {
		status = "核准請求待決定（Esc 關閉、F2 重開）"
	} else if len(m.pending) > 0 {
		status = fmt.Sprintf("%d 個核准請求待處理，按 F2 開啟", len(m.pending))
	}
	if agents := agentsSummary(m.hc.Agents); agents != "" {
		status += " · " + agents
	}
	if js := runningJobsSummary(m.jobs, now); js != "" {
		status += " · " + js
	}
	if m.activeSubagents > 0 {
		status += fmt.Sprintf(" · subagent %d", m.activeSubagents)
	}
	if m.histSearch {
		match := "（無符合）"
		if m.histMatch >= 0 && m.histMatch < len(m.history) {
			match = sanitizeDisplayText(firstLine(m.history[m.histMatch]))
		}
		status = fmt.Sprintf("歷史搜尋: %s → %s（↑↓/Ctrl+R 找 · PgUp/PgDn 跳 · Enter 選取 · Esc 取消）", m.histQuery, match)
	}
	if len(m.pendingAttachments) > 0 {
		status = fmt.Sprintf("附件 %d · ", len(m.pendingAttachments)) + status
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
	return status
}

func (m tuiModel) renderStatusLeft(status string) string {
	cleanStatus := sanitizeDisplayText(status)
	switch {
	case m.shellMode:
		return "  " + cleanStatus
	case m.notice != "":
		return "  " + noticeStyle.Render("● "+cleanStatus)
	case len(m.pending) > 0:
		return "  " + warnStyle.Render("⚠ "+cleanStatus)
	case m.busy:
		return "  " + titleStyle.Render(cleanStatus)
	case m.newBelow:
		return "  " + noticeStyle.Render(cleanStatus)
	default:
		return "  " + renderStatusDot(m.sessReady) + " " + statusStyle.Render(cleanStatus)
	}
}

func (m tuiModel) renderDraftSection() []string {
	n := len(m.multiLines)
	if n == 0 || !m.hasDraft() {
		return nil
	}
	shown := m.multiLines
	hidden := 0
	if n > draftVisibleLines {
		hidden = n - (draftVisibleLines - 1)
		shown = m.multiLines[n-(draftVisibleLines-1):]
	}
	out := make([]string, 0, len(shown)+1)
	if hidden > 0 {
		out = append(out, truncateLine(subtleStyle.Render(
			fmt.Sprintf("  …（多行草稿前 %d 行）", hidden)), m.width))
	}
	for _, dl := range shown {
		out = append(out, truncateLine(statusStyle.Render("  "+dl), m.width))
	}
	return out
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
		body = m.renderShortcutsBody()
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
	parts = append(parts, m.renderDraftSection()...)
	inputLine := strings.Split(m.input.View(), "\n")[0]
	statusLeft := m.renderStatusLeft(m.buildStatusText())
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
