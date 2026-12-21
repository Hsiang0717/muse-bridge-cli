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
		m.setNotice(trf("sidebar.too_narrow", sidebarMinTerminalWidth, m.width))
		return
	}
	m.sidebarOpen = !m.sidebarOpen
	m.layout()
	m.refresh()
	if m.sidebarOpen {
		m.setNotice(tr("sidebar.opened"))
	} else {
		m.setNotice(tr("sidebar.closed"))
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
	addHead(tr("sidebar.workspace"))
	addRow(accentStyle.Render(projectDisplayName(proj)))
	addRow(subtleStyle.Render(shortenPath(proj, inner)))
	sessText := m.sess.label()
	if !m.sessReady {
		sessText = tr("header.connecting")
	}
	addRow(renderStatusDot(m.sessReady) + " " + statusStyle.Render(sessText))
	if m.modelLocked {
		lockTxt := tr("status.locked")
		if m.modelLockInfo != "" {
			lockTxt += " (" + sanitizeDisplayText(m.modelLockInfo) + ")"
		}
		addRow(warnStyle.Render("🔒 " + lockTxt))
	}

	// 2. CONNECTION
	addHead(tr("sidebar.connection"))
	addRow(renderStatusDot(mcpOK) + " " + statusStyle.Render(fileMCPStatusText(false)))
	addRow(renderStatusDot(m.hc.Found) + " " + statusStyle.Render("Herdr/"+m.hc.text(false)))
	if agents := activeAgentsSummary(m.hc.Agents, os.Getenv("HC_TERMINAL_ID")); agents != "" {
		addRow(subtleStyle.Render(tr("sidebar.collab")) + statusStyle.Render(agents))
	}
	if m.activeSubagents > 0 {
		addRow(pillAccentStyle.Render(fmt.Sprintf("⚡ subagent %d", m.activeSubagents)))
	}

	// 3. PENDING / QUEUE (only when active)
	if len(m.pending) > 0 || len(m.queue) > 0 || len(m.pendingAttachments) > 0 {
		addHead(tr("sidebar.pending"))
		if len(m.pending) > 0 {
			addRow(warnStyle.Render(trf("sidebar.approvals", len(m.pending))))
		}
		if len(m.queue) > 0 {
			addRow(noticeStyle.Render(trf("sidebar.queue", len(m.queue))))
		}
		if len(m.pendingAttachments) > 0 {
			addRow(statusStyle.Render(trf("sidebar.attachments", len(m.pendingAttachments))))
		}
	}

	// 4. JOBS
	addHead(tr("sidebar.jobs") + " " + subtleStyle.Render("/jobs"))
	if len(m.jobs) == 0 {
		addRow(subtleStyle.Render(tr("sidebar.no_jobs")))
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
			addRow(subtleStyle.Render(trf("sidebar.more_jobs", len(m.jobs)-shown)))
		}
	}

	// 5. RECENT EDITS
	addHead(tr("sidebar.edits") + " " + subtleStyle.Render("/diff"))
	if len(m.recentDiffs) == 0 {
		addRow(subtleStyle.Render(tr("sidebar.no_edits")))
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
