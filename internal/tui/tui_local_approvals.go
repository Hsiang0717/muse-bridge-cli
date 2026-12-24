package tui

// Local computer Approval Gate UI (separate from official cloud approvals):
//   - Polls local daemon admin IPC for pending requests (with nonce) and policy state.
//   - Official cloud approvals ALWAYS take focus priority over local approvals.
//   - 400ms Enter debounce after modal open prevents accidental double-Enter.
//   - Distinct visual badges: [官方雲端 · 付款／帳密／對外連線] vs [本機電腦 · 檔案與指令].
//   - Live i18n rendering from daemon's structured English codes.
//   - 3 default options (+ More options), secondary confirm for persistent grants.

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

const approvalEnterDebounce = 400 * time.Millisecond

type localApprovalsMsg struct {
	state mcp.AdminApprovalsState
	err   error
}

type localApprovalDecidedMsg struct {
	id  string
	res mcp.DecideResult
	err error
}

type localApprovalModeMsg struct {
	state  mcp.AdminApprovalsState
	notice string
	err    error
}

type localApprovalChoice struct {
	Label             string
	Decision          string
	TTL               string
	ConfirmPersistent bool
}

type tuiLocalApprovalState struct {
	localPending        []mcp.PendingApproval
	localGrants         []mcp.MemoryGrant
	localPolicyStatus   string
	localPolicyDiff     []mcp.PolicyDiffItem
	localProfile        string
	localLocked         bool
	localPausedUntil    string
	localPickerOpen     bool
	localPickerIdx      int
	localPickerMore     bool
	localPickerConfirm  bool // secondary confirmation for persistent allow
	localPickerOpenedAt time.Time
	localDeciding       bool
	localSelectedID     string
	editor              approvalEditorState
}

func (s tuiLocalApprovalState) selectedPendingIndex() int {
	if len(s.localPending) == 0 {
		return -1
	}
	if s.localSelectedID != "" {
		for i, p := range s.localPending {
			if p.ID == s.localSelectedID {
				return i
			}
		}
	}
	return 0
}

func (m *tuiModel) resetLocalPickerChoice() {
	m.localPickerIdx = 0
	m.localPickerMore = false
	m.localPickerConfirm = false
	m.localPickerOpenedAt = time.Now()
}

func (m *tuiModel) selectLocalPendingByOffset(delta int) bool {
	if len(m.localPending) <= 1 {
		return false
	}
	cur := m.selectedPendingIndex()
	next := (cur + delta + len(m.localPending)) % len(m.localPending)
	if next == cur {
		return false
	}
	m.localSelectedID = m.localPending[next].ID
	m.resetLocalPickerChoice()
	return true
}

func localPendingShortFact(p mcp.PendingApproval, maxRunes int) string {
	fact := session.SanitizeDisplayText(p.CommandOrPath)
	if fact == "" {
		fact = session.SanitizeDisplayText(p.Summary)
	}
	fact = strings.Join(strings.Fields(fact), " ")
	if maxRunes > 3 {
		if r := []rune(fact); len(r) > maxRunes {
			fact = string(r[:maxRunes-1]) + "…"
		}
	}
	return fact
}

func (s tuiLocalApprovalState) localApprovalActive() bool {
	if !s.localPickerOpen {
		return false
	}
	return len(s.localPending) > 0 || s.localPolicyStatus == "hash_mismatch" || s.localPolicyStatus == "corrupt"
}

func fetchLocalApprovalsCmd() tea.Cmd {
	return func() tea.Msg {
		st, err := mcp.FetchAdminApprovalsState()
		return localApprovalsMsg{state: st, err: err}
	}
}

func localRiskLabel(risk string) string {
	switch risk {
	case mcp.RiskSafe:
		return i18n.T("唯讀查詢（低風險）")
	case mcp.RiskNormal:
		return i18n.T("建置／測試（會在專案內執行程式）")
	case mcp.RiskRoutineChange:
		return i18n.T("例行開發異動（需要確認）")
	case mcp.RiskHighRisk:
		return i18n.T("高風險／系統與對外操作")
	case mcp.RiskDestructive:
		return i18n.T("不可復原操作（刪除／覆蓋／終止）")
	default:
		return risk
	}
}

func localImpactLabel(code string) string {
	switch code {
	case "in_project":
		return i18n.T("專案資料夾內")
	case "outside_project":
		return i18n.T("專案資料夾外")
	case "system_config":
		return i18n.T("系統設定")
	default:
		return i18n.T("未知範圍")
	}
}

func localNetworkLabel(code string) string {
	switch code {
	case "network_or_remote":
		return i18n.T("會連網或傳送資料")
	default:
		return i18n.T("僅本機")
	}
}

func localReversibilityLabel(code string) string {
	switch code {
	case "irreversible":
		return i18n.T("不可復原")
	case "partially_reversible":
		return i18n.T("部分可復原")
	default:
		return i18n.T("可復原")
	}
}

func localOptionsFor(p mcp.PendingApproval, more bool) []localApprovalChoice {
	if more {
		opts := []localApprovalChoice{
			{Label: i18n.T("只准這一次（建議）"), Decision: mcp.DecisionApproveOnce},
		}
		if p.AllowGrant {
			opts = append(opts,
				localApprovalChoice{Label: i18n.T("允許 15 分鐘"), Decision: mcp.DecisionApproveGrant, TTL: "15m"},
				localApprovalChoice{Label: i18n.T("允許 1 小時"), Decision: mcp.DecisionApproveGrant, TTL: "1h"},
				localApprovalChoice{Label: i18n.T("允許 4 小時"), Decision: mcp.DecisionApproveGrant, TTL: "4h"},
			)
			if p.AllowPersistent {
				opts = append(opts, localApprovalChoice{
					Label: i18n.T("持續核准（全域，需二次確認）"), Decision: mcp.DecisionApprovePersistent,
				})
			}
		}
		opts = append(opts,
			localApprovalChoice{Label: i18n.T("這次拒絕"), Decision: mcp.DecisionDenyOnce},
			localApprovalChoice{Label: i18n.T("持續拒絕（至撤銷或重啟）"), Decision: mcp.DecisionDenyPersistent},
		)
		return opts
	}
	opts := []localApprovalChoice{
		{Label: i18n.T("只准這一次（建議）"), Decision: mcp.DecisionApproveOnce},
	}
	if p.AllowGrant {
		opts = append(opts, localApprovalChoice{
			Label: i18n.T("接下來 1 小時允許同類"), Decision: mcp.DecisionApproveGrant, TTL: "1h",
		})
	}
	opts = append(opts, localApprovalChoice{Label: i18n.T("這次拒絕"), Decision: mcp.DecisionDenyOnce})
	return opts
}

func (m *tuiModel) handleLocalApprovalsMsg(msg localApprovalsMsg) {
	if msg.err != nil {
		return
	}
	st := msg.state
	prevCount := len(m.localPending)
	prevID := m.localSelectedID
	prevIdx := m.selectedPendingIndex()
	tamperChanged := st.PolicyStatus != m.localPolicyStatus &&
		(st.PolicyStatus == "hash_mismatch" || st.PolicyStatus == "corrupt")
	m.localPending = st.Pending
	m.localGrants = st.Grants
	m.localPolicyStatus = st.PolicyStatus
	m.localPolicyDiff = st.PolicyDiff
	m.localProfile = st.Profile
	m.localLocked = st.Locked
	m.localPausedUntil = st.PausedUntil
	if len(m.localPending) == 0 && st.PolicyStatus != "hash_mismatch" && st.PolicyStatus != "corrupt" {
		m.localPickerOpen = false
		m.localSelectedID = ""
		m.resetLocalPickerChoice()
		m.layout()
		m.refresh()
		return
	}
	if len(m.localPending) > 0 {
		foundSelected := false
		if prevID != "" {
			for _, p := range m.localPending {
				if p.ID == prevID {
					foundSelected = true
					break
				}
			}
		}
		if !foundSelected {
			nextIdx := prevIdx
			if nextIdx < 0 {
				nextIdx = 0
			}
			if nextIdx >= len(m.localPending) {
				nextIdx = len(m.localPending) - 1
			}
			m.localSelectedID = m.localPending[nextIdx].ID
			m.resetLocalPickerChoice()
			if !m.localDeciding && !m.approvalActive() {
				m.localPickerOpen = true
				m.comp = completionState{}
				m.layout()
			}
		} else if (len(m.localPending) != prevCount || tamperChanged) && !m.localPickerOpen && !m.localDeciding && !m.approvalActive() {
			m.localPickerOpen = true
			m.localPickerOpenedAt = time.Now()
			m.comp = completionState{}
			m.layout()
		} else if (len(m.localPending) != prevCount || tamperChanged) && (m.localPickerOpen || m.approvalActive()) {
			m.layout()
		}
	} else if tamperChanged && !m.localDeciding && !m.approvalActive() {
		m.localPickerOpen = true
		m.resetLocalPickerChoice()
		m.comp = completionState{}
		m.layout()
	} else if (len(m.localPending) != prevCount || tamperChanged) && (m.localPickerOpen || m.approvalActive()) {
		m.layout()
	}
	m.refresh()
}

func (m *tuiModel) handleLocalApprovalDecidedMsg(msg localApprovalDecidedMsg) {
	m.localDeciding = false
	if msg.err != nil {
		m.lines = append(m.lines, toolStyle.Render(i18n.T("本機授權決定失敗: ")+msg.err.Error()))
		m.layout()
		m.refresh()
		return
	}
	if msg.id != "" {
		removedIdx := -1
		for i, p := range m.localPending {
			if p.ID == msg.id {
				removedIdx = i
				m.localPending = append(m.localPending[:i], m.localPending[i+1:]...)
				break
			}
		}
		if removedIdx >= 0 && m.localSelectedID == msg.id {
			if len(m.localPending) == 0 {
				m.localSelectedID = ""
				m.localPickerOpen = false
				m.resetLocalPickerChoice()
			} else {
				nextIdx := removedIdx
				if nextIdx >= len(m.localPending) {
					nextIdx = len(m.localPending) - 1
				}
				m.localSelectedID = m.localPending[nextIdx].ID
				m.resetLocalPickerChoice()
				if !m.approvalActive() {
					m.localPickerOpen = true
				}
			}
		}
	}
	r := msg.res
	riskLbl := localRiskLabel(r.Risk)
	switch r.Decision {
	case mcp.DecisionApproveOnce:
		switch {
		case r.AutoExecuted && r.JobID != "":
			m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已允許一次「%s」，已自動開始執行（job_id: %s，可於 /jobs 查看）", riskLbl, r.JobID)))
		case r.ExecError != "":
			m.lines = append(m.lines, warnStyle.Render(i18n.Tf("已允許一次「%s」，但自動執行未啟動：%s", riskLbl, r.ExecError)))
		default:
			m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已允許一次「%s」（5 分鐘內執行有效）", riskLbl)))
		}
	case mcp.DecisionApproveGrant:
		switch {
		case r.AutoExecuted && r.JobID != "":
			m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已允許「%s」（%d 分鐘內有效），已自動開始執行（job_id: %s）", riskLbl, r.ExpiresInMin, r.JobID)))
		case r.ExecError != "":
			m.lines = append(m.lines, warnStyle.Render(i18n.Tf("已允許「%s」（%d 分鐘內有效），但自動執行未啟動：%s", riskLbl, r.ExpiresInMin, r.ExecError)))
		default:
			m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已允許「%s」（%d 分鐘內有效）", riskLbl, r.ExpiresInMin)))
		}
	case mcp.DecisionApprovePersistent:
		switch {
		case r.AutoExecuted && r.JobID != "":
			m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已持續允許「%s」（全域，重啟後自動歸零），已自動開始執行（job_id: %s）", riskLbl, r.JobID)))
		case r.ExecError != "":
			m.lines = append(m.lines, warnStyle.Render(i18n.Tf("已持續允許「%s」（全域，重啟後自動歸零），但自動執行未啟動：%s", riskLbl, r.ExecError)))
		default:
			m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已持續允許「%s」（全域，重啟後自動歸零）", riskLbl)))
		}
	case mcp.DecisionDenyOnce:
		m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已拒絕本次「%s」", riskLbl)))
	case mcp.DecisionDenyPersistent:
		m.lines = append(m.lines, toolStyle.Render(i18n.Tf("已持續拒絕「%s」（重啟後自動歸零）", riskLbl)))
	}
	m.layout()
	m.refresh()
}

func (m *tuiModel) handleLocalApprovalKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if !m.localApprovalActive() {
		return false, nil
	}
	key := msg.String()
	switch key {
	case "shift+up":
		m.scrollLines(-3)
		return true, nil
	case "shift+down":
		m.scrollLines(3)
		return true, nil
	}
	if key == "ctrl+c" {
		return true, tea.Quit
	}
	if key == "esc" {
		switch {
		case m.localPickerConfirm:
			m.localPickerConfirm = false
		case m.localPickerMore:
			m.localPickerMore = false
			m.localPickerIdx = 0
		default:
			m.localPickerOpen = false
		}
		m.layout()
		m.refresh()
		return true, nil
	}
	// Anti-accidental-Enter lock for 400ms after modal open.
	if key == "enter" && time.Since(m.localPickerOpenedAt) < approvalEnterDebounce {
		return true, nil
	}

	// Tamper recovery prompt when no pending item is focused.
	if len(m.localPending) == 0 && (m.localPolicyStatus == "hash_mismatch" || m.localPolicyStatus == "corrupt") {
		switch key {
		case "left", "up", "h", "k", "right", "down", "l", "j", "tab":
			m.localPickerIdx = 1 - (m.localPickerIdx % 2)
			m.refresh()
			return true, nil
		case "1":
			m.localPickerIdx = 0
			m.refresh()
			return true, nil
		case "2":
			m.localPickerIdx = 1
			m.refresh()
			return true, nil
		case "enter":
			m.localPickerOpen = false
			m.layout()
			if m.localPickerIdx == 0 && m.localPolicyStatus == "hash_mismatch" {
				m.refresh()
				return true, func() tea.Msg {
					err := mcp.AckAdminPolicyReload()
					if err != nil {
						return localApprovalModeMsg{err: err}
					}
					st, _ := mcp.FetchAdminApprovalsState()
					return localApprovalModeMsg{state: st, notice: i18n.T("已套用新的本機授權設定並更新基準雜湊")}
				}
			}
			m.setNotice(i18n.T("已保持鎖定模式，可執行 muse approvals lint 查看細節"))
			m.refresh()
			return true, nil
		}
		return true, nil
	}

	selIdx := m.selectedPendingIndex()
	if selIdx < 0 {
		return true, nil
	}
	// Multi-pending switcher (conflict-free with option navigation keys and 1-7).
	if len(m.localPending) > 1 {
		switch key {
		case "[", "pgup":
			m.selectLocalPendingByOffset(-1)
			m.layout()
			m.refresh()
			return true, nil
		case "]", "pgdown":
			m.selectLocalPendingByOffset(1)
			m.layout()
			m.refresh()
			return true, nil
		}
	}
	p := m.localPending[selIdx]
	m.localSelectedID = p.ID
	opts := localOptionsFor(p, m.localPickerMore)
	if m.localPickerConfirm {
		switch key {
		case "y", "Y", "enter":
			m.localPickerConfirm = false
			m.localPickerOpen = len(m.localPending) > 1
			m.localDeciding = true
			m.layout()
			m.refresh()
			return true, func() tea.Msg {
				res, err := mcp.SendAdminApprovalDecision(mcp.DecideRequest{
					ID:                p.ID,
					Nonce:             p.Nonce,
					Decision:          mcp.DecisionApprovePersistent,
					ConfirmPersistent: true,
				})
				return localApprovalDecidedMsg{id: p.ID, res: res, err: err}
			}
		case "n", "N":
			m.localPickerConfirm = false
			m.layout()
			m.refresh()
			return true, nil
		}
		return true, nil
	}

	switch key {
	case "m", "M":
		m.localPickerMore = !m.localPickerMore
		m.localPickerIdx = 0
		m.layout()
		m.refresh()
		return true, nil
	case "left", "up", "h", "k", "shift+tab":
		m.localPickerIdx = (m.localPickerIdx - 1 + len(opts)) % len(opts)
		m.refresh()
		return true, nil
	case "right", "down", "l", "j", "tab":
		m.localPickerIdx = (m.localPickerIdx + 1) % len(opts)
		m.refresh()
		return true, nil
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		if i := int(key[0] - '1'); i < len(opts) {
			m.localPickerIdx = i
		}
		m.refresh()
		return true, nil
	case "home":
		m.localPickerIdx = 0
		m.refresh()
		return true, nil
	case "end":
		if len(opts) > 0 {
			m.localPickerIdx = len(opts) - 1
		}
		m.refresh()
		return true, nil
	case "enter":
		if m.localDeciding || len(opts) == 0 {
			return true, nil
		}
		if m.localPickerIdx >= len(opts) {
			m.localPickerIdx = 0
		}
		opt := opts[m.localPickerIdx]
		if opt.Decision == mcp.DecisionApprovePersistent {
			m.localPickerConfirm = true
			m.layout()
			m.refresh()
			return true, nil
		}
		m.localDeciding = true
		m.localPickerOpen = len(m.localPending) > 1
		m.localPickerMore = false
		m.layout()
		m.refresh()
		return true, func() tea.Msg {
			res, err := mcp.SendAdminApprovalDecision(mcp.DecideRequest{
				ID:       p.ID,
				Nonce:    p.Nonce,
				Decision: opt.Decision,
				TTL:      opt.TTL,
			})
			return localApprovalDecidedMsg{id: p.ID, res: res, err: err}
		}
	}
	return true, nil
}

func (m *tuiModel) localApprovalBoxSections(inner int) (head, body, tail []string) {
	countBadge := i18n.Tf("待確認：官方 %d 件 / 本機 %d 件", len(m.pending), len(m.localPending))
	badge := warnStyle.Render(i18n.T("[本機電腦 · 檔案與指令]")) + "  " + subtleStyle.Render(countBadge)
	head = append(head, wrapLine(badge, inner)...)

	if len(m.localPending) == 0 && (m.localPolicyStatus == "hash_mismatch" || m.localPolicyStatus == "corrupt") {
		if m.localPolicyStatus == "corrupt" {
			body = append(body, wrapLine(errorStyle.Render(i18n.T("政策檔格式損壞，已進入硬鎖定模式。請執行 muse approvals lint 修復。")), inner)...)
		} else {
			body = append(body, wrapLine(warnStyle.Render(i18n.T("偵測到 approval-policy.json 與基準雜湊不符（目前暫時鎖定）。")), inner)...)
		}
		labels := []string{i18n.T("我剛自己改過，套用新設定"), i18n.T("不是我改的，保持鎖定並看紀錄")}
		if m.localPolicyStatus == "corrupt" {
			labels = []string{i18n.T("保持鎖定並查看紀錄"), i18n.T("關閉視窗")}
		}
		for i, lbl := range labels {
			if i == m.localPickerIdx%len(labels) {
				tail = append(tail, wrapLine(selectedRowStyle.Render(fmt.Sprintf(" › [%d] %s ", i+1, lbl)), inner)...)
			} else {
				tail = append(tail, wrapLine(optionNumStyle.Render(fmt.Sprintf("[%d]", i+1))+" "+statusStyle.Render(lbl), inner)...)
			}
		}
		tail = append(tail, wrapLine(subtleStyle.Render(i18n.T("↑/↓ 選擇 · Enter 確認 · Esc 暫時關閉 · F3 重開")), inner)...)
		return head, body, tail
	}

	selIdx := m.selectedPendingIndex()
	if selIdx < 0 {
		return head, body, tail
	}
	p := m.localPending[selIdx]
	if len(m.localPending) > 1 {
		posBadge := i18n.Tf("第 %d / %d 筆", selIdx+1, len(m.localPending))
		body = append(body, wrapLine(accentStyle.Render(posBadge), inner)...)
		const maxListRows = 5
		start, end := pendingListWindow(len(m.localPending), selIdx, maxListRows)
		summaryCap := max(inner-28, 16)
		for i := start; i < end; i++ {
			item := m.localPending[i]
			rowText := fmt.Sprintf("%d. %s: %s", i+1, item.Tool, localPendingShortFact(item, summaryCap))
			if i == selIdx {
				body = append(body, wrapLine(selectedRowStyle.Render(" › "+rowText+" "), inner)...)
			} else {
				body = append(body, wrapLine(subtleStyle.Render("   "+rowText), inner)...)
			}
		}
		if start > 0 || end < len(m.localPending) {
			body = append(body, wrapLine(subtleStyle.Render(i18n.Tf("   （另有 %d 筆未展開，用 [ / ] 或 PgUp/PgDn 切換）", len(m.localPending)-(end-start))), inner)...)
		}
	}
	body = append(body, wrapLine(accentStyle.Render(localRiskLabel(p.Risk))+"  "+subtleStyle.Render("("+p.Tool+")"), inner)...)
	if p.Tool == "muse.exec" {
		body = append(body, wrapLine(subtleStyle.Render(i18n.T("核准後將直接以背景任務自動執行（可於 /jobs 查看日誌或停止）")), inner)...)
	}

	// Top 3 plain-language questions (live i18n from daemon English codes).
	qLine := fmt.Sprintf("%s: %s · %s: %s · %s: %s",
		i18n.T("範圍"), localImpactLabel(p.Questions.ImpactScope),
		i18n.T("連線"), localNetworkLabel(p.Questions.NetworkEffect),
		i18n.T("復原"), localReversibilityLabel(p.Questions.Reversibility),
	)
	body = append(body, wrapLine(statusStyle.Render(qLine), inner)...)

	// Objective facts (AI cannot modify).
	body = append(body, wrapLine(subtleStyle.Render(i18n.T("系統偵測內容（AI 無法修改）:")), inner)...)
	fact := session.SanitizeDisplayText(p.CommandOrPath)
	if fact == "" {
		fact = session.SanitizeDisplayText(p.Summary)
	}
	body = append(body, wrapLine("  "+fact, inner)...)
	if p.TargetDir != "" {
		body = append(body, wrapLine(subtleStyle.Render("  cwd: "+session.SanitizeDisplayText(p.TargetDir)), inner)...)
	}

	// AI explanation + contradiction indicator.
	if p.AgentNote != nil {
		body = append(body, wrapLine(subtleStyle.Render(i18n.T("AI 的說明（僅供參考，不保證正確）:")), inner)...)
		body = append(body, wrapLine("  "+i18n.T("目的: ")+session.SanitizeDisplayText(p.AgentNote.Reason), inner)...)
		body = append(body, wrapLine("  "+i18n.T("影響: ")+session.SanitizeDisplayText(p.AgentNote.Scope), inner)...)
		body = append(body, wrapLine("  "+i18n.T("風險: ")+session.SanitizeDisplayText(p.AgentNote.Risk), inner)...)
		body = append(body, wrapLine("  "+i18n.T("預期: ")+session.SanitizeDisplayText(p.AgentNote.Expected), inner)...)
		if p.Contradiction {
			body = append(body, wrapLine(errorStyle.Render(i18n.T("⚠ AI 的說明與實際指令明顯不符")), inner)...)
		} else {
			body = append(body, wrapLine(subtleStyle.Render(i18n.T("未偵測到明顯字面衝突，仍請確認上方指令內容。")), inner)...)
		}
	}

	if m.localPickerConfirm {
		tail = append(tail, wrapLine(errorStyle.Render(i18n.T("二次確認：確定要「全域持續核准」此類操作直到手動撤銷或重啟？（Y/Enter 確認 · N/Esc 取消）")), inner)...)
		return head, body, tail
	}

	opts := localOptionsFor(p, m.localPickerMore)
	segs := make([]string, 0, len(opts))
	for i, opt := range opts {
		num := fmt.Sprintf("[%d]", i+1)
		if i == m.localPickerIdx {
			segs = append(segs, selectedRowStyle.Render(" › "+num+" "+opt.Label+" "))
		} else {
			segs = append(segs, optionNumStyle.Render(num)+" "+statusStyle.Render(opt.Label))
		}
	}
	tail = append(tail, wrapOptionSegments(segs, inner)...)
	footer := i18n.T("←/→/↑/↓/Tab/Home/End 選 · 1-9 直選 · Enter 送出 · M 更多選項 · Esc 返回/暫收 · F3 重開")
	if len(m.localPending) > 1 {
		footer = i18n.T("[/] 或 PgUp/PgDn 切筆（重設選項） · ←/→/Tab/Home/End 選 · 1-9 直選 · Enter 送出 · M 更多 · Esc 返回/暫收 · F3 重開")
	}
	tail = append(tail, wrapLine(subtleStyle.Render(footer), inner)...)
	return head, body, tail
}

func (m *tuiModel) localApprovalBox() string {
	inner := max(m.view.Width()-4, 20)
	head, body, tail := m.localApprovalBoxSections(inner)
	lines := make([]string, 0, len(head)+len(body)+len(tail))
	lines = append(lines, head...)
	lines = append(lines, body...)
	lines = append(lines, tail...)
	return boxStyle.Width(inner).Render(strings.Join(lines, "\n"))
}

func (m *tuiModel) openLocalApprovalModal() {
	m.panel = panelState{}
	m.editor.open = false
	m.comp = completionState{}
	m.showShortcuts = false
	if idx := m.selectedPendingIndex(); idx >= 0 {
		m.localSelectedID = m.localPending[idx].ID
	}
	m.localPickerOpen = true
	m.localPickerOpenedAt = time.Now()
	m.resetScrollToBottom()
	m.layout()
	m.refresh()
}

func (m *tuiModel) openApprovalsStatusPanel() tea.Cmd {
	lines := []string{
		i18n.T("這是防止 AI 手滑與即時確認的安全閥，不是完全隔離的沙箱。"),
		"",
		fmt.Sprintf("profile: %s · status: %s · locked: %v", m.localProfile, m.localPolicyStatus, m.localLocked),
		i18n.Tf("待確認：官方 %d 件 / 本機 %d 件 · 有效臨時許可: %d", len(m.pending), len(m.localPending), len(m.localGrants)),
	}
	if m.localPausedUntil != "" {
		lines = append(lines, i18n.T("暫停檢查至: ")+m.localPausedUntil)
	}
	if len(m.localPending) > 0 {
		lines = append(lines, "", i18n.T("待確認本機請求:"))
		for _, p := range m.localPending {
			target := session.SanitizeDisplayText(p.CommandOrPath)
			if target == "" {
				target = session.SanitizeDisplayText(p.Summary)
			}
			lines = append(lines, fmt.Sprintf("  • [%s] %s: %s", p.Risk, p.Tool, target))
		}
	}
	lines = append(lines, "", i18n.T("用法: /approvals [status|edit|lock|unlock|pause 30|revoke] · CLI: muse approvals status|lint|diff|trust|allow-dir"))
	m.openPanel(i18n.T("/approvals 本機授權閘門"), lines, nil, 0)
	return fetchLocalApprovalsCmd()
}

func (m *tuiModel) slashApprovals(parts []string) tea.Cmd {
	sub := ""
	if len(parts) >= 2 {
		sub = strings.ToLower(parts[1])
	}
	switch sub {
	case "status":
		return m.openApprovalsStatusPanel()
	case "edit", "config", "settings":
		return m.openApprovalsEditor()
	case "lock", "panic-lock":
		locked := true
		return func() tea.Msg {
			st, err := mcp.SetAdminApprovalMode("", 0, &locked)
			return localApprovalModeMsg{state: st, notice: i18n.T("本機授權已進入緊急鎖定 panic_lock（全部改為先問）"), err: err}
		}
	case "unlock", "panic-unlock":
		locked := false
		return func() tea.Msg {
			st, err := mcp.SetAdminApprovalMode("", -1, &locked)
			return localApprovalModeMsg{state: st, notice: i18n.T("已解除緊急鎖定 panic_lock 並恢復正常授權檢查"), err: err}
		}
	case "off", "pause":
		mins := 30
		if len(parts) >= 3 {
			var parsed int
			if _, err := fmt.Sscanf(parts[2], "%d", &parsed); err == nil && parsed > 0 {
				mins = parsed
			}
		}
		return func() tea.Msg {
			st, err := mcp.SetAdminApprovalMode("", mins, nil)
			return localApprovalModeMsg{state: st, notice: i18n.Tf("已暫停部分確認（%d 分鐘後自動恢復）", mins), err: err}
		}
	case "revoke":
		return func() tea.Msg {
			if err := mcp.RevokeAdminApprovalGrants(""); err != nil {
				return localApprovalModeMsg{err: err}
			}
			st, _ := mcp.FetchAdminApprovalsState()
			return localApprovalModeMsg{state: st, notice: i18n.T("已撤銷全部臨時許可")}
		}
	case "":
		if len(m.localPending) > 0 || m.localPolicyStatus == "hash_mismatch" || m.localPolicyStatus == "corrupt" {
			m.openLocalApprovalModal()
			return fetchLocalApprovalsCmd()
		}
		return m.openApprovalsStatusPanel()
	default:
		m.setNotice(i18n.T("用法: /approvals [status|edit|lock|unlock|pause 30|revoke]"))
		return nil
	}
}
