package tui

// Simplified single-panel /jobs Control Center (Chinese-first labels):
//   - Default view shows a 1-line status banner (封存啟用 / 草稿未封存 /
//     草稿有變更 / 解封停用 / 雜湊不符) with ▶ / ⏳ / ✉ counts and one-key
//     actions: s=封存啟用, u=解封停用, t=手動觸發, x/K=停止或取消排隊,
//     a=確認回條(ack), r=刷新/重送, m=展開進階抽屜（範本差異 / Outbox / 稽核）。
//   - Offline daemon falls back to read-only disk reads; mutations require IPC.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
)

const (
	jobsTabJobs      = 0
	jobsTabQueue     = 1
	jobsTabTemplates = 2
	jobsTabOutbox    = 3
	jobsTabAudit     = 4
)

var jobsTabNames = []string{
	"任務主畫面",
	"排隊",
	"範本差異",
	"Outbox",
	"稽核",
}

type jobsControlDataMsg struct {
	queue     []mcp.QueuedJobEntry
	closed    mcp.ClosedJobsState
	outbox    []mcp.OutboxEvent
	audit     []mcp.ApprovalAuditRecord
	daemonOK  bool
	notice    string
	actionErr error
}

type jobsControlState struct {
	tab        int
	advanced   bool
	queueIdx   int
	tplIdx     int
	outboxIdx  int
	auditIdx   int
	queue      []mcp.QueuedJobEntry
	closed     mcp.ClosedJobsState
	outbox     []mcp.OutboxEvent
	audit      []mcp.ApprovalAuditRecord
	daemonOK   bool
	pickingTpl bool
	runningTpl string
	runKeys    []string
	runSpecs   map[string]mcp.ClosedJobParam
	runIdx     int
	runVals    map[string]any
	runInput   string
	confirm    string // "" | "seal" | "unseal"
	editTpl    bool
	editInput  string
	lastHint   string
}

func readTUIQueue(home string) []mcp.QueuedJobEntry {
	raw, err := os.ReadFile(filepath.Join(home, "jobs", mcp.QueueFileName))
	if err != nil {
		return nil
	}
	var store mcp.PersistedQueueStore
	if json.Unmarshal(raw, &store) != nil {
		return nil
	}
	return store.Items
}

func readTUIOutbox(home string) []mcp.OutboxEvent {
	raw, err := os.ReadFile(filepath.Join(home, "jobs", mcp.OutboxFileName))
	if err != nil {
		return nil
	}
	var store mcp.PersistedOutboxStore
	if json.Unmarshal(raw, &store) != nil {
		return nil
	}
	sort.Slice(store.Events, func(i, j int) bool { return store.Events[i].CreatedAt > store.Events[j].CreatedAt })
	return store.Events
}

func fetchJobsControlCmd() tea.Cmd {
	return func() tea.Msg {
		home := config.MuseHomeDir()
		msg := jobsControlDataMsg{
			queue:  readTUIQueue(home),
			closed: mcp.GetClosedJobsState(home),
			outbox: readTUIOutbox(home),
			audit:  mcp.ReadApprovalAuditTail(home, 50),
		}
		if st, err := mcp.FetchAdminClosedJobs(); err == nil {
			msg.closed = st
			msg.daemonOK = true
		}
		if evs, err := mcp.FetchAdminOutbox(); err == nil {
			msg.outbox = evs
			msg.daemonOK = true
		}
		if entries, err := mcp.FetchAdminJobsAudit(50); err == nil {
			msg.audit = entries
			msg.daemonOK = true
		}
		return msg
	}
}

func (m *tuiModel) refreshJobsControlFromDisk() {
	home := config.MuseHomeDir()
	c := &m.jobMgr.ctrl
	c.queue = readTUIQueue(home)
	c.closed = mcp.GetClosedJobsState(home)
	c.outbox = readTUIOutbox(home)
	c.audit = mcp.ReadApprovalAuditTail(home, 50)
	if c.closed.HasUnsealedChanges() {
		var sig string
		if c.closed.Status == mcp.ClosedJobsStatusTampered {
			sig = "tampered"
		} else if c.closed.Status == mcp.ClosedJobsStatusUnsealed {
			sig = fmt.Sprintf("unsealed:%d", len(c.closed.Draft.Jobs))
		} else {
			sig = fmt.Sprintf("diff:%d:%s", len(c.closed.Diff), c.closed.Draft.UpdatedAt)
		}
		if sig != c.lastHint {
			c.lastHint = sig
			if c.closed.Status == mcp.ClosedJobsStatusTampered {
				m.setNotice(i18n.T("⚠ Closed Jobs 封存檔雜湊不符（已停用）— 請至 /jobs 檢查"))
			} else {
				m.setNotice(i18n.T("⚠ 有未封存的 Closed Jobs 草稿 — 開 /jobs 按 s 封存啟用"))
			}
		}
	}
}

func (m *tuiModel) handleJobsControlDataMsg(msg jobsControlDataMsg) {
	c := &m.jobMgr.ctrl
	c.queue = msg.queue
	c.closed = msg.closed
	c.outbox = msg.outbox
	c.audit = msg.audit
	c.daemonOK = msg.daemonOK
	if msg.actionErr != nil {
		m.jobMgr.statusMsg = msg.actionErr.Error()
		m.setNotice(msg.actionErr.Error())
	} else if msg.notice != "" {
		m.jobMgr.statusMsg = msg.notice
		m.setNotice(msg.notice)
	}
	if c.queueIdx >= len(c.queue) {
		c.queueIdx = max(len(c.queue)-1, 0)
	}
	if c.outboxIdx >= len(c.outbox) {
		c.outboxIdx = max(len(c.outbox)-1, 0)
	}
	if c.auditIdx >= len(c.audit) {
		c.auditIdx = max(len(c.audit)-1, 0)
	}
	m.refresh()
}

func (c *jobsControlState) templateNames() []string {
	seen := map[string]struct{}{}
	for n := range c.closed.Draft.Jobs {
		seen[n] = struct{}{}
	}
	if c.closed.Sealed != nil {
		for n := range c.closed.Sealed.Jobs {
			seen[n] = struct{}{}
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (c *jobsControlState) sealedTemplateNames() []string {
	if c.closed.Sealed == nil {
		return nil
	}
	names := make([]string, 0, len(c.closed.Sealed.Jobs))
	for n := range c.closed.Sealed.Jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (c *jobsControlState) unackedOutboxCount() int {
	n := 0
	for _, ev := range c.outbox {
		if ev.DeliveryState != mcp.OutboxStateAcked {
			n++
		}
	}
	return n
}

func (c *jobsControlState) unackedEventForJob(jobID string) (mcp.OutboxEvent, bool) {
	for _, ev := range c.outbox {
		if ev.JobID == jobID && ev.DeliveryState != mcp.OutboxStateAcked {
			return ev, true
		}
	}
	return mcp.OutboxEvent{}, false
}

func (m *tuiModel) jobsStatusBanner(w int) string {
	c := m.jobMgr.ctrl
	running := 0
	for _, j := range m.jobs {
		if j.Status == "running" {
			running++
		}
	}
	unacked := c.unackedOutboxCount()
	counts := fmt.Sprintf("▶ %d · ⏳ %d · ✉ %d", running, len(c.queue), unacked)

	var stateStr string
	switch c.closed.Status {
	case mcp.ClosedJobsStatusTampered:
		stateStr = warnStyle.Render(i18n.T("✗ 封存檔雜湊不符（已停用）"))
	case mcp.ClosedJobsStatusSealed:
		h := c.closed.SealedSHA256
		if len(h) > 8 {
			h = h[:8]
		}
		nSealed := 0
		if c.closed.Sealed != nil {
			nSealed = len(c.closed.Sealed.Jobs)
		}
		if len(c.closed.Diff) > 0 {
			stateStr = warnStyle.Render(i18n.Tf("⚠ 草稿有變更(%d項) — 按 [s] 封存啟用", len(c.closed.Diff)))
		} else {
			stateStr = accentStyle.Render(i18n.Tf("● 已封存啟用(%d · %s)", nSealed, h))
		}
	default:
		if len(c.closed.Draft.Jobs) > 0 {
			stateStr = warnStyle.Render(i18n.Tf("⚠ 有未封存草稿(%d) — 按 [s] 封存啟用", len(c.closed.Draft.Jobs)))
		} else {
			stateStr = subtleStyle.Render(i18n.T("○ 未封存（無草稿）"))
		}
	}
	connBadge := subtleStyle.Render(i18n.T("[離線唯讀]"))
	if c.daemonOK {
		connBadge = accentStyle.Render(i18n.T("[已連線]"))
	}
	line := fmt.Sprintf("  %s  ·  %s  %s", stateStr, counts, connBadge)
	if c.advanced {
		parts := make([]string, 0, len(jobsTabNames))
		for i, name := range jobsTabNames {
			label := fmt.Sprintf("%d:%s", i+1, i18n.T(name))
			if i == c.tab {
				parts = append(parts, selectedRowStyle.Render(" "+label+" "))
			} else {
				parts = append(parts, subtleStyle.Render(" "+label+" "))
			}
		}
		line = fmt.Sprintf("  %s  %s  %s", strings.Join(parts, ""), counts, connBadge)
	}
	return padToWidth(line, w)
}

func (m *tuiModel) startTemplateRunForm(name string) tea.Cmd {
	c := &m.jobMgr.ctrl
	var tpl mcp.ClosedJobTemplate
	var ok bool
	if c.closed.Sealed != nil {
		tpl, ok = c.closed.Sealed.Jobs[name]
	}
	if !ok {
		m.jobMgr.statusMsg = i18n.T("此範本尚未封存啟用，請先按 s 封存啟用")
		return nil
	}
	if len(tpl.Params) == 0 {
		return func() tea.Msg {
			snap, err := mcp.RunAdminClosedJob(mcp.AdminRunClosedJobRequest{Name: name})
			base := fetchJobsControlCmd()().(jobsControlDataMsg)
			if err != nil {
				base.actionErr = err
			} else {
				base.notice = i18n.Tf("已觸發 %s -> %s（%s）", name, snap.JobID, snap.Status)
			}
			return base
		}
	}
	keys := make([]string, 0, len(tpl.Params))
	for k := range tpl.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	c.runningTpl = name
	c.runKeys = keys
	c.runSpecs = tpl.Params
	c.runIdx = 0
	c.runVals = map[string]any{}
	c.runInput = tpl.Params[keys[0]].Default
	return nil
}

func (m *tuiModel) handleJobsControlKey(key string, msg tea.KeyPressMsg) (bool, tea.Cmd) {
	c := &m.jobMgr.ctrl

	if c.confirm != "" {
		switch key {
		case "y", "enter":
			action := c.confirm
			c.confirm = ""
			return true, func() tea.Msg {
				var err error
				var notice string
				if action == "seal" {
					_, err = mcp.SealAdminClosedJobs()
					notice = i18n.T("已封存啟用 (seal) Closed Jobs")
				} else {
					_, err = mcp.UnsealAdminClosedJobs()
					notice = i18n.T("已解封停用 (unseal) Closed Jobs")
				}
				base := fetchJobsControlCmd()().(jobsControlDataMsg)
				base.notice = notice
				base.actionErr = err
				return base
			}
		case "n", "esc":
			c.confirm = ""
			return true, nil
		}
		return true, nil
	}

	if c.pickingTpl {
		names := c.sealedTemplateNames()
		switch key {
		case "esc", "q":
			c.pickingTpl = false
		case "up", "k":
			c.tplIdx = max(c.tplIdx-1, 0)
		case "down", "j":
			c.tplIdx = min(c.tplIdx+1, max(len(names)-1, 0))
		case "enter":
			c.pickingTpl = false
			if len(names) > 0 {
				return true, m.startTemplateRunForm(names[min(c.tplIdx, len(names)-1)])
			}
		}
		return true, nil
	}

	if c.runningTpl != "" {
		switch key {
		case "esc":
			c.runningTpl = ""
			c.runInput = ""
			return true, nil
		case "backspace":
			if r := []rune(c.runInput); len(r) > 0 {
				c.runInput = string(r[:len(r)-1])
			}
			return true, nil
		case "enter":
			pName := c.runKeys[c.runIdx]
			spec := c.runSpecs[pName]
			val := strings.TrimSpace(c.runInput)
			if val == "" && spec.Default != "" {
				val = spec.Default
			}
			if val != "" {
				c.runVals[pName] = val
			}
			c.runInput = ""
			c.runIdx++
			if c.runIdx >= len(c.runKeys) {
				tplName := c.runningTpl
				params := c.runVals
				c.runningTpl = ""
				return true, func() tea.Msg {
					snap, err := mcp.RunAdminClosedJob(mcp.AdminRunClosedJobRequest{
						Name:   tplName,
						Params: params,
					})
					base := fetchJobsControlCmd()().(jobsControlDataMsg)
					if err != nil {
						base.actionErr = err
					} else {
						base.notice = i18n.Tf("已觸發 %s -> %s（%s）", tplName, snap.JobID, snap.Status)
					}
					return base
				}
			}
			return true, nil
		default:
			if t := msg.Text; t != "" {
				c.runInput += t
			}
			return true, nil
		}
	}

	if c.editTpl {
		switch key {
		case "esc":
			c.editTpl = false
			c.editInput = ""
			return true, nil
		case "backspace":
			if r := []rune(c.editInput); len(r) > 0 {
				c.editInput = string(r[:len(r)-1])
			}
			return true, nil
		case "enter":
			raw := strings.TrimSpace(c.editInput)
			c.editTpl = false
			c.editInput = ""
			return true, func() tea.Msg {
				var doc mcp.ClosedJobsDraftDoc
				if err := json.Unmarshal([]byte(raw), &doc); err != nil {
					base := fetchJobsControlCmd()().(jobsControlDataMsg)
					base.actionErr = fmt.Errorf("JSON error: %w", err)
					return base
				}
				_, err := mcp.SaveAdminClosedJobsDraft(doc)
				base := fetchJobsControlCmd()().(jobsControlDataMsg)
				if err != nil {
					base.actionErr = err
				} else {
					base.notice = i18n.T("已儲存 Closed Jobs 草稿（按 s 封存啟用）")
				}
				return base
			}
		default:
			if t := msg.Text; t != "" {
				c.editInput += t
			}
			return true, nil
		}
	}

	requireDaemon := func() bool {
		if !c.daemonOK {
			m.jobMgr.statusMsg = i18n.T("離線唯讀：此操作需要本機 daemon 連線")
			return false
		}
		return true
	}

	if !m.jobMgr.searching && m.jobMgr.confirmKillID == "" {
		switch key {
		case "m":
			c.advanced = !c.advanced
			if !c.advanced {
				c.tab = jobsTabJobs
			} else if c.tab == jobsTabJobs {
				c.tab = jobsTabTemplates
			}
			m.refresh()
			return true, fetchJobsControlCmd()
		case "1", "2", "3", "4", "5":
			c.tab = int(key[0] - '1')
			c.advanced = c.tab != jobsTabJobs
			m.jobMgr.statusMsg = ""
			m.refresh()
			return true, fetchJobsControlCmd()
		case "s":
			if requireDaemon() {
				c.confirm = "seal"
			}
			return true, nil
		case "u":
			if requireDaemon() {
				c.confirm = "unseal"
			}
			return true, nil
		case "t":
			if !requireDaemon() {
				return true, nil
			}
			if c.tab == jobsTabTemplates {
				names := c.templateNames()
				if len(names) > 0 {
					return true, m.startTemplateRunForm(names[min(c.tplIdx, len(names)-1)])
				}
				return true, nil
			}
			if len(c.sealedTemplateNames()) == 0 {
				m.jobMgr.statusMsg = i18n.T("尚無已封存範本，請先按 s 封存啟用")
				return true, nil
			}
			c.pickingTpl = true
			c.tplIdx = 0
			return true, nil
		case "q", "esc", "f4":
			if c.tab != jobsTabJobs && key == "esc" {
				c.tab = jobsTabJobs
				c.advanced = false
				m.refresh()
				return true, nil
			}
			m.closeJobManager()
			return true, nil
		}
	}

	if c.tab == jobsTabJobs {
		if key == "a" && !m.jobMgr.searching && m.jobMgr.confirmKillID == "" {
			if sel, ok := m.selectedJob(); ok {
				if ev, found := c.unackedEventForJob(sel.ID); found {
					if !requireDaemon() {
						return true, nil
					}
					return true, func() tea.Msg {
						_, err := mcp.AckAdminOutbox(ev.EventID)
						base := fetchJobsControlCmd()().(jobsControlDataMsg)
						base.actionErr = err
						if err == nil {
							base.notice = i18n.Tf("已確認回條 (ack) %s", ev.EventID)
						}
						return base
					}
				}
				m.jobMgr.statusMsg = i18n.T("此任務無待確認的 Outbox 事件")
			}
			return true, nil
		}
		return false, nil
	}

	switch c.tab {
	case jobsTabQueue:
		switch key {
		case "up", "k":
			c.queueIdx = max(c.queueIdx-1, 0)
		case "down", "j":
			c.queueIdx = min(c.queueIdx+1, max(len(c.queue)-1, 0))
		case "x", "K":
			if !requireDaemon() || len(c.queue) == 0 {
				return true, nil
			}
			id := c.queue[c.queueIdx].JobID
			return true, killJobAdminCmd(id)
		case "r":
			return true, fetchJobsControlCmd()
		}
	case jobsTabTemplates:
		names := c.templateNames()
		switch key {
		case "up", "k":
			c.tplIdx = max(c.tplIdx-1, 0)
		case "down", "j":
			c.tplIdx = min(c.tplIdx+1, max(len(names)-1, 0))
		case "r":
			return true, fetchJobsControlCmd()
		case "I":
			if !requireDaemon() {
				return true, nil
			}
			return true, func() tea.Msg {
				n, _, err := mcp.ImportLegacyAdminClosedJobs(false)
				base := fetchJobsControlCmd()().(jobsControlDataMsg)
				base.actionErr = err
				if err == nil {
					base.notice = i18n.Tf("已匯入 %d 個舊範本至草稿（按 s 封存啟用）", n)
				}
				return base
			}
		case "e":
			if !requireDaemon() {
				return true, nil
			}
			b, _ := json.Marshal(c.closed.Draft)
			c.editInput = string(b)
			c.editTpl = true
		case "enter":
			if !requireDaemon() || len(names) == 0 {
				return true, nil
			}
			return true, m.startTemplateRunForm(names[min(c.tplIdx, len(names)-1)])
		}
	case jobsTabOutbox:
		switch key {
		case "up", "k":
			c.outboxIdx = max(c.outboxIdx-1, 0)
		case "down", "j":
			c.outboxIdx = min(c.outboxIdx+1, max(len(c.outbox)-1, 0))
		case "r":
			if !requireDaemon() || len(c.outbox) == 0 {
				return true, fetchJobsControlCmd()
			}
			id := c.outbox[c.outboxIdx].EventID
			return true, func() tea.Msg {
				_, err := mcp.RetryAdminOutbox(id)
				base := fetchJobsControlCmd()().(jobsControlDataMsg)
				base.actionErr = err
				if err == nil {
					base.notice = i18n.Tf("已重送 %s", id)
				}
				return base
			}
		case "a":
			if !requireDaemon() || len(c.outbox) == 0 {
				return true, nil
			}
			id := c.outbox[c.outboxIdx].EventID
			return true, func() tea.Msg {
				_, err := mcp.AckAdminOutbox(id)
				base := fetchJobsControlCmd()().(jobsControlDataMsg)
				base.actionErr = err
				if err == nil {
					base.notice = i18n.Tf("已確認回條 (ack) %s", id)
				}
				return base
			}
		}
	case jobsTabAudit:
		switch key {
		case "up", "k":
			c.auditIdx = max(c.auditIdx-1, 0)
		case "down", "j":
			c.auditIdx = min(c.auditIdx+1, max(len(c.audit)-1, 0))
		case "r":
			return true, fetchJobsControlCmd()
		}
	}
	return true, nil
}

func (m tuiModel) jobsControlModalHint(w int) (string, bool) {
	c := m.jobMgr.ctrl
	switch {
	case c.confirm == "seal":
		return warnStyle.Render(i18n.Tf("確認封存啟用 (seal) 目前草稿（%d 範本 · %d 項變更）？[y/Enter] 確定 · [n/Esc] 取消", len(c.closed.Draft.Jobs), len(c.closed.Diff))), true
	case c.confirm == "unseal":
		return warnStyle.Render(i18n.T("確認解封停用 (unseal) Closed Jobs？[y/Enter] 確定 · [n/Esc] 取消")), true
	case c.pickingTpl:
		names := c.sealedTemplateNames()
		sel := ""
		if len(names) > 0 {
			sel = names[min(c.tplIdx, len(names)-1)]
		}
		return accentStyle.Render(i18n.Tf("選擇範本手動觸發：%s（↑↓ 選 · Enter 執行 · Esc 取消）", sel)), true
	case c.runningTpl != "":
		pk := c.runKeys[c.runIdx]
		ps := c.runSpecs[pk]
		return accentStyle.Render(fmt.Sprintf("%s · %s (%s): %s█", c.runningTpl, pk, ps.Type, c.runInput)), true
	case c.editTpl:
		return accentStyle.Render(i18n.T("草稿 JSON（Enter 儲存 · Esc 取消）: ") + truncateLine(c.editInput, max(w-40, 10)) + "█"), true
	}
	return "", false
}

func (m tuiModel) renderJobsControlView(w, h int) string {
	c := m.jobMgr.ctrl
	title := brandBadgeStyle.Render("✦ " + i18n.T("/jobs 任務與範本中心"))
	var hint string
	if mh, ok := m.jobsControlModalHint(w); ok {
		hint = mh
	} else if m.jobMgr.statusMsg != "" {
		hint = noticeStyle.Render(m.jobMgr.statusMsg)
	} else {
		switch c.tab {
		case jobsTabQueue:
			hint = subtleStyle.Render(i18n.T("x/K 取消排隊 · r 刷新 · m 收合進階 · Esc 回主畫面"))
		case jobsTabTemplates:
			hint = subtleStyle.Render(i18n.T("Enter/t 執行 · e 編輯草稿 · s 封存啟用 · u 解封停用 · I 匯入舊檔 · m 收合進階"))
		case jobsTabOutbox:
			hint = subtleStyle.Render(i18n.T("r 重送 · a 確認回條(ack) · m 收合進階 · Esc 回主畫面"))
		default:
			hint = subtleStyle.Render(i18n.T("↑↓ 捲動 · r 刷新 · m 收合進階 · Esc 回主畫面"))
		}
	}

	rows := []string{
		padToWidth(title, w),
		m.jobsStatusBanner(w),
		padToWidth("  "+hint, w),
	}
	bodyH := max(h-4, 1)
	var body []string
	switch c.tab {
	case jobsTabQueue:
		if len(c.queue) == 0 {
			body = append(body, subtleStyle.Render("  "+i18n.T("（排隊佇列為空）")))
		} else {
			for i, q := range c.queue {
				line := fmt.Sprintf("  #%d  ⏳ %s  %-20s  src=%s  at=%s", i+1, q.JobID, q.JobName, q.TriggerSource, q.QueuedAt)
				if i == c.queueIdx {
					line = selectedRowStyle.Render(line)
				}
				body = append(body, padToWidth(line, w))
			}
		}
	case jobsTabTemplates:
		hashShort := c.closed.SealedSHA256
		if len(hashShort) > 12 {
			hashShort = hashShort[:12]
		}
		body = append(body, padToWidth(fmt.Sprintf("  %s=%s  sha256=%s  diff=%d",
			i18n.T("狀態"), c.closed.Status, hashShort, len(c.closed.Diff)), w))
		if c.closed.Error != "" {
			body = append(body, padToWidth(warnStyle.Render("  "+c.closed.Error), w))
		}
		names := c.templateNames()
		if len(names) == 0 {
			body = append(body, subtleStyle.Render("  "+i18n.T("（尚無範本；請讓 Muse 寫草稿，或按 I 匯入舊檔 / e 編輯）")))
		} else {
			for i, name := range names {
				_, inDraft := c.closed.Draft.Jobs[name]
				inSealed := false
				if c.closed.Sealed != nil {
					_, inSealed = c.closed.Sealed.Jobs[name]
				}
				tag := i18n.T("草稿")
				if inSealed && inDraft {
					tag = i18n.T("已封存+草稿")
				} else if inSealed {
					tag = i18n.T("已封存")
				}
				tpl := c.closed.Draft.Jobs[name]
				if !inDraft && c.closed.Sealed != nil {
					tpl = c.closed.Sealed.Jobs[name]
				}
				line := fmt.Sprintf("  %-22s  [%-10s]  %-9s  params=%d  %s", name, tag, tpl.Effect, len(tpl.Params), tpl.Description)
				if i == c.tplIdx {
					line = selectedRowStyle.Render(line)
				}
				body = append(body, padToWidth(line, w))
			}
		}
	case jobsTabOutbox:
		if len(c.outbox) == 0 {
			body = append(body, subtleStyle.Render("  "+i18n.T("（Outbox 為空）")))
		} else {
			for i, ev := range c.outbox {
				line := fmt.Sprintf("  %s  %-7s  %-12s  job=%s  tries=%d  %s", ev.EventID, ev.DeliveryState, ev.Status, ev.JobID, ev.Attempts, ev.LastError)
				if i == c.outboxIdx {
					line = selectedRowStyle.Render(line)
				}
				body = append(body, padToWidth(line, w))
			}
		}
	case jobsTabAudit:
		if len(c.audit) == 0 {
			body = append(body, subtleStyle.Render("  "+i18n.T("（尚無稽核紀錄）")))
		} else {
			for i, rec := range c.audit {
				line := fmt.Sprintf("  %s  %-22s  %s", rec.Time, rec.Event, rec.Summary)
				if i == c.auditIdx {
					line = selectedRowStyle.Render(line)
				}
				body = append(body, padToWidth(line, w))
			}
		}
	}
	for len(body) < bodyH {
		body = append(body, "")
	}
	rows = append(rows, body[:bodyH]...)
	return padEditorRows(rows, h)
}
