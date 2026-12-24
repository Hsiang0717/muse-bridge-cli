package tui

// Toggleable wide-screen live telemetry sidebar (Ctrl+B or /settings sidebar).
// Shows strictly real Muse runtime state: workspace/session, File MCP,
// Herdr/hc agents, subagent count, background jobs, recent diffs, and
// pending queue/approvals/attachments. Auto-hides below 116 columns.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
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
		m.setNotice(i18n.Tf("sidebar.too_narrow", sidebarMinTerminalWidth, m.width))
		return
	}
	m.sidebarOpen = !m.sidebarOpen
	m.layout()
	m.refresh()
	if m.sidebarOpen {
		m.setNotice(i18n.T("sidebar.opened"))
	} else {
		m.setNotice(i18n.T("sidebar.closed"))
	}
}

func sidebarFileMCPText(st mcp.FileMCPState) string {
	switch {
	case st.Running && st.Daemon:
		return i18n.T("sidebar.mcp.running_daemon")
	case st.Running && st.URL != "":
		return i18n.T("sidebar.mcp.running")
	case st.Running:
		return i18n.T("sidebar.mcp.running_noserve")
	case st.Attempted && strings.Contains(st.Err, "another muse"):
		return i18n.T("sidebar.mcp.busy")
	case st.Attempted:
		return i18n.T("sidebar.mcp.stopped")
	default:
		return i18n.T("sidebar.mcp.idle")
	}
}

func (m tuiModel) renderSidebar(height int) string {
	if height <= 0 {
		return ""
	}
	inner := max(sidebarWidth-3, 12) // "│ " prefix + 1 right margin
	now := time.Now()
	proj := config.CurrentProject()
	mcpState := mcp.GetFileMCPState()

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
	addHead(i18n.T("sidebar.workspace"))
	addRow(accentStyle.Render(projectDisplayName(proj)))
	addRow(subtleStyle.Render(shortenPath(proj, inner)))
	if gb := m.git.badge(); gb != "" {
		addRow(subtleStyle.Render(gb))
	}
	if badge := m.approvalModeLabel(); badge != "" {
		addRow(warnStyle.Render(badge))
	}
	sessText := m.sess.Label()
	if !m.sessReady {
		sessText = i18n.T("header.connecting")
	}
	addRow(renderStatusDot(m.sessReady) + " " + statusStyle.Render(sessText))
	if m.modelLocked {
		lockTxt := i18n.T("status.locked")
		if m.modelLockInfo != "" {
			lockTxt += " (" + session.SanitizeDisplayText(m.modelLockInfo) + ")"
		}
		addRow(warnStyle.Render("🔒 " + lockTxt))
	}

	// 2. CONNECTION
	addHead(i18n.T("sidebar.connection"))
	addRow(renderStatusDot(mcpState.Running) + " " + statusStyle.Render(sidebarFileMCPText(mcpState)))
	addRow(renderStatusDot(m.hc.Found) + " " + statusStyle.Render("Herdr/"+m.hc.Text(false)))
	if agents := activeAgentsSummary(m.hc.Agents, os.Getenv("HC_TERMINAL_ID")); agents != "" {
		addRow(subtleStyle.Render(i18n.T("sidebar.collab")) + statusStyle.Render(agents))
	}
	if m.activeSubagents > 0 {
		addRow(pillAccentStyle.Render(fmt.Sprintf("⚡ subagent %d", m.activeSubagents)))
	}

	// 3. PENDING / QUEUE (only when active)
	if len(m.pending) > 0 || len(m.localPending) > 0 || len(m.queue) > 0 || len(m.pendingAttachments) > 0 {
		addHead(i18n.T("sidebar.pending"))
		if len(m.pending) > 0 {
			addRow(warnStyle.Render(i18n.Tf("sidebar.approvals", len(m.pending))))
		}
		if len(m.localPending) > 0 {
			addRow(warnStyle.Render(i18n.Tf("⚠ 本機授權 %d（F3）", len(m.localPending))))
		}
		if len(m.queue) > 0 {
			addRow(noticeStyle.Render(i18n.Tf("sidebar.queue", len(m.queue))))
		}
		if len(m.pendingAttachments) > 0 {
			addRow(statusStyle.Render(i18n.Tf("sidebar.attachments", len(m.pendingAttachments))))
		}
	}

	// 4. JOBS
	addHead(i18n.T("sidebar.jobs") + " " + subtleStyle.Render("/jobs"))
	if len(m.jobs) == 0 {
		addRow(subtleStyle.Render(i18n.T("sidebar.no_jobs")))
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
			addRow(subtleStyle.Render(i18n.Tf("sidebar.more_jobs", len(m.jobs)-shown)))
		}
	}

	// 5. RECENT EDITS
	addHead(i18n.T("sidebar.edits") + " " + subtleStyle.Render("/diff"))
	if len(m.recentDiffs) == 0 {
		addRow(subtleStyle.Render(i18n.T("sidebar.no_edits")))
	} else {
		n := len(m.recentDiffs)
		start := max(n-4, 0)
		for i := n - 1; i >= start; i-- {
			d := m.recentDiffs[i]
			add, del := mcp.DiffStats(d.Lines)
			name := filepath.Base(session.SanitizeDisplayText(d.Path))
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
