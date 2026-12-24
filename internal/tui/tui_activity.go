package tui

import (
	"fmt"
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

// Live activity display: what Muse is doing right now, for the
// user watching the TUI. Sources, in order of evidence:
//   - TUI state (busy/stream/tools/pending approvals/queue)
//   - file MCP audit log tail (muse-audit.log): real local
//     evidence of read/edit/write/exec/hc calls with timestamps,
//     including work triggered from hc/other sessions
//   - hc ls agent statuses (idle/working/blocked per terminal)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func spinnerFrame(tick int) string {
	if tick < 0 {
		tick = 0
	}
	return spinnerFrames[tick%len(spinnerFrames)]
}

// activityLabel derives the current activity text from TUI state.
// Pure function for tests.
func activityLabel(busy bool, stream string, tools []string, pending int, sessReady bool, lastAudit string) string {
	return effectiveActivityLabel(busy, stream, tools, pending, sessReady, lastAudit, "")
}

const remoteActivityTTL = 45 * time.Second

// formatRemoteActivity converts upstream agent.status / task.status /
// sessions.updated status fields into a short localized status label.
func formatRemoteActivity(status, detail string) (string, bool) {
	st := strings.ToLower(strings.TrimSpace(status))
	switch st {
	case "idle", "ready", "done", "completed", "finished", "failed", "error", "cancelled", "canceled", "stopped", "online", "offline", "pending_init":
		return "", false
	}

	var label string
	switch st {
	case "thinking", "planning":
		label = i18n.T("雲端思考中")
	case "tool", "executing":
		label = i18n.T("雲端執行工具")
	case "streaming":
		label = i18n.T("雲端串流中")
	case "queued", "pending":
		label = i18n.T("雲端排隊中")
	case "waiting":
		label = i18n.T("雲端等待中")
	case "waiting_for_subagents":
		label = i18n.T("等待 subagent")
	case "responding":
		label = i18n.T("雲端回覆中")
	case "running", "working", "in_progress", "busy", "started", "active":
		label = i18n.T("雲端處理中")
	case "":
		label = ""
	default:
		label = i18n.T("雲端 ") + session.SanitizeDisplayText(st)
	}

	cleanDetail := strings.Join(strings.Fields(session.SanitizeDisplayText(detail)), " ")
	if r := []rune(cleanDetail); len(r) > 40 {
		cleanDetail = string(r[:40]) + "…"
	}
	if cleanDetail != "" {
		if label == "" {
			return i18n.T("雲端處理中：") + cleanDetail, true
		}
		return label + i18n.T("：") + cleanDetail, true
	}
	if label == "" {
		return "", false
	}
	return label, true
}

func activeRemoteActivity(label string, at, now time.Time) string {
	if label == "" || at.IsZero() || now.Sub(at) > remoteActivityTTL {
		return ""
	}
	return label
}

func effectiveActivityLabel(busy bool, stream string, tools []string, pending int, sessReady bool, lastAudit, remoteActivity string) string {
	switch {
	case pending > 0:
		return i18n.T("等待核准")
	case busy && len(tools) > 0:
		return tools[len(tools)-1]
	case busy && stream != "":
		return i18n.T("串流回覆中")
	case busy && lastAudit != "":
		return lastAudit
	case busy && remoteActivity != "":
		return remoteActivity
	case busy:
		return i18n.T("思考中")
	case !sessReady:
		return i18n.T("連接 session 中")
	case remoteActivity != "":
		return remoteActivity
	default:
		return i18n.T("就緒")
	}
}

func formatElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

// activityLine renders the status segment: spinner + label +
// elapsed while busy, plain label otherwise, plus queue count.
func activityLine(busy bool, label string, elapsed time.Duration, tick, queue int) string {
	var s string
	if busy {
		s = spinnerFrame(tick) + " " + label + " " + formatElapsed(elapsed)
	} else {
		s = label
	}
	if queue > 0 {
		s += fmt.Sprintf(i18n.T(" · 佇列 %d"), queue)
	}
	return s
}

// --- audit log feed ---

type auditEntry struct {
	At     time.Time
	Tool   string
	Target string
	OK     bool
}

// parseAuditLine parses "RFC3339 tool [target] ok|error: ...".
// Old lines have no target. Returns ok=false for other lines
// (update/restart entries share the log).
func parseAuditLine(line string) (auditEntry, bool) {
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return auditEntry{}, false
	}
	at, err := time.Parse(time.RFC3339, fields[0])
	if err != nil {
		return auditEntry{}, false
	}
	tool := fields[1]
	if !strings.HasPrefix(tool, "muse.") && !strings.HasPrefix(tool, "herdr.") {
		return auditEntry{}, false
	}
	rest := fields[2:]
	e := auditEntry{At: at, Tool: tool, OK: true}
	// status is last: "ok" or "error:" ...
	if rest[len(rest)-1] == "ok" {
		e.Target = strings.Join(rest[:len(rest)-1], " ")
	} else {
		e.OK = false
		for i, f := range rest {
			if f == "error:" {
				e.Target = strings.Join(rest[:i], " ")
				break
			}
		}
	}
	return e, true
}

func auditToolLabel(tool, target string) string {
	verb := map[string]string{
		"muse.read":  i18n.T("讀取檔案"),
		"muse.edit":  i18n.T("修改檔案"),
		"muse.write": i18n.T("寫入檔案"),
		"muse.exec":  i18n.T("執行指令"),
		"muse.job":   i18n.T("管理任務"),
		"herdr.hc":   i18n.T("hc 傳訊"),
	}[tool]
	if verb == "" {
		verb = tool
	}
	if target != "" {
		return verb + " " + target
	}
	return verb
}

// readAuditTail returns the last n audit entries from the log
// beside the exe, reading only the tail of the file.
func readAuditTail(dir string, n int) []auditEntry {
	f, err := os.Open(filepath.Join(dir, "muse-audit.log"))
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	const tailBytes = 64 << 10
	start := info.Size() - tailBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && len(buf) == 0 {
		return nil
	}
	var entries []auditEntry
	for _, line := range strings.Split(string(buf), "\n") {
		if e, ok := parseAuditLine(strings.TrimSpace(line)); ok {
			entries = append(entries, e)
		}
	}
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}
	return entries
}

// recentAuditLabel is the newest audit activity if it happened
// within the window (so stale entries don't claim Muse is busy).
func recentAuditLabel(entries []auditEntry, now time.Time, window time.Duration) string {
	if len(entries) == 0 {
		return ""
	}
	last := entries[len(entries)-1]
	if now.Sub(last.At) > window || last.At.After(now.Add(time.Minute)) {
		return ""
	}
	return auditToolLabel(last.Tool, last.Target)
}

type auditMsg struct {
	entries []auditEntry
	diffs   []mcp.DiffEntry
}

func auditCmd() tea.Cmd {
	return func() tea.Msg {
		return auditMsg{entries: readAuditTail(config.MuseHomeDir(), 5), diffs: mcp.ReadDiffTail(config.MuseHomeDir(), 5)}
	}
}

// fast tick for spinner/elapsed while busy (250ms); the 2s tick
// keeps its sync/placeholder cadence untouched.
type activityTickMsg struct{}

func activityTickCmd() tea.Cmd {
	return tea.Tick(250*time.Millisecond, func(time.Time) tea.Msg {
		return activityTickMsg{}
	})
}

// activeAgentsSummary formats only non-self Herdr agents that are
// currently active (working/blocked/error), filtering out idle
// background daemons (like muse:idle) and the current TUI terminal.
func activeAgentsSummary(agents []session.HCAgent, selfAddr string) string {
	if len(agents) == 0 {
		return ""
	}
	var parts []string
	for _, a := range agents {
		if selfAddr != "" && (a.Address == selfAddr || a.Name == selfAddr) {
			continue
		}
		var stLabel string
		switch strings.ToLower(strings.TrimSpace(a.Status)) {
		case "working", "running", "busy":
			stLabel = i18n.T("agent.working")
		case "blocked":
			stLabel = i18n.T("agent.blocked")
		case "error", "failed":
			stLabel = i18n.T("agent.error")
		default:
			continue // hide idle / done / live quiescent peers
		}
		parts = append(parts, a.Name+" "+stLabel)
	}
	return strings.Join(parts, " · ")
}
