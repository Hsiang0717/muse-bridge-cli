package main

// Toggleable wide-screen live telemetry sidebar (Ctrl+B or /sidebar).
// Shows strictly real Muse runtime state: workspace/session, File MCP,
// Herdr/hc agents, subagent count, background jobs, recent diffs, and
// pending queue/approvals/attachments. Auto-hides below 116 columns.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

const (
	sidebarMinTerminalWidth = 116
	sidebarWidth            = 30 // includes 1-col left divider + 1-col padding
)

func (m tuiModel) sidebarVisible() bool {
	return m.sidebarOpen && m.width >= sidebarMinTerminalWidth
}

func (m *tuiModel) toggleSidebar() {
	if !m.sidebarOpen && m.width > 0 && m.width < sidebarMinTerminalWidth {
		m.setNotice(fmt.Sprintf("終端寬度需 >= %d 欄才可展開側欄（目前 %d）", sidebarMinTerminalWidth, m.width))
		return
	}
	m.sidebarOpen = !m.sidebarOpen
	m.layout()
	m.refresh()
	if m.sidebarOpen {
		m.setNotice("側欄已展開（Ctrl+B 收合）")
	} else {
		m.setNotice("側欄已收合")
	}
}

func (m tuiModel) renderSidebar(height int) string {
	if height <= 0 {
		return ""
	}
	inner := max(sidebarWidth-3, 12) // "│ " prefix + 1 right margin
	now := time.Now()
	proj := currentProject()
	mcpOK := getFileMCPState().Running

	var rows []string
	addHead := func(title string) {
		if len(rows) > 0 {
			rows = append(rows, "")
		}
		rows = append(rows, sidebarTitleStyle.Render(title))
	}
	addRow := func(s string) {
		rows = append(rows, truncateLine(s, inner))
	}

	// 1. WORKSPACE
	addHead("工作區")
	addRow(accentStyle.Render(projectDisplayName(proj)))
	addRow(subtleStyle.Render(shortenPath(proj, inner)))
	sessText := m.sess.label()
	if !m.sessReady {
		sessText = "連接中…"
	}
	addRow(renderStatusDot(m.sessReady) + " " + statusStyle.Render(sessText))
	if m.modelLocked {
		lockTxt := "模型鎖定"
		if m.modelLockInfo != "" {
			lockTxt += " (" + sanitizeDisplayText(m.modelLockInfo) + ")"
		}
		addRow(warnStyle.Render("🔒 " + lockTxt))
	}

	// 2. RUNTIME
	addHead("連線狀態")
	addRow(renderStatusDot(mcpOK) + " " + statusStyle.Render(fileMCPStatusText(false)))
	addRow(renderStatusDot(m.hc.Found) + " " + statusStyle.Render("Herdr/"+m.hc.text(false)))
	if agents := activeAgentsSummary(m.hc.Agents, os.Getenv("HC_TERMINAL_ID")); agents != "" {
		addRow(subtleStyle.Render("協作: ") + statusStyle.Render(agents))
	}
	if m.activeSubagents > 0 {
		addRow(pillAccentStyle.Render(fmt.Sprintf("⚡ subagent %d", m.activeSubagents)))
	}

	// 3. PENDING / QUEUE (only when active)
	if len(m.pending) > 0 || len(m.queue) > 0 || len(m.pendingAttachments) > 0 {
		addHead("待處理")
		if len(m.pending) > 0 {
			addRow(warnStyle.Render(fmt.Sprintf("⚠ 待核准 %d（F2）", len(m.pending))))
		}
		if len(m.queue) > 0 {
			addRow(noticeStyle.Render(fmt.Sprintf("↳ 佇列 %d 則", len(m.queue))))
		}
		if len(m.pendingAttachments) > 0 {
			addRow(statusStyle.Render(fmt.Sprintf("📎 附件 %d 個", len(m.pendingAttachments))))
		}
	}

	// 4. JOBS
	addHead("背景任務 " + subtleStyle.Render("/jobs"))
	if len(m.jobs) == 0 {
		addRow(subtleStyle.Render("無背景任務"))
	} else {
		shown := min(len(m.jobs), 4)
		for i := 0; i < shown; i++ {
			j := m.jobs[i]
			lbl := j.Label
			if lbl == "" {
				lbl = j.ID
			}
			icon := jobStatusIcon(j.Status)
			iconStyle := subtleStyle
			switch j.Status {
			case "running":
				iconStyle = successStyle
			case "failed", "interrupted", "killed", "timeout":
				iconStyle = errorStyle
			}
			addRow(iconStyle.Render(icon) + " " + statusStyle.Render(lbl) + subtleStyle.Render(" "+j.elapsed(now).String()))
		}
		if len(m.jobs) > shown {
			addRow(subtleStyle.Render(fmt.Sprintf("… 還有 %d 個任務", len(m.jobs)-shown)))
		}
	}

	// 5. RECENT EDITS
	addHead("近期修改 " + subtleStyle.Render("/diff"))
	if len(m.recentDiffs) == 0 {
		addRow(subtleStyle.Render("尚無近期檔案變更"))
	} else {
		n := len(m.recentDiffs)
		start := max(n-4, 0)
		for i := n - 1; i >= start; i-- {
			d := m.recentDiffs[i]
			add, del := diffStats(d.Lines)
			name := filepath.Base(sanitizeDisplayText(d.Path))
			addRow(statusStyle.Render(name) + " " +
				successStyle.Render(fmt.Sprintf("+%d", add)) + " " +
				errorStyle.Render(fmt.Sprintf("-%d", del)))
		}
	}

	// Pad or trim to exact height with vertical hairline divider.
	div := borderStyle.Render("│") + " "
	out := make([]string, height)
	for i := 0; i < height; i++ {
		cell := ""
		if i < len(rows) {
			cell = truncateLine(rows[i], inner)
		}
		if pad := inner - lipgloss.Width(cell); pad > 0 {
			cell += strings.Repeat(" ", pad)
		}
		out[i] = div + cell + " "
	}
	return strings.Join(out, "\n")
}

// joinSideBySide combines left (chatW cols) and right (sideW cols)
// line by line for height rows without exceeding total width.
func joinSideBySide(left, right string, leftW, rightW, height int) string {
	lLines := strings.Split(left, "\n")
	rLines := strings.Split(right, "\n")
	out := make([]string, height)
	for i := 0; i < height; i++ {
		l := ""
		if i < len(lLines) {
			l = truncateLine(lLines[i], leftW)
		}
		if pad := leftW - lipgloss.Width(l); pad > 0 {
			l += strings.Repeat(" ", pad)
		}
		r := ""
		if i < len(rLines) {
			r = truncateLine(rLines[i], rightW)
		}
		out[i] = l + r
	}
	return strings.Join(out, "\n")
}
