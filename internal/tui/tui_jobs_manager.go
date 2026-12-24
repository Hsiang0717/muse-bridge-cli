package tui

// Interactive split-pane /jobs manager overlay inspired by mprocs,
// process-compose, pui/pueue, and oh-my-pi:
//   - Left/top pane: selectable job list with status/mode filter (bg/all/running/failed/done)
//   - Right/bottom pane: live log tail (follow, scroll, zoom, search) or metadata details
//   - Safe per-job force-stop (`x`/`K`) and bulk clear finished (`c`) with inline confirmation via local admin IPC
//   - Auto-refreshes on the 2s tick while keeping cursor pinned to the selected job_id

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

const (
	jobPaneList = 0
	jobPaneLog  = 1

	jobViewLog     = 0
	jobViewDetails = 1

	jobFilterBG      = "bg"
	jobFilterAll     = "all"
	jobFilterRunning = "running"
	jobFilterFailed  = "failed"
	jobFilterDone    = "done"
)

var jobFilterOrder = []string{jobFilterBG, jobFilterAll, jobFilterRunning, jobFilterFailed, jobFilterDone}

func jobFilterLabel(f string) string {
	switch f {
	case jobFilterBG:
		return i18n.T("背景")
	case jobFilterAll:
		return i18n.T("全部")
	case jobFilterRunning:
		return i18n.T("執行中")
	case jobFilterFailed:
		return i18n.T("異常")
	case jobFilterDone:
		return i18n.T("已完成")
	default:
		return f
	}
}

type jobKilledMsg struct {
	id      string
	outcome string
	err     error
}

type jobClearedMsg struct {
	filter  string
	cleared int
	err     error
}

type jobManagerState struct {
	open               bool
	openedByID         bool
	focus              int    // jobPaneList | jobPaneLog
	viewMode           int    // jobViewLog | jobViewDetails
	filter             string // bg | all | running | failed | done
	zoomed             bool
	follow             bool
	selectedID         string
	listIdx            int
	logOffset          int
	logLines           []string
	logForID           string
	searching          bool
	searchInput        string
	searchQuery        string
	searchMatches      []int
	searchMatchIdx     int
	confirmKillID      string
	killing            bool
	confirmClearFilter string
	clearing           bool
	statusMsg          string
}

func killJobAdminCmd(id string) tea.Cmd {
	return func() tea.Msg {
		_, outcome, err := mcp.KillAdminJob(id)
		return jobKilledMsg{id: id, outcome: outcome, err: err}
	}
}

func clearJobsAdminCmd(filter string) tea.Cmd {
	return func() tea.Msg {
		n, err := mcp.ClearAdminJobs("", filter)
		return jobClearedMsg{filter: filter, cleared: n, err: err}
	}
}

func (m *tuiModel) openJobManager() {
	m.panel = panelState{}
	m.comp = completionState{}
	m.showShortcuts = false
	m.localPickerOpen = false
	m.editor.open = false
	m.jobMgr = jobManagerState{
		open:   true,
		focus:  jobPaneList,
		filter: jobFilterBG,
		follow: true,
	}
	m.syncJobManagerAfterRefresh()
	m.layout()
	m.refresh()
}

func (m *tuiModel) openJobManagerForID(id string) bool {
	found := false
	for _, j := range m.jobs {
		if j.ID == id {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	m.openJobManager()
	m.jobMgr.selectedID = id
	m.jobMgr.openedByID = true
	m.jobMgr.focus = jobPaneLog
	m.jobMgr.viewMode = jobViewLog
	m.jobMgr.zoomed = true
	m.syncJobManagerAfterRefresh()
	return true
}

func (m *tuiModel) closeJobManager() {
	m.jobMgr = jobManagerState{}
	m.layout()
	m.refresh()
}

func (m *tuiModel) filteredJobs() []tuiJob {
	f := m.jobMgr.filter
	if f == "" || f == jobFilterAll {
		return m.jobs
	}
	var out []tuiJob
	for _, j := range m.jobs {
		if mcp.MatchesJobFilter(j.Status, j.Mode, j.Stalled, f) {
			out = append(out, j)
		}
	}
	return out
}

func (m *tuiModel) selectedJob() (tuiJob, bool) {
	list := m.filteredJobs()
	if len(list) == 0 {
		return tuiJob{}, false
	}
	idx := min(max(m.jobMgr.listIdx, 0), len(list)-1)
	return list[idx], true
}

func (m *tuiModel) syncJobManagerAfterRefresh() {
	list := m.filteredJobs()
	if len(list) == 0 {
		m.jobMgr.listIdx = 0
		m.jobMgr.selectedID = ""
		m.jobMgr.logLines = nil
		m.jobMgr.logForID = ""
		m.jobMgr.searchMatches = nil
		return
	}
	if m.jobMgr.selectedID != "" {
		found := false
		for i, j := range list {
			if j.ID == m.jobMgr.selectedID {
				m.jobMgr.listIdx = i
				found = true
				break
			}
		}
		if !found {
			m.jobMgr.listIdx = min(max(m.jobMgr.listIdx, 0), len(list)-1)
			m.jobMgr.selectedID = list[m.jobMgr.listIdx].ID
		}
	} else {
		m.jobMgr.listIdx = min(max(m.jobMgr.listIdx, 0), len(list)-1)
		m.jobMgr.selectedID = list[m.jobMgr.listIdx].ID
	}
	m.reloadSelectedJobLog()
}

func (m *tuiModel) reloadSelectedJobLog() {
	j, ok := m.selectedJob()
	if !ok {
		m.jobMgr.logLines = nil
		m.jobMgr.logForID = ""
		m.jobMgr.searchMatches = nil
		return
	}
	changedJob := m.jobMgr.logForID != j.ID
	m.jobMgr.logForID = j.ID
	if j.LogPath == "" {
		m.jobMgr.logLines = []string{i18n.T("（log 目前是空的）")}
	} else {
		m.jobMgr.logLines = readJobLogTailLines(j.LogPath, 256*1024, 500)
	}
	m.recomputeJobLogMatches()
	logRows := m.jobManagerLogBodyRows()
	maxOff := max(len(m.jobMgr.logLines)-logRows, 0)
	if changedJob || m.jobMgr.follow {
		m.jobMgr.logOffset = maxOff
	} else {
		m.jobMgr.logOffset = min(max(m.jobMgr.logOffset, 0), maxOff)
	}
}

func (m *tuiModel) recomputeJobLogMatches() {
	q := strings.ToLower(strings.TrimSpace(m.jobMgr.searchQuery))
	m.jobMgr.searchMatches = nil
	if q == "" {
		m.jobMgr.searchMatchIdx = 0
		return
	}
	for i, line := range m.jobMgr.logLines {
		if strings.Contains(strings.ToLower(line), q) {
			m.jobMgr.searchMatches = append(m.jobMgr.searchMatches, i)
		}
	}
	if m.jobMgr.searchMatchIdx >= len(m.jobMgr.searchMatches) {
		m.jobMgr.searchMatchIdx = 0
	}
}

func (m *tuiModel) jumpToJobSearchMatch(delta int) {
	if len(m.jobMgr.searchMatches) == 0 {
		return
	}
	n := len(m.jobMgr.searchMatches)
	m.jobMgr.searchMatchIdx = (m.jobMgr.searchMatchIdx + delta + n) % n
	lineIdx := m.jobMgr.searchMatches[m.jobMgr.searchMatchIdx]
	rows := m.jobManagerLogBodyRows()
	maxOff := max(len(m.jobMgr.logLines)-rows, 0)
	m.jobMgr.follow = false
	m.jobMgr.logOffset = min(max(lineIdx-rows/3, 0), maxOff)
}

func (m tuiModel) jobManagerWidth() int {
	return max(m.chatAreaWidth(), 20)
}

func (m tuiModel) jobManagerLogBodyRows() int {
	h := max(m.view.Height(), 4)
	w := m.jobManagerWidth()
	if m.jobMgr.zoomed || w >= 84 {
		return max(h-3, 1)
	}
	listH := max((h-3)*2/5, 2)
	return max(h-3-listH-1, 1)
}

func padToWidth(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = truncateLine(s, width)
	if pad := width - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func labeledDivider(label string, width int, active bool) string {
	if width <= 0 {
		return ""
	}
	if width < 6 || label == "" {
		bar := strings.Repeat("─", width)
		if active {
			return accentStyle.Render(bar)
		}
		return subtleStyle.Render(bar)
	}
	prefix := "─ "
	suffix := " "
	maxLabel := width - lipgloss.Width(prefix) - lipgloss.Width(suffix) - 1
	l := truncateLine(label, max(maxLabel, 1))
	fill := max(width-lipgloss.Width(prefix)-lipgloss.Width(l)-lipgloss.Width(suffix), 0)
	line := prefix + l + suffix + strings.Repeat("─", fill)
	if active {
		return accentStyle.Render(line)
	}
	return subtleStyle.Render(line)
}

func (m *tuiModel) handleJobKilledMsg(msg jobKilledMsg) tea.Cmd {
	m.jobMgr.killing = false
	m.jobMgr.confirmKillID = ""
	if msg.err != nil {
		m.jobMgr.statusMsg = i18n.Tf("停止任務失敗 %s: %s", msg.id, msg.err.Error())
		m.setNotice(m.jobMgr.statusMsg)
	} else {
		m.jobMgr.statusMsg = i18n.Tf("已停止任務 %s（%s）", msg.id, msg.outcome)
		m.setNotice(m.jobMgr.statusMsg)
	}
	m.jobs = readTUIJobs(config.MuseHomeDir())
	m.syncJobManagerAfterRefresh()
	m.refresh()
	return jobsCmd()
}

func (m *tuiModel) handleJobClearedMsg(msg jobClearedMsg) tea.Cmd {
	m.jobMgr.clearing = false
	m.jobMgr.confirmClearFilter = ""
	if msg.err != nil {
		m.jobMgr.statusMsg = i18n.Tf("清除任務失敗: %s", msg.err.Error())
		m.setNotice(m.jobMgr.statusMsg)
	} else {
		m.jobMgr.statusMsg = i18n.Tf("已清除 %d 筆已結束任務（%s）", msg.cleared, jobFilterLabel(msg.filter))
		m.setNotice(m.jobMgr.statusMsg)
	}
	m.jobs = readTUIJobs(config.MuseHomeDir())
	m.syncJobManagerAfterRefresh()
	m.refresh()
	return jobsCmd()
}

func (m *tuiModel) selectJobAt(idx int) {
	list := m.filteredJobs()
	if len(list) == 0 {
		return
	}
	idx = min(max(idx, 0), len(list)-1)
	m.jobMgr.listIdx = idx
	m.jobMgr.selectedID = list[idx].ID
	m.jobMgr.follow = true
	m.jobMgr.confirmKillID = ""
	m.jobMgr.confirmClearFilter = ""
	m.reloadSelectedJobLog()
}

func (m *tuiModel) handleJobManagerKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if !m.jobMgr.open {
		return false, nil
	}
	key := msg.String()
	if key == "ctrl+c" {
		return true, tea.Quit
	}

	// Inline log search input mode.
	if m.jobMgr.searching {
		switch key {
		case "esc":
			m.jobMgr.searching = false
			m.jobMgr.searchInput = ""
			m.jobMgr.searchQuery = ""
			m.recomputeJobLogMatches()
		case "enter":
			m.jobMgr.searching = false
			m.jobMgr.searchQuery = m.jobMgr.searchInput
			m.recomputeJobLogMatches()
			if len(m.jobMgr.searchMatches) > 0 {
				m.jobMgr.searchMatchIdx = 0
				m.jumpToJobSearchMatch(0)
			}
		case "backspace":
			if r := []rune(m.jobMgr.searchInput); len(r) > 0 {
				m.jobMgr.searchInput = string(r[:len(r)-1])
			}
		default:
			if msg.Text != "" {
				m.jobMgr.searchInput += msg.Text
			}
		}
		m.refresh()
		return true, nil
	}

	// Inline force-stop confirmation mode.
	if m.jobMgr.confirmKillID != "" {
		switch key {
		case "y", "Y", "enter":
			id := m.jobMgr.confirmKillID
			m.jobMgr.confirmKillID = ""
			m.jobMgr.killing = true
			m.jobMgr.statusMsg = i18n.Tf("正在強制停止 %s…", id)
			m.refresh()
			return true, killJobAdminCmd(id)
		case "n", "N", "esc":
			m.jobMgr.confirmKillID = ""
			m.jobMgr.statusMsg = ""
			m.refresh()
			return true, nil
		}
		return true, nil
	}

	// Inline clear-finished confirmation mode.
	if m.jobMgr.confirmClearFilter != "" {
		switch key {
		case "y", "Y", "enter":
			filter := m.jobMgr.confirmClearFilter
			m.jobMgr.confirmClearFilter = ""
			m.jobMgr.clearing = true
			m.jobMgr.statusMsg = i18n.Tf("正在清除已結束任務（%s）…", jobFilterLabel(filter))
			m.refresh()
			return true, clearJobsAdminCmd(filter)
		case "n", "N", "esc":
			m.jobMgr.confirmClearFilter = ""
			m.jobMgr.statusMsg = ""
			m.refresh()
			return true, nil
		}
		return true, nil
	}

	list := m.filteredJobs()
	page := m.jobManagerLogBodyRows()
	// Clear transient status banner on the next interaction so key hints return.
	if key != "r" && key != "R" && key != "x" && key != "K" && key != "c" && key != "C" {
		m.jobMgr.statusMsg = ""
	}
	if m.effectiveKeybindings().matches("jobs_manager", key) {
		m.closeJobManager()
		return true, nil
	}
	switch key {
	case "esc":
		if m.jobMgr.searchQuery != "" {
			m.jobMgr.searchQuery = ""
			m.recomputeJobLogMatches()
			m.refresh()
			return true, nil
		}
		if m.jobMgr.zoomed && !m.jobMgr.openedByID {
			m.jobMgr.zoomed = false
			m.refresh()
			return true, nil
		}
		m.closeJobManager()
		return true, nil
	case "q", "Q":
		m.closeJobManager()
		return true, nil
	case "left", "h":
		if !m.jobMgr.zoomed && m.jobMgr.focus == jobPaneLog {
			m.jobMgr.focus = jobPaneList
		}
	case "right":
		if !m.jobMgr.zoomed && m.jobMgr.focus == jobPaneList && len(list) > 0 {
			m.jobMgr.focus = jobPaneLog
		}
	case "tab":
		if !m.jobMgr.zoomed {
			if m.jobMgr.focus == jobPaneList {
				m.jobMgr.focus = jobPaneLog
			} else {
				m.jobMgr.focus = jobPaneList
			}
		}
	case "z", "Z":
		m.jobMgr.zoomed = !m.jobMgr.zoomed
		if m.jobMgr.zoomed {
			m.jobMgr.focus = jobPaneLog
		} else {
			m.jobMgr.openedByID = false
		}
		m.reloadSelectedJobLog()
	case "i", "I":
		if m.jobMgr.viewMode == jobViewDetails {
			m.jobMgr.viewMode = jobViewLog
		} else {
			m.jobMgr.viewMode = jobViewDetails
			m.jobMgr.logOffset = 0
		}
	case "l", "L":
		if m.jobMgr.viewMode == jobViewLog && m.jobMgr.focus == jobPaneList && len(list) > 0 {
			m.jobMgr.focus = jobPaneLog
		} else {
			m.jobMgr.viewMode = jobViewLog
			m.jobMgr.focus = jobPaneLog
		}
	case "f", "F":
		if m.jobMgr.focus == jobPaneList {
			cur := 0
			for i, fv := range jobFilterOrder {
				if fv == m.jobMgr.filter {
					cur = i
					break
				}
			}
			m.jobMgr.filter = jobFilterOrder[(cur+1)%len(jobFilterOrder)]
			m.jobMgr.listIdx = 0
			m.jobMgr.selectedID = ""
			m.jobMgr.confirmClearFilter = ""
			m.syncJobManagerAfterRefresh()
		} else {
			m.jobMgr.follow = !m.jobMgr.follow
			if m.jobMgr.follow {
				m.jobMgr.logOffset = max(len(m.jobMgr.logLines)-page, 0)
			}
		}
	case "c", "C":
		if m.jobMgr.filter == jobFilterRunning {
			m.jobMgr.statusMsg = i18n.T("執行中的任務無法清除")
		} else {
			finishedCount := 0
			for _, j := range list {
				if j.Status != "running" {
					finishedCount++
				}
			}
			if finishedCount == 0 {
				m.jobMgr.statusMsg = i18n.T("沒有可清除的已結束任務")
			} else {
				m.jobMgr.confirmClearFilter = m.jobMgr.filter
			}
		}
	case "r", "R":
		m.jobs = readTUIJobs(config.MuseHomeDir())
		m.syncJobManagerAfterRefresh()
		m.jobMgr.statusMsg = i18n.T("已重新整理任務清單")
	case "/":
		m.jobMgr.viewMode = jobViewLog
		m.jobMgr.focus = jobPaneLog
		m.jobMgr.searching = true
		m.jobMgr.searchInput = m.jobMgr.searchQuery
	case "n":
		if len(m.jobMgr.searchMatches) > 0 {
			m.jumpToJobSearchMatch(1)
		}
	case "N":
		if len(m.jobMgr.searchMatches) > 0 {
			m.jumpToJobSearchMatch(-1)
		}
	case "x", "K":
		if j, ok := m.selectedJob(); ok {
			if j.Status != "running" {
				m.jobMgr.statusMsg = i18n.Tf("任務 %s 已結束（%s）", j.ID, j.Status)
			} else {
				m.jobMgr.confirmKillID = j.ID
			}
		}
	case "enter":
		if m.jobMgr.focus == jobPaneList && len(list) > 0 {
			m.jobMgr.viewMode = jobViewLog
			m.jobMgr.focus = jobPaneLog
		}
	case "up", "k":
		if m.jobMgr.focus == jobPaneList {
			m.selectJobAt(m.jobMgr.listIdx - 1)
		} else {
			m.jobMgr.follow = false
			m.jobMgr.logOffset = max(m.jobMgr.logOffset-1, 0)
		}
	case "down", "j":
		if m.jobMgr.focus == jobPaneList {
			m.selectJobAt(m.jobMgr.listIdx + 1)
		} else {
			maxOff := max(len(m.jobMgr.logLines)-page, 0)
			m.jobMgr.logOffset = min(m.jobMgr.logOffset+1, maxOff)
			if m.jobMgr.logOffset >= maxOff {
				m.jobMgr.follow = true
			}
		}
	case "pgup":
		if m.jobMgr.focus == jobPaneList {
			m.selectJobAt(m.jobMgr.listIdx - max(page/2, 1))
		} else {
			m.jobMgr.follow = false
			m.jobMgr.logOffset = max(m.jobMgr.logOffset-page, 0)
		}
	case "pgdown":
		if m.jobMgr.focus == jobPaneList {
			m.selectJobAt(m.jobMgr.listIdx + max(page/2, 1))
		} else {
			maxOff := max(len(m.jobMgr.logLines)-page, 0)
			m.jobMgr.logOffset = min(m.jobMgr.logOffset+page, maxOff)
			if m.jobMgr.logOffset >= maxOff {
				m.jobMgr.follow = true
			}
		}
	case " ", "space":
		if m.jobMgr.focus == jobPaneLog {
			maxOff := max(len(m.jobMgr.logLines)-page, 0)
			m.jobMgr.logOffset = min(m.jobMgr.logOffset+page, maxOff)
			if m.jobMgr.logOffset >= maxOff {
				m.jobMgr.follow = true
			}
		}
	case "home", "g":
		if m.jobMgr.focus == jobPaneList {
			m.selectJobAt(0)
		} else {
			m.jobMgr.follow = false
			m.jobMgr.logOffset = 0
		}
	case "end", "G":
		if m.jobMgr.focus == jobPaneList {
			m.selectJobAt(len(list) - 1)
		} else {
			m.jobMgr.follow = true
			m.jobMgr.logOffset = max(len(m.jobMgr.logLines)-page, 0)
		}
	}
	m.refresh()
	return true, nil
}

func (m *tuiModel) handleJobManagerMouse(msg tea.MouseMsg) (bool, tea.Cmd) {
	if !m.jobMgr.open {
		return false, nil
	}
	ev := msg.Mouse()
	_, isClick := msg.(tea.MouseClickMsg)
	_, isWheel := msg.(tea.MouseWheelMsg)
	w := m.jobManagerWidth()
	wide := w >= 84 && !m.jobMgr.zoomed
	leftW := max(min(w*38/100, 44), 28)
	bodyH := max(max(m.view.Height(), 4)-3, 1)
	listH := max(bodyH*2/5, 2)
	bodyStart := m.bodyTop() + 2
	listStart := bodyStart + 1

	switch ev.Button {
	case tea.MouseWheelUp, tea.MouseWheelDown:
		if !isWheel {
			return true, nil
		}
		dir := 1
		if ev.Button == tea.MouseWheelUp {
			dir = -1
		}
		inLog := m.jobMgr.zoomed || (wide && ev.X > leftW) || (!wide && ev.Y >= listStart+listH)
		if inLog {
			m.jobMgr.follow = false
			maxOff := max(len(m.jobMgr.logLines)-m.jobManagerLogBodyRows(), 0)
			m.jobMgr.logOffset = min(max(m.jobMgr.logOffset+dir*3, 0), maxOff)
		} else {
			m.selectJobAt(m.jobMgr.listIdx + dir)
		}
		m.refresh()
		return true, nil
	case tea.MouseLeft:
		if !isClick {
			return true, nil
		}
		if !m.jobMgr.zoomed && ev.Y >= listStart {
			if wide {
				if ev.X <= leftW {
					row := ev.Y - listStart
					list := m.filteredJobs()
					if row >= 0 && row < len(list) && row < bodyH {
						m.jobMgr.focus = jobPaneList
						m.selectJobAt(row)
					}
				} else {
					m.jobMgr.focus = jobPaneLog
				}
			} else {
				row := ev.Y - listStart
				list := m.filteredJobs()
				if row >= 0 && row < listH && row < len(list) {
					m.jobMgr.focus = jobPaneList
					m.selectJobAt(row)
				} else if ev.Y >= listStart+listH {
					m.jobMgr.focus = jobPaneLog
				}
			}
		}
		m.refresh()
		return true, nil
	}
	return true, nil
}

func (m tuiModel) jobDetailsLines(j tuiJob, now time.Time) []string {
	exitStr := "-"
	if j.ExitCode != nil {
		exitStr = fmt.Sprintf("%d", *j.ExitCode)
	}
	modeLabel := j.Mode
	if modeLabel == "" {
		modeLabel = mcp.JobModeBackground + " (legacy)"
	}
	redact := config.RedactSensitiveOutput
	lines := []string{
		fmt.Sprintf("job_id:       %s", j.ID),
		fmt.Sprintf("status:       %s %s", jobStatusIcon(j.Status), j.Status),
		fmt.Sprintf("mode:         %s", redact(modeLabel)),
		fmt.Sprintf("exit_code:    %s", exitStr),
		fmt.Sprintf("duration:     %s", j.elapsed(now)),
		fmt.Sprintf("pid:          %d", j.PID),
	}
	if j.Command != "" {
		lines = append(lines, "command:      "+redact(j.Command))
	}
	if j.JobName != "" {
		lines = append(lines, fmt.Sprintf("job_name:     %s", redact(j.JobName)))
	}
	if len(j.Params) > 0 {
		keys := make([]string, 0, len(j.Params))
		for k := range j.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", k, redact(j.Params[k])))
		}
		lines = append(lines, "params:       "+strings.Join(parts, ", "))
	}
	if j.Project != "" {
		lines = append(lines, "project:      "+redact(j.Project))
	}
	if j.Cwd != "" {
		lines = append(lines, "cwd:          "+redact(j.Cwd))
	}
	if j.Reason != "" {
		lines = append(lines, "reason:       "+redact(j.Reason))
	}
	if j.Scope != "" {
		lines = append(lines, "scope:        "+redact(j.Scope))
	}
	if j.Risk != "" {
		lines = append(lines, "risk:         "+redact(j.Risk))
	}
	if j.Expected != "" {
		lines = append(lines, "expected:     "+redact(j.Expected))
	}
	lines = append(lines, fmt.Sprintf("started_at:   %s", j.StartedAt.Format(time.RFC3339)))
	if !j.FinishedAt.IsZero() {
		lines = append(lines, fmt.Sprintf("finished_at:  %s", j.FinishedAt.Format(time.RFC3339)))
	}
	lines = append(lines, fmt.Sprintf("log_bytes:    %s", session.HumanBytes(j.LogBytes)))
	if j.Truncated {
		lines = append(lines, "truncated:    true")
	}
	if j.Stalled {
		lines = append(lines, "stalled:      true")
	}
	if j.NotifyStatus != "" {
		notifyLine := "notify_status: " + redact(j.NotifyStatus)
		if j.NotifySession != "" {
			notifyLine += " (" + redact(j.NotifySession) + ")"
		}
		lines = append(lines, notifyLine)
	}
	if j.NotifyError != "" {
		lines = append(lines, "notify_error: "+redact(j.NotifyError))
	}
	if j.ApprovalID != "" {
		lines = append(lines, "approval_id:  "+redact(j.ApprovalID))
	}
	if j.PolicyHash != "" {
		ph := j.PolicyHash
		if len(ph) > 16 {
			ph = ph[:16] + "…"
		}
		lines = append(lines, "policy_hash:  "+ph)
	}
	lines = append(lines, "log_path:     "+redact(j.LogPath))
	return lines
}

func (m tuiModel) renderJobListPane(list []tuiJob, w, h int, now time.Time) []string {
	out := make([]string, 0, h)
	if len(list) == 0 {
		out = append(out, padToWidth(subtleStyle.Render(" "+i18n.T("目前沒有符合的任務")), w))
	} else {
		start := 0
		if m.jobMgr.listIdx >= h {
			start = m.jobMgr.listIdx - h + 1
		}
		if start+h > len(list) {
			start = max(len(list)-h, 0)
		}
		end := min(start+h, len(list))
		for i := start; i < end; i++ {
			j := list[i]
			label := j.Label
			if j.JobName != "" {
				label = "[" + j.JobName + "]"
				if j.Label != "" && j.Label != j.JobName {
					label += " " + j.Label
				}
			}
			label = strings.Join(strings.Fields(label), " ")
			if label == "" {
				label = j.ID
			}
			meta := j.elapsed(now).String()
			if j.ExitCode != nil && j.Status != "running" {
				meta += fmt.Sprintf(" e=%d", *j.ExitCode)
			}
			prefix := "  "
			if i == m.jobMgr.listIdx {
				prefix = "› "
			}
			icon := jobStatusIcon(j.Status)
			// Budget label width explicitly so duration/exit metadata stays right-aligned and never clipped.
			headW := lipgloss.Width(prefix) + lipgloss.Width(icon) + 1
			metaW := lipgloss.Width(meta)
			availLabel := max(w-headW-metaW-2, 4)
			cleanLabel := truncateLine(session.SanitizeDisplayText(label), availLabel)
			gap := max(w-headW-lipgloss.Width(cleanLabel)-metaW-1, 1)
			plain := prefix + icon + " " + cleanLabel + strings.Repeat(" ", gap) + meta + " "
			plain = padToWidth(plain, w)
			if i == m.jobMgr.listIdx {
				if m.jobMgr.focus == jobPaneList {
					plain = selectedRowStyle.Render(plain)
				} else {
					plain = accentStyle.Render(plain)
				}
			}
			out = append(out, plain)
		}
	}
	blank := strings.Repeat(" ", max(w, 0))
	for len(out) < h {
		out = append(out, blank)
	}
	return out
}

func (m tuiModel) renderJobInspectorPane(j *tuiJob, w, h int, now time.Time) []string {
	out := make([]string, 0, h)
	if j == nil {
		out = append(out, padToWidth(subtleStyle.Render(" "+i18n.T("選擇左側任務以查看 log 或詳情")), w))
		for len(out) < h {
			out = append(out, strings.Repeat(" ", max(w, 0)))
		}
		return out
	}
	var content []string
	if m.jobMgr.viewMode == jobViewDetails {
		content = m.jobDetailsLines(*j, now)
	} else {
		content = m.jobMgr.logLines
		if len(content) == 0 {
			content = []string{i18n.T("（log 目前是空的）")}
		}
	}
	off := min(max(m.jobMgr.logOffset, 0), max(len(content)-h, 0))
	end := min(off+h, len(content))
	q := strings.ToLower(strings.TrimSpace(m.jobMgr.searchQuery))
	for _, l := range content[off:end] {
		s := strings.ReplaceAll(session.SanitizeDisplayText(l), "\t", "    ")
		cell := padToWidth(" "+s, w)
		if m.jobMgr.viewMode == jobViewLog && q != "" && strings.Contains(strings.ToLower(s), q) {
			cell = warnStyle.Render(cell)
		}
		out = append(out, cell)
	}
	blank := strings.Repeat(" ", max(w, 0))
	for len(out) < h {
		out = append(out, blank)
	}
	return out
}

func (m tuiModel) jobManagerView() string {
	h := max(m.view.Height(), 4)
	w := m.jobManagerWidth()
	now := time.Now()
	list := m.filteredJobs()
	var selPtr *tuiJob
	if sel, ok := m.selectedJob(); ok {
		cp := sel
		selPtr = &cp
	}

	runningCount := 0
	for _, j := range m.jobs {
		if j.Status == "running" {
			runningCount++
		}
	}
	title := brandBadgeStyle.Render("✦ " + i18n.T("/jobs 任務管理"))
	title += " " + subtleStyle.Render(fmt.Sprintf("(%d · ▶ %d · %s)", len(list), runningCount, jobFilterLabel(m.jobMgr.filter)))
	if m.jobMgr.zoomed {
		title += " " + accentStyle.Render("[ZOOM]")
	}
	if m.jobMgr.viewMode == jobViewDetails {
		title += " " + accentStyle.Render("[INFO]")
	} else if m.jobMgr.follow {
		title += " " + subtleStyle.Render("[FOLLOW]")
	}
	if selPtr != nil && selPtr.Project != "" {
		title += " " + subtleStyle.Render("· "+filepath.Base(selPtr.Project))
	}

	var hint string
	switch {
	case m.jobMgr.confirmKillID != "":
		hint = warnStyle.Render(i18n.Tf("確認強制停止 %s？[y/Enter] 確定 · [n/Esc] 取消", m.jobMgr.confirmKillID))
	case m.jobMgr.confirmClearFilter != "":
		hint = warnStyle.Render(i18n.Tf("確認清除符合「%s」的已結束任務？[y/Enter] 確定 · [n/Esc] 取消", jobFilterLabel(m.jobMgr.confirmClearFilter)))
	case m.jobMgr.searching:
		hint = accentStyle.Render(i18n.T("搜尋 log: ") + m.jobMgr.searchInput + "█")
	case m.jobMgr.searchQuery != "":
		hint = subtleStyle.Render(i18n.Tf("搜尋 %q (%d 筆) · n/N 跳轉 · Esc 清除", m.jobMgr.searchQuery, len(m.jobMgr.searchMatches)))
	default:
		if m.jobMgr.statusMsg != "" {
			hint = noticeStyle.Render(m.jobMgr.statusMsg)
		} else if m.jobMgr.focus == jobPaneList {
			hint = subtleStyle.Render(i18n.T("↑↓ 選 · Enter/→/Tab log · i 詳情 · f 篩選 · c 清除 · z 放大 · x 停止 · r 刷新 · Esc 關閉"))
		} else {
			hint = subtleStyle.Render(i18n.T("↑↓/PgUp/PgDn 捲 · ←/Tab 清單 · f 追尾 · i 詳情 · c 清除 · z 放大 · / 搜尋 · x 停止 · Esc 關閉"))
		}
	}

	rightTitle := i18n.T("日誌")
	if m.jobMgr.viewMode == jobViewDetails {
		rightTitle = i18n.T("詳情")
	}
	if selPtr != nil {
		rightTitle = selPtr.ID + " · " + rightTitle
		if m.jobMgr.viewMode == jobViewLog && len(m.jobMgr.logLines) > 0 {
			bodyH := m.jobManagerLogBodyRows()
			off := min(max(m.jobMgr.logOffset, 0), max(len(m.jobMgr.logLines)-bodyH, 0))
			end := min(off+bodyH, len(m.jobMgr.logLines))
			rightTitle += fmt.Sprintf(" %d-%d/%d", off+1, end, len(m.jobMgr.logLines))
		}
	}
	leftTitle := i18n.T("任務清單")

	rows := []string{
		padToWidth(title, w),
		padToWidth("  "+hint, w),
	}

	bodyH := max(h-3, 1)
	if m.jobMgr.zoomed {
		rows = append(rows, labeledDivider(rightTitle, w, true))
		rows = append(rows, m.renderJobInspectorPane(selPtr, w, bodyH, now)...)
	} else if w >= 84 {
		leftW := max(min(w*38/100, 44), 28)
		rightW := max(w-leftW-1, 10)
		leftDiv := labeledDivider(leftTitle, leftW, m.jobMgr.focus == jobPaneList)
		rightDiv := labeledDivider(rightTitle, rightW, m.jobMgr.focus == jobPaneLog)
		rows = append(rows, leftDiv+subtleStyle.Render("┬")+rightDiv)
		leftLines := m.renderJobListPane(list, leftW, bodyH, now)
		rightLines := m.renderJobInspectorPane(selPtr, rightW, bodyH, now)
		sep := subtleStyle.Render("│")
		for i := 0; i < bodyH; i++ {
			rows = append(rows, leftLines[i]+sep+rightLines[i])
		}
	} else {
		listH := max(bodyH*2/5, 2)
		logH := max(bodyH-listH-1, 1)
		rows = append(rows, labeledDivider(leftTitle, w, m.jobMgr.focus == jobPaneList))
		rows = append(rows, m.renderJobListPane(list, w, listH, now)...)
		rows = append(rows, labeledDivider(rightTitle, w, m.jobMgr.focus == jobPaneLog))
		rows = append(rows, m.renderJobInspectorPane(selPtr, w, logH, now)...)
	}

	return padEditorRows(rows, h)
}
