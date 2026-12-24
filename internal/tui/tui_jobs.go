package tui

// TUI background-job visibility: long-running jobs (job_start /
// auto-detached exec) run in the daemon, not the TUI process, so the
// TUI reads the persisted store (MUSE_HOME/jobs/jobs.json) on its 2s
// tick. The status bar shows running jobs; /jobs opens a panel list
// and Enter on a job shows its log tail, refreshed while open.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

type tuiJob struct {
	ID            string
	Mode          string
	Label         string
	Command       string
	Reason        string
	Scope         string
	Risk          string
	Expected      string
	JobName       string
	Params        map[string]string
	Cwd           string
	PolicyHash    string
	ApprovalID    string
	OpHash        string
	Project       string
	Status        string
	PID           int
	ExitCode      *int
	StartedAt     time.Time
	FinishedAt    time.Time
	LogPath       string
	LogBytes      int64
	Truncated     bool
	Stalled       bool
	NotifyStatus  string
	NotifyError   string
	NotifySession string
}

type jobsMsg struct{ jobs []tuiJob }

func jobsCmd() tea.Cmd {
	return func() tea.Msg { return jobsMsg{jobs: readTUIJobs(config.MuseHomeDir())} }
}

// readTUIJobs loads the persisted job store; missing/corrupt store
// yields no jobs (the daemon recreates it). Running jobs first,
// then most recently started; capped so the panel stays scannable.
func readTUIJobs(home string) []tuiJob {
	data, err := os.ReadFile(filepath.Join(home, "jobs", mcp.JobStoreFileName))
	if err != nil {
		return nil
	}
	var store mcp.PersistedJobStore
	if json.Unmarshal(data, &store) != nil {
		return nil
	}
	jobs := make([]tuiJob, 0, len(store.Jobs))
	for _, p := range store.Jobs {
		j := tuiJob{
			ID: p.JobID, Mode: p.Mode, Label: p.Label,
			Command: p.Command, Reason: p.Reason, Scope: p.Scope, Risk: p.Risk, Expected: p.Expected,
			JobName: p.JobName, Params: p.Params,
			Cwd: p.Cwd, PolicyHash: p.PolicyHash, ApprovalID: p.ApprovalID, OpHash: p.OpHash,
			Project: p.Project, Status: p.Status, PID: p.PID,
			ExitCode: p.ExitCode, LogPath: p.LogPath, LogBytes: p.LogBytes,
			Truncated: p.Truncated, Stalled: p.Stalled,
			NotifyStatus: p.NotifyStatus, NotifyError: p.NotifyError, NotifySession: p.NotifySession,
		}
		j.StartedAt, _ = time.Parse(time.RFC3339, p.StartedAt)
		j.FinishedAt, _ = time.Parse(time.RFC3339, p.FinishedAt)
		// Log size on disk is fresher than the persisted snapshot
		// while a job is still writing.
		if fi, err := os.Stat(p.LogPath); err == nil {
			j.LogBytes = fi.Size()
		}
		jobs = append(jobs, j)
	}
	sort.SliceStable(jobs, func(i, k int) bool {
		ri, rk := jobs[i].Status == "running", jobs[k].Status == "running"
		if ri != rk {
			return ri
		}
		return jobs[i].StartedAt.After(jobs[k].StartedAt)
	})
	if len(jobs) > 50 {
		jobs = jobs[:50]
	}
	return jobs
}

func (j tuiJob) elapsed(now time.Time) time.Duration {
	end := j.FinishedAt
	if end.IsZero() || j.Status == "running" {
		end = now
	}
	if j.StartedAt.IsZero() || end.Before(j.StartedAt) {
		return 0
	}
	return end.Sub(j.StartedAt).Round(time.Second)
}

func jobStatusIcon(status string) string {
	switch status {
	case "running":
		return "▶"
	case "queued":
		return "⏳"
	case "done":
		return "✓"
	case "failed", "interrupted", "killed", "timeout":
		return "✗"
	case "stalled":
		return "⚠"
	default:
		return "·"
	}
}

// parsedJobEvent holds fields extracted from a [MUSE-JOB-EVENT]
// system wake-up message produced by mcp_jobs.go.
type parsedJobEvent struct {
	JobID    string
	Status   string
	Exit     string
	Duration string
	Project  string
	Label    string
	Tail     string
}

const jobEventTailMaxRunes = 80

// parseMuseJobEvent detects and parses a [MUSE-JOB-EVENT] line,
// tolerating an optional leading AGENTS.md indicator line.
func parseMuseJobEvent(text string) (parsedJobEvent, bool) {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	evLine := ""
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "[MUSE-JOB-EVENT]") {
			evLine = t
			break
		}
		// Allow an optional leading AGENTS.md indicator line.
		if i == 0 && strings.HasPrefix(t, "[AGENTS.md ") {
			continue
		}
		return parsedJobEvent{}, false
	}
	if evLine == "" {
		return parsedJobEvent{}, false
	}
	head, tail, _ := strings.Cut(evLine, " | tail: ")
	head = strings.TrimSpace(strings.TrimPrefix(head, "[MUSE-JOB-EVENT]"))
	var ev parsedJobEvent
	for _, tok := range strings.Fields(head) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch k {
		case "job":
			ev.JobID = v
		case "status":
			ev.Status = v
		case "exit":
			ev.Exit = v
		case "duration":
			ev.Duration = v
		case "project":
			ev.Project = v
		case "label":
			ev.Label = v
		}
	}
	ev.Tail = strings.TrimSpace(tail)
	return ev, true
}

func (e parsedJobEvent) displayLabel() string {
	if e.Label != "" {
		return e.Label
	}
	return e.JobID
}

// formatJobEventSummary renders one compact summary line for a
// parsed [MUSE-JOB-EVENT]: job, exit, duration, and truncated tail.
func formatJobEventSummary(e parsedJobEvent) string {
	var parts []string
	if e.JobID != "" {
		parts = append(parts, "job="+e.JobID)
	}
	if e.Exit != "" && e.Exit != "-" {
		parts = append(parts, "exit "+e.Exit)
	}
	if e.Duration != "" {
		parts = append(parts, e.Duration)
	}
	if e.Tail != "" {
		t := e.Tail
		if r := []rune(t); len(r) > jobEventTailMaxRunes {
			t = string(r[:jobEventTailMaxRunes]) + "…"
		}
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		return e.Status
	}
	return strings.Join(parts, " · ")
}

// parsedApprovalEvent holds fields extracted from a [MUSE-APPROVAL-EVENT]
// wake-up message produced by internal/mcp/approval_engine.go.
type parsedApprovalEvent struct {
	ID       string
	State    string
	Decision string
	Tool     string
	Risk     string
	Project  string
	JobID    string
	GrantID  string
	Error    string
}

// parseMuseApprovalEvent detects and parses a [MUSE-APPROVAL-EVENT] line from
// raw message text (before SanitizeDisplay strips it). Tolerates an optional
// leading AGENTS.md indicator line.
func parseMuseApprovalEvent(rawText string) (parsedApprovalEvent, bool) {
	lines := strings.Split(strings.TrimSpace(rawText), "\n")
	evLine := ""
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "[MUSE-APPROVAL-EVENT]") {
			evLine = t
			break
		}
		if i == 0 && strings.HasPrefix(t, "[AGENTS.md ") {
			continue
		}
		return parsedApprovalEvent{}, false
	}
	if evLine == "" {
		return parsedApprovalEvent{}, false
	}
	head, _, _ := strings.Cut(evLine, " | ")
	head = strings.TrimSpace(strings.TrimPrefix(head, "[MUSE-APPROVAL-EVENT]"))
	var ev parsedApprovalEvent
	if idx := strings.Index(head, " error="); idx >= 0 {
		ev.Error = strings.TrimSpace(head[idx+len(" error="):])
		head = strings.TrimSpace(head[:idx])
	}
	for _, tok := range strings.Fields(head) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch k {
		case "id":
			ev.ID = v
		case "state":
			ev.State = v
		case "decision":
			ev.Decision = v
		case "tool":
			ev.Tool = v
		case "risk":
			ev.Risk = v
		case "project":
			ev.Project = v
		case "job_id":
			ev.JobID = v
		case "grant_id":
			ev.GrantID = v
		}
	}
	return ev, true
}

func (e parsedApprovalEvent) displayLabel() string {
	switch e.State {
	case "executing":
		return i18n.T("本機授權已自動執行")
	case "approved_once":
		return i18n.T("本機授權已核准")
	case "denied":
		return i18n.T("本機授權已拒絕")
	case "expired":
		if e.Decision == "exec_window_expired" {
			return i18n.T("本機授權執行逾時")
		}
		return i18n.T("本機授權已逾時")
	case "exec_failed":
		return i18n.T("本機授權啟動失敗")
	default:
		return i18n.T("本機授權事件")
	}
}

func (e parsedApprovalEvent) headerStatus() string {
	switch e.State {
	case "executing":
		return "running"
	case "approved_once":
		return "done"
	case "denied":
		return "killed"
	case "expired":
		return "timeout"
	case "exec_failed":
		return "failed"
	default:
		return ""
	}
}

func formatApprovalEventSummary(e parsedApprovalEvent) string {
	var parts []string
	if e.Tool != "" {
		parts = append(parts, session.SanitizeDisplayText(e.Tool))
	}
	if e.JobID != "" {
		parts = append(parts, "job="+session.SanitizeDisplayText(e.JobID))
	}
	if e.ID != "" {
		parts = append(parts, session.SanitizeDisplayText(e.ID))
	}
	if e.Risk != "" {
		parts = append(parts, session.SanitizeDisplayText(e.Risk))
	}
	if e.GrantID != "" {
		parts = append(parts, "grant="+session.SanitizeDisplayText(e.GrantID))
	}
	if e.Error != "" {
		errTxt := strings.Join(strings.Fields(session.SanitizeDisplayText(e.Error)), " ")
		if r := []rune(errTxt); len(r) > jobEventTailMaxRunes {
			errTxt = string(r[:jobEventTailMaxRunes]) + "…"
		}
		parts = append(parts, errTxt)
	}
	if len(parts) == 0 {
		if e.State != "" {
			return session.SanitizeDisplayText(e.State)
		}
		return i18n.T("本機授權事件")
	}
	return strings.Join(parts, " · ")
}

func (j tuiJob) panelLabel(now time.Time) string {
	label := j.Label
	if label == "" {
		label = j.ID
	}
	return fmt.Sprintf("%s %s  %s", jobStatusIcon(j.Status), label, j.elapsed(now))
}

func (j tuiJob) panelDesc() string {
	parts := []string{j.ID, j.Status}
	if j.ExitCode != nil && j.Status != "running" {
		parts = append(parts, fmt.Sprintf("exit %d", *j.ExitCode))
	}
	if j.Project != "" {
		parts = append(parts, filepath.Base(j.Project))
	}
	parts = append(parts, fmt.Sprintf("log %s", session.HumanBytes(j.LogBytes)))
	return strings.Join(parts, " · ")
}

// runningJobsSummary is the status-bar segment, "" when idle.
func runningJobsSummary(jobs []tuiJob, now time.Time) string {
	var running []tuiJob
	for _, j := range jobs {
		if j.Status == "running" {
			running = append(running, j)
		}
	}
	if len(running) == 0 {
		return ""
	}
	first := running[0]
	label := first.Label
	if label == "" {
		label = first.ID
	}
	s := fmt.Sprintf("▶ %s %s", label, first.elapsed(now))
	if len(running) > 1 {
		s += fmt.Sprintf(" (+%d)", len(running)-1)
	}
	return s + " · /jobs"
}

// applyJobsMsg stores the tick refresh and keeps any open job manager
// or legacy job log panel synchronized live.
func (m *tuiModel) applyJobsMsg(msg jobsMsg) {
	m.jobs = msg.jobs
	if m.jobMgr.open {
		m.syncJobManagerAfterRefresh()
	}
	if m.panel.Open && strings.HasPrefix(m.panel.Title, jobLogPanelPrefix) {
		id := strings.TrimSpace(strings.TrimPrefix(m.panel.Title, jobLogPanelPrefix))
		if lines, ok := jobLogPanelLines(m.jobs, id, time.Now()); ok {
			atBottom := m.panel.Offset >= len(m.panel.Lines)-m.panelContentRows()
			m.panel.Lines = lines
			if atBottom {
				m.panel.Offset = max(len(lines)-m.panelContentRows(), 0)
			}
		}
	}
}

const jobLogPanelPrefix = "/jobs log "

func (m *tuiModel) slashJobs(parts []string) {
	m.jobs = readTUIJobs(config.MuseHomeDir())
	if len(parts) >= 2 {
		id := strings.TrimSpace(parts[1])
		if !m.openJobManagerForID(id) {
			m.setNotice(i18n.T("找不到 job: ") + id + i18n.T("（/jobs 看清單）"))
		}
		return
	}
	m.openJobManager()
}

func jobLogPanelLines(jobs []tuiJob, id string, now time.Time) ([]string, bool) {
	for _, j := range jobs {
		if j.ID != id {
			continue
		}
		label := j.Label
		if label == "" {
			label = j.ID
		}
		head := []string{
			fmt.Sprintf("%s %s · %s · %s", jobStatusIcon(j.Status), label, j.Status, j.elapsed(now)),
			fmt.Sprintf(i18n.T("%s · 開始 %s · log %s"), j.ID, j.StartedAt.Format("15:04:05"), j.LogPath),
			"",
		}
		return append(head, readJobLogTailLines(j.LogPath, 256*1024, 500)...), true
	}
	return nil, false
}

// readJobLogTailLines returns the last maxLines lines of the log,
// reading at most maxBytes from the end. Display-sanitized.
func readJobLogTailLines(path string, maxBytes int64, maxLines int) []string {
	f, err := os.Open(path)
	if err != nil {
		return []string{i18n.T("（log 讀不到: ") + err.Error() + i18n.T("）")}
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return []string{i18n.T("（log 讀不到: ") + err.Error() + i18n.T("）")}
	}
	start := fi.Size() - maxBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, fi.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && len(buf) == 0 {
		return []string{i18n.T("（log 讀不到: ") + err.Error() + i18n.T("）")}
	}
	text := strings.ReplaceAll(string(buf), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if start > 0 && len(lines) > 1 {
		lines = lines[1:] // first line may be cut mid-way
		lines = append([]string{i18n.T("…（log 較長，只顯示尾段）")}, lines...)
	}
	if len(lines) > maxLines {
		lines = append([]string{i18n.T("…（只顯示最後 ") + fmt.Sprint(maxLines) + i18n.T(" 行）")}, lines[len(lines)-maxLines:]...)
	}
	for i, l := range lines {
		lines[i] = session.SanitizeDisplayText(strings.TrimRight(l, "\r"))
	}
	if len(lines) == 1 && lines[0] == "" {
		return []string{i18n.T("（log 目前是空的）")}
	}
	return lines
}
