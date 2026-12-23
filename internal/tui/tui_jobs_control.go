package tui

// Offline-capable /jobs Control Center tabs (Queue / Templates / Outbox / Audit).
// When the local daemon is offline, all tabs degrade gracefully to read-only
// disk reads (queue.json, closed-jobs.{draft,locked}.json, outbox.json,
// approval-audit.jsonl). All mutations require the local daemon IPC.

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

var jobsTabNames = []string{"Jobs", "Queue", "Templates", "Outbox", "Audit"}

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
	queueIdx   int
	tplIdx     int
	outboxIdx  int
	auditIdx   int
	queue      []mcp.QueuedJobEntry
	closed     mcp.ClosedJobsState
	outbox     []mcp.OutboxEvent
	audit      []mcp.ApprovalAuditRecord
	daemonOK   bool
	runningTpl string            // non-empty while filling typed slot form
	runKeys    []string          // ordered param names
	runSpecs   map[string]mcp.ClosedJobParam
	runIdx     int
	runVals    map[string]any
	runInput   string
	confirm    string // "" | "seal" | "unseal"
	editTpl    bool
	editInput  string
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

func (m *tuiModel) jobsTabBar(w int) string {
	parts := make([]string, 0, len(jobsTabNames)+1)
	for i, name := range jobsTabNames {
		label := fmt.Sprintf("%d:%s", i+1, name)
		if i == m.jobMgr.ctrl.tab {
			parts = append(parts, selectedRowStyle.Render(" "+label+" "))
		} else {
			parts = append(parts, subtleStyle.Render(" "+label+" "))
		}
	}
	stateBadge := subtleStyle.Render(i18n.T("[離線唯讀]"))
	if m.jobMgr.ctrl.daemonOK {
		stateBadge = accentStyle.Render(i18n.T("[本機 daemon 已連線]"))
	}
	return padToWidth("  "+strings.Join(parts, " ")+"  "+stateBadge, w)
}

func (m *tuiModel) handleJobsControlKey(key string, msg tea.KeyPressMsg) (bool, tea.Cmd) {
	c := &m.jobMgr.ctrl

	// Top-level tab switching (when not inside a text prompt).
	if c.runningTpl == "" && c.confirm == "" && !c.editTpl && !m.jobMgr.searching && m.jobMgr.confirmKillID == "" {
		switch key {
		case "1", "2", "3", "4", "5":
			c.tab = int(key[0] - '1')
			m.jobMgr.statusMsg = ""
			m.refresh()
			return true, fetchJobsControlCmd()
		case "q", "esc", "f4":
			m.closeJobManager()
			return true, nil
		}
	}

	if c.tab == jobsTabJobs {
		return false, nil
	}

	// Confirmation modal for seal / unseal.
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
					notice = i18n.T("已封存（seal）Closed Jobs 快照")
				} else {
					_, err = mcp.UnsealAdminClosedJobs()
					notice = i18n.T("已解封（unseal）Closed Jobs 草稿")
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

	// Typed parameter slot form for manual trigger.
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

	// Inline draft JSON edit mode (for quick template updates).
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
					base.notice = i18n.T("已儲存 Closed Jobs 草稿")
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
			m.jobMgr.statusMsg = i18n.T("離線模式唯讀：此操作需要本機 daemon 連線")
			return false
		}
		return true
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
		case "s":
			if requireDaemon() {
				c.confirm = "seal"
			}
		case "u":
			if requireDaemon() {
				c.confirm = "unseal"
			}
		case "I":
			if !requireDaemon() {
				return true, nil
			}
			return true, func() tea.Msg {
				n, _, err := mcp.ImportLegacyAdminClosedJobs(false)
				base := fetchJobsControlCmd()().(jobsControlDataMsg)
				base.actionErr = err
				if err == nil {
					base.notice = i18n.Tf("已從舊政策匯入 %d 個範本至草稿", n)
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
		case "enter", "t":
			if !requireDaemon() || len(names) == 0 {
				return true, nil
			}
			name := names[min(c.tplIdx, len(names)-1)]
			var tpl mcp.ClosedJobTemplate
			var ok bool
			if c.closed.Sealed != nil {
				tpl, ok = c.closed.Sealed.Jobs[name]
			}
			if !ok {
				m.jobMgr.statusMsg = i18n.T("此範本尚未封存（seal），請先封存再執行")
				return true, nil
			}
			if len(tpl.Params) == 0 {
				return true, func() tea.Msg {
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
					base.notice = i18n.Tf("已重新排程投遞 %s", id)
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
					base.notice = i18n.Tf("已確認（ack）%s", id)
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

func (m tuiModel) renderJobsControlView(w, h int) string {
	c := m.jobMgr.ctrl
	title := brandBadgeStyle.Render("✦ " + i18n.T("/jobs 控制中心"))
	var hint string
	switch {
	case c.confirm == "seal":
		hint = warnStyle.Render(i18n.T("確認封存（seal）目前草稿並產生 SHA-256？[y/Enter] 確定 · [n/Esc] 取消"))
	case c.confirm == "unseal":
		hint = warnStyle.Render(i18n.T("確認解封（unseal）以重新開放草稿編輯？[y/Enter] 確定 · [n/Esc] 取消"))
	case c.runningTpl != "":
		pk := c.runKeys[c.runIdx]
		ps := c.runSpecs[pk]
		hint = accentStyle.Render(fmt.Sprintf("%s · %s (%s): %s█", c.runningTpl, pk, ps.Type, c.runInput))
	case c.editTpl:
		hint = accentStyle.Render(i18n.T("草稿 JSON（Enter 儲存 · Esc 取消）: ") + truncateLine(c.editInput, max(w-40, 10)) + "█")
	case m.jobMgr.statusMsg != "":
		hint = noticeStyle.Render(m.jobMgr.statusMsg)
	case c.tab == jobsTabQueue:
		hint = subtleStyle.Render(i18n.T("1-5 分頁 · ↑↓ 選 · x/K 取消排隊 · r 刷新 · q/Esc 關"))
	case c.tab == jobsTabTemplates:
		hint = subtleStyle.Render(i18n.T("1-5 分頁 · Enter/t 執行 · e 編輯草稿 · s 封存 · u 解封 · I 匯入舊檔 · q/Esc 關"))
	case c.tab == jobsTabOutbox:
		hint = subtleStyle.Render(i18n.T("1-5 分頁 · ↑↓ 選 · r 重送 · a 確認(ack) · q/Esc 關"))
	default:
		hint = subtleStyle.Render(i18n.T("1-5 分頁 · ↑↓ 捲動 · r 刷新 · q/Esc 關"))
	}

	rows := []string{
		padToWidth(title, w),
		m.jobsTabBar(w),
		padToWidth("  "+hint, w),
	}
	bodyH := max(h-4, 1)
	var body []string
	switch c.tab {
	case jobsTabQueue:
		if len(c.queue) == 0 {
			body = append(body, subtleStyle.Render("  "+i18n.T("（佇列目前為空）")))
		} else {
			for i, q := range c.queue {
				line := fmt.Sprintf("  #%d  %s  %-20s  src=%s  at=%s", i+1, q.JobID, q.JobName, q.TriggerSource, q.QueuedAt)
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
			body = append(body, subtleStyle.Render("  "+i18n.T("（尚無任何範本，按 I 匯入舊檔或 e 編輯草稿）")))
		} else {
			for i, name := range names {
				_, inDraft := c.closed.Draft.Jobs[name]
				_, inSealed := false, false
				if c.closed.Sealed != nil {
					_, inSealed = c.closed.Sealed.Jobs[name]
				}
				tag := "draft"
				if inSealed && inDraft {
					tag = "sealed+draft"
				} else if inSealed {
					tag = "sealed"
				}
				tpl := c.closed.Draft.Jobs[name]
				if !inDraft && c.closed.Sealed != nil {
					tpl = c.closed.Sealed.Jobs[name]
				}
				line := fmt.Sprintf("  %-22s  [%-12s]  %-9s  params=%d  %s", name, tag, tpl.Effect, len(tpl.Params), tpl.Description)
				if i == c.tplIdx {
					line = selectedRowStyle.Render(line)
				}
				body = append(body, padToWidth(line, w))
			}
		}
	case jobsTabOutbox:
		if len(c.outbox) == 0 {
			body = append(body, subtleStyle.Render("  "+i18n.T("（Outbox 目前為空）")))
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
