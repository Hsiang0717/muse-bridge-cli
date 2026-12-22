package tui

// Interactive /approvals policy editor overlay.
// Reads and writes exclusively via the physically separated local admin IPC
// (GET/PUT /admin/approvals/policy with base_sha256 CAS). MCP agents remain
// unable to read raw policy or write control files.

import (
	"encoding/json"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

const (
	editorTabCategories = 0
	editorTabDirs       = 1
	editorTabTools      = 2
	editorTabClosedJobs = 3
)

type localPolicyLoadedMsg struct {
	resp mcp.AdminPolicyResponse
	err  error
}

type localPolicySavedMsg struct {
	resp mcp.AdminPolicyResponse
	err  error
}

type approvalEditorState struct {
	open         bool
	loading      bool
	saving       bool
	tab          int // 0=categories, 1=dirs, 2=tools
	rowIdx       int
	colIdx       int
	offset       int
	baseSHA256   string
	status       string
	origPolicy   mcp.ApprovalPolicy
	draftPolicy  mcp.ApprovalPolicy
	errText      string
	conflict     bool
	addingDir    bool
	dirInput     string
	confirmSave  bool
	pendingDiff  []mcp.PolicyDiffItem
	pendingWarns []mcp.PolicyIssue
	exposureChg  bool
	discardArmed bool
}

func (s tuiLocalApprovalState) approvalEditorOpen() bool {
	return s.editor.open
}

func cloneApprovalPolicy(p mcp.ApprovalPolicy) mcp.ApprovalPolicy {
	raw, err := json.Marshal(p)
	if err != nil {
		return p
	}
	var out mcp.ApprovalPolicy
	if json.Unmarshal(raw, &out) != nil {
		return p
	}
	if out.Directories == nil {
		out.Directories = []mcp.DirectoryRule{}
	}
	if out.Tools == nil {
		out.Tools = map[string]mcp.ToolOverride{}
	}
	return out
}

func fetchLocalPolicyCmd() tea.Cmd {
	return func() tea.Msg {
		resp, err := mcp.FetchAdminApprovalsPolicy()
		return localPolicyLoadedMsg{resp: resp, err: err}
	}
}

func saveLocalPolicyCmd(p mcp.ApprovalPolicy, baseSHA string) tea.Cmd {
	return func() tea.Msg {
		resp, err := mcp.PutAdminApprovalsPolicy(p, baseSHA)
		return localPolicySavedMsg{resp: resp, err: err}
	}
}

func (m *tuiModel) openApprovalsEditor() tea.Cmd {
	m.panel = panelState{}
	m.comp = completionState{}
	m.showShortcuts = false
	m.localPickerOpen = false
	m.editor = approvalEditorState{
		open:    true,
		loading: true,
	}
	m.layout()
	m.refresh()
	return fetchLocalPolicyCmd()
}

func (m *tuiModel) handleLocalPolicyLoadedMsg(msg localPolicyLoadedMsg) {
	m.editor.loading = false
	if msg.err != nil {
		m.editor.errText = i18n.T("讀取本機授權政策失敗: ") + msg.err.Error()
		m.refresh()
		return
	}
	p := cloneApprovalPolicy(msg.resp.Policy)
	m.editor.baseSHA256 = msg.resp.SHA256
	m.editor.status = msg.resp.Status
	m.editor.origPolicy = cloneApprovalPolicy(p)
	m.editor.draftPolicy = p
	m.editor.errText = ""
	m.editor.conflict = false
	m.editor.confirmSave = false
	m.editor.discardArmed = false
	m.editor.addingDir = false
	m.editor.dirInput = ""
	m.clampEditorCursor()
	m.refresh()
}

func (m *tuiModel) handleLocalPolicySavedMsg(msg localPolicySavedMsg) {
	m.editor.saving = false
	m.editor.confirmSave = false
	if msg.err != nil {
		if msg.resp.Error == "policy_conflict" {
			m.editor.conflict = true
			m.editor.errText = i18n.T("設定檔已被外部修改（hash 不符），請按 R 重新載入後再儲存")
		} else if len(msg.resp.Issues) > 0 {
			m.editor.errText = i18n.T("儲存失敗: ") + msg.resp.Issues[0].Message
		} else {
			m.editor.errText = i18n.T("儲存失敗: ") + msg.err.Error()
		}
		m.refresh()
		return
	}
	warnCnt := 0
	for _, it := range msg.resp.Issues {
		if it.Severity == "warning" {
			warnCnt++
		}
	}
	m.editor.open = false
	m.editor.baseSHA256 = msg.resp.SHA256
	m.editor.origPolicy = cloneApprovalPolicy(m.editor.draftPolicy)
	m.localProfile = m.editor.draftPolicy.Profile
	m.localPolicyStatus = "ok"
	if warnCnt > 0 {
		m.setNotice(i18n.Tf("已儲存本機授權政策（含 %d 則警告）", warnCnt))
	} else {
		m.setNotice(i18n.T("已儲存本機授權政策並更新基準雜湊"))
	}
	m.layout()
	m.refresh()
}

type editorCatField struct {
	key  string
	get  func(*mcp.ApprovalPolicy) string
	set  func(*mcp.ApprovalPolicy, string)
	opts []string
}

var modeChoices = []string{mcp.ModeAllow, mcp.ModeAsk, mcp.ModeDeny}
var profileChoices = []string{mcp.ProfileCautious, mcp.ProfileBalanced, mcp.ProfileSmooth}

func editorCategoryFields() []editorCatField {
	return []editorCatField{
		{"profile", func(p *mcp.ApprovalPolicy) string { return p.Profile }, func(p *mcp.ApprovalPolicy, v string) { p.Profile = v }, profileChoices},
		{"unlisted_directory_defaults.read", func(p *mcp.ApprovalPolicy) string { return p.UnlistedDirectoryDefaults.Read }, func(p *mcp.ApprovalPolicy, v string) { p.UnlistedDirectoryDefaults.Read = v }, modeChoices},
		{"unlisted_directory_defaults.write", func(p *mcp.ApprovalPolicy) string { return p.UnlistedDirectoryDefaults.Write }, func(p *mcp.ApprovalPolicy, v string) { p.UnlistedDirectoryDefaults.Write = v }, modeChoices},
		{"unlisted_directory_defaults.exec_cwd", func(p *mcp.ApprovalPolicy) string { return p.UnlistedDirectoryDefaults.ExecCwd }, func(p *mcp.ApprovalPolicy, v string) { p.UnlistedDirectoryDefaults.ExecCwd = v }, modeChoices},
		{"categories.read", func(p *mcp.ApprovalPolicy) string { return p.Categories.Read }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Read = v }, modeChoices},
		{"categories.job_read", func(p *mcp.ApprovalPolicy) string { return p.Categories.JobRead }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.JobRead = v }, modeChoices},
		{"categories.write", func(p *mcp.ApprovalPolicy) string { return p.Categories.Write }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Write = v }, modeChoices},
		{"categories.exec.safe", func(p *mcp.ApprovalPolicy) string { return p.Categories.Exec.Safe }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Exec.Safe = v }, modeChoices},
		{"categories.exec.normal", func(p *mcp.ApprovalPolicy) string { return p.Categories.Exec.Normal }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Exec.Normal = v }, modeChoices},
		{"categories.exec.routine_change", func(p *mcp.ApprovalPolicy) string { return p.Categories.Exec.RoutineChange }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Exec.RoutineChange = v }, modeChoices},
		{"categories.exec.high_risk", func(p *mcp.ApprovalPolicy) string { return p.Categories.Exec.HighRisk }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Exec.HighRisk = v }, modeChoices},
		{"categories.exec.destructive", func(p *mcp.ApprovalPolicy) string { return p.Categories.Exec.Destructive }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Exec.Destructive = v }, modeChoices},
		{"categories.job", func(p *mcp.ApprovalPolicy) string { return p.Categories.Job }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Job = v }, modeChoices},
		{"categories.herdr.read_only", func(p *mcp.ApprovalPolicy) string { return p.Categories.Herdr.ReadOnly }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Herdr.ReadOnly = v }, modeChoices},
		{"categories.herdr.default", func(p *mcp.ApprovalPolicy) string { return p.Categories.Herdr.Default }, func(p *mcp.ApprovalPolicy, v string) { p.Categories.Herdr.Default = v }, modeChoices},
		{"auto_exec_config_write_mode", func(p *mcp.ApprovalPolicy) string { return p.AutoExecConfigWriteMode }, func(p *mcp.ApprovalPolicy, v string) { p.AutoExecConfigWriteMode = v }, modeChoices},
	}
}

func cycleOption(opts []string, cur string, dir int) string {
	idx := -1
	for i, o := range opts {
		if o == cur {
			idx = i
			break
		}
	}
	if idx < 0 {
		return opts[0]
	}
	return opts[(idx+dir+len(opts))%len(opts)]
}

func cycleBoolPtr(cur *bool) *bool {
	if cur == nil {
		v := true
		return &v
	}
	if *cur {
		v := false
		return &v
	}
	return nil
}

func fmtBoolPtr(cur *bool) string {
	if cur == nil {
		return "default"
	}
	if *cur {
		return "true"
	}
	return "false"
}

func (m *tuiModel) ensureClosedJobsDraft() *mcp.ClosedJobsPolicy {
	if m.editor.draftPolicy.ClosedJobs == nil {
		m.editor.draftPolicy.ClosedJobs = &mcp.ClosedJobsPolicy{}
	}
	return m.editor.draftPolicy.ClosedJobs
}

func (m *tuiModel) editorRowCount() int {
	switch m.editor.tab {
	case editorTabCategories:
		return len(editorCategoryFields())
	case editorTabDirs:
		return len(m.editor.draftPolicy.Directories)
	case editorTabTools:
		return len(mcp.AllMCPTools)
	case editorTabClosedJobs:
		return 7
	default:
		return 0
	}
}

func (m *tuiModel) clampEditorCursor() {
	n := m.editorRowCount()
	if n == 0 {
		m.editor.rowIdx = 0
		m.editor.offset = 0
		return
	}
	if m.editor.rowIdx >= n {
		m.editor.rowIdx = n - 1
	}
	if m.editor.rowIdx < 0 {
		m.editor.rowIdx = 0
	}
	switch m.editor.tab {
	case editorTabDirs:
		m.editor.colIdx = min(max(m.editor.colIdx, 0), 2)
	case editorTabTools:
		m.editor.colIdx = min(max(m.editor.colIdx, 0), 3)
	default:
		m.editor.colIdx = 0
	}
}

func (m *tuiModel) editorDirty() bool {
	return len(mcp.DiffPolicies(m.editor.origPolicy, m.editor.draftPolicy)) > 0
}

func (m *tuiModel) beginEditorSave() {
	raw, err := json.MarshalIndent(m.editor.draftPolicy, "", "  ")
	if err != nil {
		m.editor.errText = err.Error()
		return
	}
	val := mcp.ValidatePolicy(raw, mcp.ValidatePolicyOpts{CheckFilesystem: true})
	if val.HasErrors() {
		for _, it := range val.Issues {
			if it.Severity == "error" {
				m.editor.errText = fmt.Sprintf("[%s] %s", it.Field, it.Message)
				return
			}
		}
	}
	diffs := mcp.DiffPolicies(m.editor.origPolicy, m.editor.draftPolicy)
	if len(diffs) == 0 {
		m.editor.errText = i18n.T("沒有未儲存的變更")
		return
	}
	var warns []mcp.PolicyIssue
	for _, it := range val.Issues {
		if it.Severity == "warning" {
			warns = append(warns, it)
		}
	}
	expChg := false
	for _, d := range diffs {
		if strings.HasSuffix(d.Field, ".exposure") {
			expChg = true
			break
		}
	}
	m.editor.errText = ""
	m.editor.pendingDiff = diffs
	m.editor.pendingWarns = warns
	m.editor.exposureChg = expChg
	m.editor.confirmSave = true
}

func (m *tuiModel) handleApprovalEditorKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if !m.editor.open {
		return false, nil
	}
	key := msg.String()
	if key == "ctrl+c" {
		return true, tea.Quit
	}
	if m.editor.loading || m.editor.saving {
		if key == "esc" {
			m.editor.open = false
			m.layout()
			m.refresh()
		}
		return true, nil
	}

	// Pre-save diff & warning confirmation overlay.
	if m.editor.confirmSave {
		switch key {
		case "esc", "n", "N":
			m.editor.confirmSave = false
			m.refresh()
		case "enter", "y", "Y":
			m.editor.saving = true
			return true, saveLocalPolicyCmd(m.editor.draftPolicy, m.editor.baseSHA256)
		}
		return true, nil
	}

	// Inline directory add input.
	if m.editor.addingDir {
		switch key {
		case "esc":
			m.editor.addingDir = false
			m.editor.dirInput = ""
		case "backspace":
			if r := []rune(m.editor.dirInput); len(r) > 0 {
				m.editor.dirInput = string(r[:len(r)-1])
			}
		case "enter":
			p := strings.TrimSpace(m.editor.dirInput)
			if p == "" {
				m.editor.addingDir = false
				m.editor.dirInput = ""
				return true, nil
			}
			m.editor.draftPolicy.Directories = append(m.editor.draftPolicy.Directories, mcp.DirectoryRule{
				Path:    p,
				Read:    mcp.ModeAllow,
				Write:   mcp.ModeAllow,
				ExecCwd: mcp.ModeAllow,
			})
			m.editor.rowIdx = len(m.editor.draftPolicy.Directories) - 1
			m.editor.addingDir = false
			m.editor.dirInput = ""
			m.editor.errText = ""
			m.editor.discardArmed = false
		default:
			if msg.Text != "" {
				m.editor.dirInput += msg.Text
			}
		}
		m.refresh()
		return true, nil
	}

	if key != "esc" {
		m.editor.discardArmed = false
	}

	switch key {
	case "esc":
		if m.editor.dirtyOrArmed() {
			return true, nil
		}
		m.editor.open = false
		m.layout()
		m.refresh()
		return true, nil
	case "tab", "shift+tab":
		dir := 1
		if key == "shift+tab" {
			dir = -1
		}
		m.editor.tab = (m.editor.tab + dir + 4) % 4
		m.editor.rowIdx = 0
		m.editor.colIdx = 0
		m.editor.offset = 0
		m.clampEditorCursor()
		m.refresh()
		return true, nil
	case "1":
		m.editor.tab = editorTabCategories
		m.editor.rowIdx, m.editor.colIdx, m.editor.offset = 0, 0, 0
	case "2":
		m.editor.tab = editorTabDirs
		m.editor.rowIdx, m.editor.colIdx, m.editor.offset = 0, 0, 0
	case "3":
		m.editor.tab = editorTabTools
		m.editor.rowIdx, m.editor.colIdx, m.editor.offset = 0, 0, 0
	case "4":
		m.editor.tab = editorTabClosedJobs
		m.editor.rowIdx, m.editor.colIdx, m.editor.offset = 0, 0, 0
	case "up", "k":
		if m.editor.rowIdx > 0 {
			m.editor.rowIdx--
		}
	case "down", "j":
		if m.editor.rowIdx < m.editorRowCount()-1 {
			m.editor.rowIdx++
		}
	case "pgup":
		page := max(m.view.Height()-5, 1)
		m.editor.rowIdx = max(m.editor.rowIdx-page, 0)
	case "pgdown":
		page := max(m.view.Height()-5, 1)
		m.editor.rowIdx = min(m.editor.rowIdx+page, max(m.editorRowCount()-1, 0))
	case "home":
		m.editor.rowIdx = 0
	case "end":
		m.editor.rowIdx = max(m.editorRowCount()-1, 0)
	case "left", "h":
		switch m.editor.tab {
		case editorTabCategories:
			fields := editorCategoryFields()
			if m.editor.rowIdx < len(fields) {
				f := fields[m.editor.rowIdx]
				f.set(&m.editor.draftPolicy, cycleOption(f.opts, f.get(&m.editor.draftPolicy), -1))
				m.editor.errText = ""
			}
		case editorTabDirs:
			if m.editor.colIdx > 0 {
				m.editor.colIdx--
			}
		case editorTabTools:
			if m.editor.colIdx > 0 {
				m.editor.colIdx--
			}
		case editorTabClosedJobs:
			m.cycleEditorCurrentCell(-1)
		}
	case "right", "l":
		switch m.editor.tab {
		case editorTabCategories:
			fields := editorCategoryFields()
			if m.editor.rowIdx < len(fields) {
				f := fields[m.editor.rowIdx]
				f.set(&m.editor.draftPolicy, cycleOption(f.opts, f.get(&m.editor.draftPolicy), 1))
				m.editor.errText = ""
			}
		case editorTabDirs:
			if m.editor.colIdx < 2 {
				m.editor.colIdx++
			}
		case editorTabTools:
			if m.editor.colIdx < 3 {
				m.editor.colIdx++
			}
		case editorTabClosedJobs:
			m.cycleEditorCurrentCell(1)
		}
	case "enter", " ", "space":
		m.cycleEditorCurrentCell(1)
	case "a", "A":
		if m.editor.tab == editorTabDirs {
			m.editor.addingDir = true
			m.editor.dirInput = ""
			m.editor.errText = ""
		}
	case "d", "D", "delete":
		if m.editor.tab == editorTabDirs && len(m.editor.draftPolicy.Directories) > 0 {
			i := m.editor.rowIdx
			m.editor.draftPolicy.Directories = append(m.editor.draftPolicy.Directories[:i], m.editor.draftPolicy.Directories[i+1:]...)
			m.clampEditorCursor()
			m.editor.errText = ""
		}
	case "r", "R":
		if m.editor.conflict {
			m.editor.loading = true
			m.refresh()
			return true, fetchLocalPolicyCmd()
		}
		if m.editor.tab == editorTabTools && m.editor.rowIdx < len(mcp.AllMCPTools) {
			delete(m.editor.draftPolicy.Tools, mcp.AllMCPTools[m.editor.rowIdx])
			m.editor.errText = ""
		}
	case "ctrl+s", "s", "S":
		m.beginEditorSave()
	}
	m.refresh()
	return true, nil
}

func (e *approvalEditorState) dirtyOrArmed() bool {
	if len(mcp.DiffPolicies(e.origPolicy, e.draftPolicy)) == 0 {
		return false
	}
	if !e.discardArmed {
		e.discardArmed = true
		e.errText = i18n.T("有未儲存的變更，再按一次 Esc 放棄（或按 S 儲存）")
		return true
	}
	return false
}

func (m *tuiModel) cycleEditorCurrentCell(dir int) {
	switch m.editor.tab {
	case editorTabCategories:
		fields := editorCategoryFields()
		if m.editor.rowIdx < len(fields) {
			f := fields[m.editor.rowIdx]
			f.set(&m.editor.draftPolicy, cycleOption(f.opts, f.get(&m.editor.draftPolicy), dir))
			m.editor.errText = ""
		}
	case editorTabDirs:
		if m.editor.rowIdx >= len(m.editor.draftPolicy.Directories) {
			return
		}
		d := &m.editor.draftPolicy.Directories[m.editor.rowIdx]
		switch m.editor.colIdx {
		case 0:
			d.Read = cycleOption(modeChoices, d.Read, dir)
		case 1:
			d.Write = cycleOption(modeChoices, d.Write, dir)
		case 2:
			d.ExecCwd = cycleOption(modeChoices, d.ExecCwd, dir)
		}
		m.editor.errText = ""
	case editorTabTools:
		if m.editor.rowIdx >= len(mcp.AllMCPTools) {
			return
		}
		name := mcp.AllMCPTools[m.editor.rowIdx]
		if m.editor.draftPolicy.Tools == nil {
			m.editor.draftPolicy.Tools = map[string]mcp.ToolOverride{}
		}
		ov := m.editor.draftPolicy.Tools[name]
		switch m.editor.colIdx {
		case 0:
			cur := ov.Exposure
			if cur == "" {
				cur = mcp.ExposureExposed
			}
			ov.Exposure = cycleOption([]string{mcp.ExposureExposed, mcp.ExposureHidden}, cur, dir)
		case 1:
			ov.Mode = cycleOption([]string{"", mcp.ModeAllow, mcp.ModeAsk, mcp.ModeDeny}, ov.Mode, dir)
		case 2:
			ov.AllowGrant = cycleBoolPtr(ov.AllowGrant)
		case 3:
			ov.AllowPersistent = cycleBoolPtr(ov.AllowPersistent)
		}
		m.editor.draftPolicy.Tools[name] = ov
		m.editor.errText = ""
	case editorTabClosedJobs:
		cj := m.ensureClosedJobsDraft()
		toggleBool := func(cur *bool, def bool) *bool {
			v := def
			if cur != nil {
				v = *cur
			}
			nv := !v
			return &nv
		}
		switch m.editor.rowIdx {
		case 0:
			cj.Enabled = !cj.Enabled
		case 1:
			cj.DenyRawExec = toggleBool(cj.DenyRawExec, true)
		case 2:
			cj.AllowReadOnlyTools = toggleBool(cj.AllowReadOnlyTools, true)
		case 3:
			cj.RequireApprovalForWrites = toggleBool(cj.RequireApprovalForWrites, true)
		case 4:
			cj.DisableGrants = toggleBool(cj.DisableGrants, true)
		case 5:
			cj.DisablePause = toggleBool(cj.DisablePause, true)
		case 6:
			cur := cj.HerdrControlMode
			if cur == "" {
				cur = mcp.ModeDeny
			}
			cj.HerdrControlMode = cycleOption([]string{mcp.ModeDeny, mcp.ModeAsk}, cur, dir)
		}
		m.editor.errText = ""
	}
}

func (m tuiModel) approvalEditorView() string {
	h := max(m.view.Height(), 1)
	w := max(m.width, 40)
	title := brandBadgeStyle.Render("✦ " + i18n.T("/approvals 政策編輯器"))
	if m.editor.dirtyFlag() {
		title += " " + warnStyle.Render(i18n.T("[未儲存]"))
	}
	if m.editor.status != "" && m.editor.status != "ok" {
		title += " " + errorStyle.Render("["+m.editor.status+"]")
	}

	tabs := []string{
		i18n.T("1: 分類與風險"),
		i18n.T("2: 目錄白名單"),
		fmt.Sprintf(i18n.T("3: 工具 (%d)"), len(mcp.AllMCPTools)),
		"4: Closed Jobs",
	}
	var tabParts []string
	for i, t := range tabs {
		if i == m.editor.tab {
			tabParts = append(tabParts, selectedRowStyle.Render(" "+t+" "))
		} else {
			tabParts = append(tabParts, subtleStyle.Render(" "+t+" "))
		}
	}
	rows := []string{
		truncateLine(title, w),
		truncateLine("  "+strings.Join(tabParts, "  "), w),
	}

	if m.editor.loading {
		rows = append(rows, subtleStyle.Render("  "+i18n.T("正在讀取本機授權政策…")))
		return padEditorRows(rows, h)
	}
	if m.editor.saving {
		rows = append(rows, subtleStyle.Render("  "+i18n.T("正在驗證並儲存政策…")))
		return padEditorRows(rows, h)
	}
	if m.editor.confirmSave {
		rows = append(rows, warnStyle.Render("  "+i18n.T("確認儲存以下變更？（Y/Enter 儲存 · N/Esc 返回編輯）")))
		if m.editor.exposureChg {
			rows = append(rows, subtleStyle.Render("  "+i18n.T("注意：無狀態 HTTP MCP 變更 exposure 後，CallTool 會立即生效，但 tools/list 需待用戶端重新連線後更新。")))
		}
		for _, d := range m.editor.pendingDiff {
			badge := "[•]"
			switch d.RiskDelta {
			case "higher":
				badge = warnStyle.Render("[↑]")
			case "lower":
				badge = accentStyle.Render("[↓]")
			}
			rows = append(rows, truncateLine(fmt.Sprintf("  %s %s: %s -> %s", badge, d.Field, d.Before, d.After), w))
		}
		if len(m.editor.pendingWarns) > 0 {
			rows = append(rows, warnStyle.Render("  "+i18n.T("風險警告:")))
			for _, it := range m.editor.pendingWarns {
				rows = append(rows, truncateLine("    ! "+session.SanitizeDisplayText(it.Message), w))
			}
		}
		return padEditorRows(rows, h)
	}

	hint := i18n.T("Tab 切換分頁 · ↑↓ 移動 · ←→/Space/Enter 修改 · S 儲存 · Esc 關閉")
	if m.editor.tab == editorTabDirs {
		hint = i18n.T("Tab 切換 · ↑↓ 選目錄 · ←→ 選權限 · Space 修改 · A 新增 · D 刪除 · S 儲存 · Esc 關閉")
	} else if m.editor.tab == editorTabTools {
		hint = i18n.T("Tab 切換 · ↑↓ 選工具 · ←→ 選欄 · Space 修改 · R 重設 · S 儲存 · Esc 關閉")
	}
	rows = append(rows, truncateLine(subtleStyle.Render("  "+hint), w))
	if m.editor.tab == editorTabTools {
		rows = append(rows, truncateLine(warnStyle.Render("  "+i18n.T("注意：無狀態 HTTP MCP 變更 exposure 後，CallTool 會立即生效，但 tools/list 需待用戶端重新連線後更新。")), w))
	}
	if m.editor.errText != "" {
		rows = append(rows, truncateLine(errorStyle.Render("  "+session.SanitizeDisplayText(m.editor.errText)), w))
	}
	if m.editor.addingDir {
		rows = append(rows, truncateLine(accentStyle.Render("  "+i18n.T("新增目錄絕對路徑: ")+m.editor.dirInput+"█"), w))
	}

	bodyRows := max(h-len(rows), 1)
	var list []string
	switch m.editor.tab {
	case editorTabCategories:
		fields := editorCategoryFields()
		for i, f := range fields {
			val := f.get(&m.editor.draftPolicy)
			line := fmt.Sprintf("  %-36s  [%s]", f.key, val)
			if i == m.editor.rowIdx {
				line = selectedRowStyle.Render(fmt.Sprintf("› %-36s  [%s] ", f.key, val))
			}
			list = append(list, truncateLine(line, w))
		}
	case editorTabDirs:
		if len(m.editor.draftPolicy.Directories) == 0 {
			list = append(list, subtleStyle.Render("  "+i18n.T("目前沒有白名單目錄，按 A 新增絕對路徑。")))
		}
		for i, d := range m.editor.draftPolicy.Directories {
			cols := []string{"read=" + d.Read, "write=" + d.Write, "exec_cwd=" + d.ExecCwd}
			for c := range cols {
				if i == m.editor.rowIdx && c == m.editor.colIdx {
					cols[c] = "[" + cols[c] + "]"
				}
			}
			prefix := "  "
			if i == m.editor.rowIdx {
				prefix = "› "
			}
			line := fmt.Sprintf("%s%s  %s", prefix, session.SanitizeDisplayText(d.Path), strings.Join(cols, "  "))
			if i == m.editor.rowIdx {
				line = selectedRowStyle.Render(line)
			}
			list = append(list, truncateLine(line, w))
		}
	case editorTabTools:
		for i, name := range mcp.AllMCPTools {
			ov := m.editor.draftPolicy.Tools[name]
			exp := ov.Exposure
			if exp == "" {
				exp = mcp.ExposureExposed
			}
			mode := ov.Mode
			if mode == "" {
				mode = "default"
			}
			cols := []string{
				"exposure=" + exp,
				"mode=" + mode,
				"grant=" + fmtBoolPtr(ov.AllowGrant),
				"persist=" + fmtBoolPtr(ov.AllowPersistent),
			}
			for c := range cols {
				if i == m.editor.rowIdx && c == m.editor.colIdx {
					cols[c] = "[" + cols[c] + "]"
				}
			}
			prefix := "  "
			if i == m.editor.rowIdx {
				prefix = "› "
			}
			line := fmt.Sprintf("%s%-15s %s", prefix, name, strings.Join(cols, " "))
			if i == m.editor.rowIdx {
				line = selectedRowStyle.Render(line)
			}
			list = append(list, truncateLine(line, w))
		}
	case editorTabClosedJobs:
		cj := m.editor.draftPolicy.ClosedJobs
		rowsData := []struct {
			k, v string
		}{
			{"closed_jobs.enabled", fmt.Sprint(cj.IsEnabled())},
			{"closed_jobs.deny_raw_exec", fmt.Sprint(cj.DenyRawExecEffective())},
			{"closed_jobs.allow_read_only_tools", fmt.Sprint(cj.AllowReadOnlyEffective())},
			{"closed_jobs.require_approval_for_writes", fmt.Sprint(cj.RequireApprovalForWritesEffective())},
			{"closed_jobs.disable_grants", fmt.Sprint(cj.DisableGrantsEffective())},
			{"closed_jobs.disable_pause", fmt.Sprint(cj.DisablePauseEffective())},
			{"closed_jobs.herdr_control_mode", cj.HerdrControlModeEffective()},
		}
		for i, rd := range rowsData {
			line := fmt.Sprintf("  %-40s  [%s]", rd.k, rd.v)
			if i == m.editor.rowIdx {
				line = selectedRowStyle.Render(fmt.Sprintf("› %-40s  [%s] ", rd.k, rd.v))
			}
			list = append(list, truncateLine(line, w))
		}
		list = append(list, "")
		list = append(list, truncateLine(subtleStyle.Render("  "+i18n.T("已定義的 Closed Job 範本（唯讀，請於 approval-policy.json 維護）:")), w))
		tpls := mcp.ListClosedJobTemplates(m.editor.draftPolicy)
		if len(tpls) == 0 {
			list = append(list, truncateLine(subtleStyle.Render("  "+i18n.T("（尚未啟用或未定義任何範本）")), w))
		} else {
			for _, tp := range tpls {
				list = append(list, truncateLine(fmt.Sprintf("  • %s  [%s · %s]  %s", tp.Name, tp.Effect, tp.Approval, tp.Description), w))
			}
		}
	}

	start := 0
	if m.editor.rowIdx >= bodyRows {
		start = m.editor.rowIdx - bodyRows + 1
	}
	if start+bodyRows > len(list) {
		start = max(len(list)-bodyRows, 0)
	}
	end := min(start+bodyRows, len(list))
	rows = append(rows, list[start:end]...)
	return padEditorRows(rows, h)
}

func (e approvalEditorState) dirtyFlag() bool {
	if e.loading {
		return false
	}
	return len(mcp.DiffPolicies(e.origPolicy, e.draftPolicy)) > 0
}

func padEditorRows(rows []string, h int) string {
	for len(rows) < h {
		rows = append(rows, "")
	}
	return strings.Join(rows[:h], "\n")
}
