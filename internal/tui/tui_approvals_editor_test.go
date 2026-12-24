package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/i18n"
	"muse/internal/mcp"
)

func newTestPolicyEditorModel(t *testing.T) *tuiModel {
	t.Helper()
	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 100, 32, true
	m.layout()
	_ = m.slashApprovals([]string{"/approvals", "edit"})
	if !m.editor.open || !m.editor.loading {
		t.Fatalf("expected editor open+loading, got open=%v loading=%v", m.editor.open, m.editor.loading)
	}
	pol := mcp.DefaultApprovalPolicy(nil, "")
	pol.Directories = []mcp.DirectoryRule{{
		Path:    t.TempDir(),
		Read:    mcp.ModeAllow,
		Write:   mcp.ModeAllow,
		ExecCwd: mcp.ModeAllow,
	}}
	m.handleLocalPolicyLoadedMsg(localPolicyLoadedMsg{
		resp: mcp.AdminPolicyResponse{
			OK:     true,
			Status: "ok",
			SHA256: "abc123",
			Policy: pol,
		},
	})
	return &m
}

func TestApprovalsEditorTabsDiffAndSaveWarnings(t *testing.T) {
	m := newTestPolicyEditorModel(t)

	// Tab 1: verify plain-language labels (no raw dotted JSON field names).
	tab0 := m.approvalEditorView()
	if strings.Contains(tab0, "unlisted_directory_defaults.exec_cwd") {
		t.Fatalf("Tab 0 should not expose raw dotted JSON field name: %s", tab0)
	}
	if !strings.Contains(tab0, i18n.T("安全預設檔")) || !strings.Contains(tab0, i18n.T("背景啟動指令")) {
		t.Fatalf("Tab 0 missing plain-language labels: %s", tab0)
	}

	// Switch profile -> smooth: must actually apply preset to draft and show info message.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeySpace}) // balanced -> smooth
	if m.editor.draftPolicy.Profile != mcp.ProfileSmooth {
		t.Fatalf("profile = %q, want smooth", m.editor.draftPolicy.Profile)
	}
	if m.editor.draftPolicy.Categories.Exec.RoutineChange != mcp.ModeAllow || m.editor.draftPolicy.Categories.Exec.HighRisk != mcp.ModeAsk {
		t.Fatalf("profile preset not applied to draft: %+v", m.editor.draftPolicy.Categories.Exec)
	}
	if m.editor.infoText == "" {
		t.Fatal("expected status note after applying preset")
	}
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyEnd})
	if m.editor.rowIdx != 16 {
		t.Fatalf("End rowIdx = %d, want 16", m.editor.rowIdx)
	}
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyHome})
	if m.editor.rowIdx != 0 {
		t.Fatalf("Home rowIdx = %d, want 0", m.editor.rowIdx)
	}
	for i := 0; i < 10; i++ {
		m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	// rowIdx 10 is categories.exec.high_risk (ask -> deny -> allow)
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyLeft}) // ask -> allow
	if m.editor.draftPolicy.Categories.Exec.HighRisk != mcp.ModeAllow {
		t.Fatalf("high_risk = %q, want allow", m.editor.draftPolicy.Categories.Exec.HighRisk)
	}
	// rowIdx 11 is categories.exec.destructive -> allow triggers live amber warning.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyDown})
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyLeft}) // ask -> allow
	if m.editor.draftPolicy.Categories.Exec.Destructive != mcp.ModeAllow {
		t.Fatalf("destructive = %q, want allow", m.editor.draftPolicy.Categories.Exec.Destructive)
	}
	if !strings.Contains(m.approvalEditorView(), i18n.T("⚠ 高風險：AI 可不經確認執行此類操作")) {
		t.Fatalf("expected live high-risk warning when destructive=allow: %s", m.approvalEditorView())
	}

	// Tab 2: add directory and delete it.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.editor.tab != editorTabDirs {
		t.Fatalf("tab = %d, want dirs(1)", m.editor.tab)
	}
	m.handleApprovalEditorKey(tea.KeyPressMsg{Text: "a"})
	m.handleApprovalEditorKey(tea.KeyPressMsg{Text: t.TempDir()})
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.editor.draftPolicy.Directories) != 2 {
		t.Fatalf("dirs len = %d, want 2", len(m.editor.draftPolicy.Directories))
	}
	m.handleApprovalEditorKey(tea.KeyPressMsg{Text: "d"})
	if len(m.editor.draftPolicy.Directories) != 1 {
		t.Fatalf("dirs len after delete = %d, want 1", len(m.editor.draftPolicy.Directories))
	}

	// Tab 3: toggle tool exposure -> must show all 6 tools with descriptions and stateless HTTP MCP reconnect note.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.editor.tab != editorTabTools {
		t.Fatalf("tab = %d, want tools(2)", m.editor.tab)
	}
	tv := m.approvalEditorView()
	if !strings.Contains(tv, "tools/list") {
		t.Fatalf("tools tab missing stateless HTTP MCP reconnect notice: %s", tv)
	}
	for _, toolName := range mcp.AllMCPTools {
		if !strings.Contains(tv, toolName) {
			t.Fatalf("tools tab missing tool %q: %s", toolName, tv)
		}
	}
	if !strings.Contains(tv, i18n.T("執行指令（統一由 job 管理）")) || !strings.Contains(tv, i18n.T("hashline 精準修改檔案")) {
		t.Fatalf("tools tab missing plain-language descriptions: %s", tv)
	}
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeySpace}) // muse.read exposure -> hidden
	if m.editor.draftPolicy.Tools["muse.read"].Exposure != mcp.ExposureHidden {
		t.Fatalf("muse.read exposure = %q, want hidden", m.editor.draftPolicy.Tools["muse.read"].Exposure)
	}

	// Pressing S opens confirm diff & warning screen.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Text: "s"})
	if !m.editor.confirmSave {
		t.Fatalf("expected confirmSave=true, err=%q", m.editor.errText)
	}
	cv := m.approvalEditorView()
	if !strings.Contains(cv, "categories.exec.high_risk") || !strings.Contains(cv, "muse.read.exposure") || !strings.Contains(cv, "tools/list") {
		t.Fatalf("confirm view missing diff/exposure notice: %q", cv)
	}

	// Esc cancels confirm without closing editor.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.editor.confirmSave || !m.editor.open {
		t.Fatal("Esc on confirm must return to editor")
	}

	// Double-Esc discards dirty changes.
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !m.editor.open || !m.editor.discardArmed {
		t.Fatal("first Esc on dirty editor should arm discard confirmation")
	}
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.editor.open {
		t.Fatal("second Esc should close editor")
	}
}

func TestApprovalsEditorConflictAndFocusOrder(t *testing.T) {
	m := newTestPolicyEditorModel(t)
	m.handleApprovalEditorKey(tea.KeyPressMsg{Code: tea.KeySpace})

	// Simulate 409 CAS conflict on save.
	m.handleLocalPolicySavedMsg(localPolicySavedMsg{
		resp: mcp.AdminPolicyResponse{OK: false, Error: "policy_conflict"},
		err:  errors.New("status 409"),
	})
	if !m.editor.open || !m.editor.conflict || !strings.Contains(m.editor.errText, i18n.T("設定檔已被外部修改（hash 不符），請按 R 重新載入後再儲存")) {
		t.Fatalf("expected conflict state keeping editor open, got open=%v conflict=%v err=%q", m.editor.open, m.editor.conflict, m.editor.errText)
	}

	// Local approval modal takes focus priority over editor.
	m.localPending = []mcp.PendingApproval{{
		ID:            "apr-9",
		Nonce:         "n9",
		Tool:          "muse.exec",
		Risk:          mcp.RiskHighRisk,
		CommandOrPath: "echo hi",
		Questions:     mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"},
	}}
	m.openLocalApprovalModal()
	if m.editor.open || !m.localApprovalActive() {
		t.Fatal("opening local approval modal must close editor and take focus")
	}
}

func TestApprovalsDiffJobsSubmenus(t *testing.T) {
	apprCtx := menuContext{
		localProfile:      "balanced",
		localLocked:       true,
		localPendingCount: 2,
		localGrantsCount:  3,
	}
	st := detectArgMenu("/approvals ", 11, nil, nil, apprCtx)
	if !st.Open || st.Kind != compArg || len(st.Items) != 8 {
		t.Fatalf("approvals submenu: %+v", st)
	}
	if !strings.Contains(st.Items[0].Desc, "balanced") || !strings.Contains(st.Items[0].Desc, "2") || !strings.Contains(st.Items[0].Desc, "3") {
		t.Fatalf("approvals status desc missing live counts: %q", st.Items[0].Desc)
	}
	if !strings.Contains(st.Items[2].Desc, "目前") || !strings.Contains(st.Items[7].Desc, "3") {
		t.Fatalf("approvals lock/revoke desc missing live state: lock=%q revoke=%q", st.Items[2].Desc, st.Items[7].Desc)
	}
	if st := detectArgMenu("/approvals pause 3", 18, nil, nil, apprCtx); len(st.Items) != 1 || st.Items[0].Action != "/approvals pause 30" {
		t.Fatalf("approvals pause filter: %+v", st)
	}

	if st := detectArgMenu("/settings diff ", 15, nil, nil, menuContext{diffExpanded: true}); len(st.Items) != 2 || st.Idx != 0 {
		t.Fatalf("settings diff expanded submenu: %+v", st)
	}
	if st := detectArgMenu("/settings diff ", 15, nil, nil, menuContext{diffExpanded: false}); len(st.Items) != 2 || st.Idx != 1 {
		t.Fatalf("settings diff collapsed submenu: %+v", st)
	}

	if st := detectArgMenu("/jobs ", 6, nil, nil, menuContext{}); st.Open {
		t.Fatal("jobs submenu with no jobs should stay closed")
	}
	jobsCtx := menuContext{jobs: []tuiJob{{ID: "job-1", Label: "build", Status: "running"}, {ID: "job-2", Label: "test", Status: "done"}}}
	if st := detectArgMenu("/jobs job-1", 11, nil, nil, jobsCtx); len(st.Items) != 1 || st.Items[0].Action != "/jobs job-1" || !strings.Contains(st.Items[0].Desc, "running") {
		t.Fatalf("jobs submenu filter: %+v", st)
	}
}

func TestApprovalsEditorRespectsSidebarWidth(t *testing.T) {
	m := newTestPolicyEditorModel(t)
	m.width, m.height = 120, 32
	m.sidebarOpen = true
	m.layout()
	maxW := m.chatAreaWidth()
	if maxW >= m.width {
		t.Fatalf("expected sidebar to reduce chatAreaWidth: maxW=%d width=%d", maxW, m.width)
	}
	for _, l := range strings.Split(m.approvalEditorView(), "\n") {
		if got := lipgloss.Width(stripANSI(l)); got > maxW {
			t.Fatalf("editor line width %d > chatAreaWidth %d: %q", got, maxW, stripANSI(l))
		}
	}
}
