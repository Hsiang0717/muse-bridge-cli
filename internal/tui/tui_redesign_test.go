package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

func TestResponsiveMuseLogoAndWelcomeHero(t *testing.T) {
	widths := []int{28, 30, 40, 50, 80, 120}
	for _, w := range widths {
		logo := renderMuseLogo(w)
		if len(logo) == 0 {
			t.Fatalf("renderMuseLogo(%d) returned empty", w)
		}
		for i, line := range logo {
			if lw := lipgloss.Width(line); lw > w {
				t.Errorf("logo(%d) line %d width %d > %d: %q", w, i, lw, w, stripANSI(line))
			}
		}
		hero := renderWelcomeHero(
			session.Session{ID: "s1", Title: "muse: demo"},
			true,
			session.HCStatus{Checked: true, Available: true, Found: true, Name: "muse", Address: "t8m", State: "live"},
			w,
		)
		if len(hero) == 0 {
			t.Fatalf("renderWelcomeHero(%d) returned empty", w)
		}
		for i, line := range hero {
			if lw := lipgloss.Width(line); lw > w {
				t.Errorf("hero(%d) line %d width %d > %d: %q", w, i, lw, w, stripANSI(line))
			}
		}
	}
}

func TestCenteredReadingColumnAndSelectionOffset(t *testing.T) {
	m := layoutModel(t, 160, 40)
	if m.chatContentWidth() != readingMaxWidth {
		t.Fatalf("chatContentWidth at 160 = %d, want %d", m.chatContentWidth(), readingMaxWidth)
	}
	left := m.chatLeftOffset()
	if left <= 0 {
		t.Fatalf("expected positive chatLeftOffset at width 160, got %d", left)
	}
	// Clicking at left+5 maps to content column 5.
	_, cl, ok := m.screenToContent(left+5, m.bodyTop())
	if !ok || cl != 5 {
		t.Fatalf("screenToContent(%d) = cl:%d ok:%v, want cl:5 ok:true", left+5, cl, ok)
	}
	// Narrow terminal disables centering offset.
	mNarrow := layoutModel(t, 80, 24)
	if mNarrow.chatLeftOffset() != 0 {
		t.Fatalf("narrow chatLeftOffset = %d, want 0", mNarrow.chatLeftOffset())
	}
}

func TestSidebarToggleAndLayout(t *testing.T) {
	// Narrow terminal: refuses gracefully with notice.
	mNarrow := layoutModel(t, 80, 24)
	mNarrow.toggleSidebar()
	if mNarrow.sidebarVisible() {
		t.Fatal("sidebar should not open below sidebarMinTerminalWidth")
	}
	if !strings.Contains(mNarrow.notice, "116") {
		t.Fatalf("expected width notice on narrow toggle, got %q", mNarrow.notice)
	}

	// Wide terminal: opens and renders real Muse telemetry cleanly.
	m := layoutModel(t, 140, 40)
	m.modelLocked = true
	m.modelLockInfo = "cloud-default"
	m.activeSubagents = 2
	m.queue = []string{"follow-up task"}
	m.pendingAttachments = []string{"README.md"}
	m.jobs = []tuiJob{{ID: "j1", Label: "go test", Status: "running", StartedAt: time.Now().Add(-5 * time.Second)}}
	m.recentDiffs = []mcp.DiffEntry{{At: time.Now(), Path: "tui_view.go", Lines: []string{"- old", "+ new"}}}

	m2, _ := m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	m = m2.(tuiModel)
	if !m.sidebarVisible() {
		t.Fatal("Ctrl+B should open sidebar on 140-col terminal")
	}
	assertLayout(t, "sidebar-open-140x40", m, 140, 40)
	view := stripANSI(m.View().Content)
	for _, want := range []string{"工作區", "連線狀態", "背景任務", "近期修改", "go test", "tui_view.go", "subagent 2"} {
		if !strings.Contains(view, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}

	// /settings sidebar toggles it back off.
	m.slash("/settings sidebar")
	if m.sidebarVisible() {
		t.Fatal("/settings sidebar should toggle sidebar off")
	}
	assertLayout(t, "sidebar-closed-140x40", m, 140, 40)
}

func TestFramedComposerAndFloatingSlashCardAcrossModes(t *testing.T) {
	for _, sz := range [][2]int{{30, 10}, {45, 16}, {80, 24}, {140, 40}} {
		w, h := sz[0], sz[1]
		m := layoutModel(t, w, h)

		// Shell mode
		m.shellMode = true
		assertLayout(t, "shell-mode", m, w, h)

		// Busy mode with multiline draft + attachments
		m.shellMode = false
		m.busy = true
		m.composer.SetValue("line 1\nline 2")
		m.pendingAttachments = []string{"a.go"}
		m.layout()
		assertLayout(t, "busy-draft", m, w, h)

		// Slash menu with fuzzy query + category badges
		m.busy = false
		m.composer.Reset()
		m.pendingAttachments = nil
		m.layout()
		mMenu := typeText(m, "/se")
		assertLayout(t, "slash-card-fuzzy", mMenu, w, h)
		if mMenu.compFramed() && !strings.Contains(stripANSI(mMenu.View().Content), "╭") {
			t.Errorf("[%dx%d] expected rounded floating slash card border", w, h)
		}
	}
}

func TestActiveAgentsSummaryAndDisplaySourceLabel(t *testing.T) {
	agents := []session.HCAgent{
		{Name: "muse", Address: "t9w", Status: "idle"},
		{Name: "t100", Address: "t100", Status: "done"},
		{Name: "t101", Address: "t101", Status: "working"},
		{Name: "t102", Address: "t102", Status: "blocked"},
	}
	got := activeAgentsSummary(agents, "t100")
	if got != "t101 執行中 · t102 待處理" {
		t.Fatalf("activeAgentsSummary = %q, want %q", got, "t101 執行中 · t102 待處理")
	}
	if strings.Contains(got, "muse") || strings.Contains(got, "t100") {
		t.Fatalf("should hide idle background muse and self terminal: %q", got)
	}

	// Opaque internal sources are suppressed; user-meaningful ones remain.
	for _, hidden := range []string{"", "runtime", "Runtime", "gateway", "server", "agent", "api", "default"} {
		if l := displaySourceLabel(hidden); l != "" {
			t.Errorf("displaySourceLabel(%q) = %q, want empty", hidden, l)
		}
	}
	if l := displaySourceLabel("背景"); l != "背景" {
		t.Errorf("displaySourceLabel(背景) = %q", l)
	}
	if l := displaySourceLabel("web"); l != "Web" {
		t.Errorf("displaySourceLabel(web) = %q", l)
	}
	if l := displaySourceLabel("ios"); l != "App" {
		t.Errorf("displaySourceLabel(ios) = %q", l)
	}
	for _, tc := range []struct{ in, want string }{
		{"hatch-web", "Web"},
		{"hatch-web-app", "Web"},
		{"hatch-ios", "App"},
		{"muse-android-beta", "App"},
		{"hatch-app", "App"},
		// Verified live 2026-12-21: Android client_app_id is a
		// numeric app id; never render it raw.
		{"4331325740476680", "App"},
	} {
		if got := displaySourceLabel(tc.in); got != tc.want {
			t.Errorf("displaySourceLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestJobEventSystemTurnRole(t *testing.T) {
	t.Cleanup(func() { i18n.ApplyLang("zh-TW") })

	longTail := strings.Repeat("x", 120)
	doneRaw := "[MUSE-JOB-EVENT] job=job-42 status=done exit=0 duration=18.2s project=muse label=verify_full log=/tmp/job-42.log | tail: " + longTail
	failRaw := "[AGENTS.md 已載入: 1 檔]\n[MUSE-JOB-EVENT] job=job-99 status=failed exit=1 duration=3.5s project=muse label=go_build log=/tmp/job-99.log | tail: compile error"

	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]session.SyncMessage{
		{Seq: 1, ID: "j1", Role: "user", Source: "hatch-web", Text: "web hello"},
		{Seq: 2, ID: "j2", Role: "user", Text: doneRaw},
		{Seq: 3, ID: "j3", Role: "user", Text: failRaw},
	})
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if !strings.Contains(joined, "● You · Web") {
		t.Fatalf("hatch-web should render as You · Web:\n%s", joined)
	}
	if !strings.Contains(joined, "⚙ 系統事件 · verify_full ✓") {
		t.Fatalf("done job event header missing:\n%s", joined)
	}
	if !strings.Contains(joined, "job=job-42 · exit 0 · 18.2s · ") || !strings.Contains(joined, "…") {
		t.Fatalf("done job event summary/truncation wrong:\n%s", joined)
	}
	if !strings.Contains(joined, "⚙ 系統事件 · go_build ✗") {
		t.Fatalf("failed job event (with AGENTS.md prefix) header missing:\n%s", joined)
	}
	if strings.Contains(joined, "[MUSE-JOB-EVENT]") {
		t.Fatalf("raw [MUSE-JOB-EVENT] prefix should not appear:\n%s", joined)
	}
	// Only the genuine web user message should render as You.
	if strings.Count(joined, "● You") != 1 {
		t.Fatalf("job events must not render as You:\n%s", joined)
	}

	// English locale check.
	i18n.ApplyLang("en")
	enHead := stripANSI(renderSystemEventHeader("verify_full", "done"))
	if !strings.Contains(enHead, "⚙ System Event · verify_full ✓") {
		t.Fatalf("en system event header = %q", enHead)
	}
}

func TestApprovalEventSystemRenderingNotBlankYou(t *testing.T) {
	i18n.ApplyLang("zh-TW")
	t.Cleanup(func() { i18n.ApplyLang("zh-TW") })

	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]session.SyncMessage{
		{Seq: 1, ID: "a0", Role: "user", Source: "hatch-web", Text: "real user message"},
		{Seq: 2, ID: "a1", Role: "user", Source: "hatch-web", Text: "[MUSE-APPROVAL-EVENT] id=apr-1 state=expired decision=expired tool=muse.exec risk=destructive project=muse | Approval request expired before user decision."},
		{Seq: 3, ID: "a2", Role: "user", Source: "hatch-web", Text: "[MUSE-APPROVAL-EVENT] id=apr-2 state=executing decision=approve_once tool=muse.job_start risk=normal project=muse job_id=job-abc123 | Auto-started as background job."},
		{Seq: 4, ID: "a3", Role: "user", Source: "hatch-web", Text: "[MUSE-APPROVAL-EVENT] id=apr-3 state=denied decision=deny_once tool=muse.write risk=routine_change project=muse | User denied."},
		{Seq: 5, ID: "a4", Role: "user", Source: "hatch-web", Text: "[MUSE-APPROVAL-EVENT] id=apr-4 state=approved_once decision=approve_once tool=muse.edit risk=routine_change project=muse | Re-call with approval_id."},
		{Seq: 6, ID: "a5", Role: "user", Source: "hatch-web", Text: "[MUSE-APPROVAL-EVENT] id=apr-5 state=exec_failed decision=approve_once tool=muse.job_run risk=routine_change project=muse error=sha256 mismatch for tool.py | Approved, but auto-execution did not start."},
		{Seq: 7, ID: "a6", Role: "user", Source: "hatch-web", Text: "[AGENTS.md 已載入: 1 檔]\n[MUSE-APPROVAL-EVENT] id=apr-6 state=expired decision=exec_window_expired tool=muse.write risk=routine_change project=muse | Expired."},
	})

	joined := stripANSI(strings.Join(m.lines, "\n"))
	if strings.Count(joined, "● You") != 1 {
		t.Fatalf("approval events must NOT render as blank You · Web; got:\n%s", joined)
	}
	if strings.Contains(joined, "[MUSE-APPROVAL-EVENT]") {
		t.Fatalf("raw [MUSE-APPROVAL-EVENT] marker leaked:\n%s", joined)
	}
	for _, want := range []string{
		"⚙ 系統事件 · 本機授權已逾時",
		"⚙ 系統事件 · 本機授權已自動執行",
		"job=job-abc123",
		"⚙ 系統事件 · 本機授權已拒絕",
		"⚙ 系統事件 · 本機授權已核准",
		"⚙ 系統事件 · 本機授權啟動失敗",
		"sha256 mismatch for tool.py",
		"⚙ 系統事件 · 本機授權執行逾時",
		"real user message",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in rendered approval events:\n%s", want, joined)
		}
	}
}

func TestTurnRolesAndI18nSwitching(t *testing.T) {
	t.Cleanup(func() { i18n.ApplyLang("zh-TW") })

	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]session.SyncMessage{
		{Seq: 1, ID: "u1", Role: "user", Source: "runtime", Text: "一般本機訊息"},
		{Seq: 2, ID: "u2", Role: "user", Text: `<hc from="t101 antigravity">請跑測試</hc>`},
		{Seq: 3, ID: "u3", Role: "user", Source: "ios", Text: "手機傳來的"},
		{Seq: 4, ID: "a1", Role: "assistant", Source: "背景", Text: "背景任務已完成"},
	})
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if strings.Contains(joined, "runtime") {
		t.Fatalf("internal runtime label leaked:\n%s", joined)
	}
	for _, want := range []string{"● You", "⇄ Agent · t101 antigravity", "● You · App", "⚡ 背景通知"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("turn role missing %q:\n%s", want, joined)
		}
	}

	// Live i18n switch to English.
	if !i18n.ApplyLang("en") {
		t.Fatal("applyLang(en) failed")
	}
	if got := i18n.T("role.proactive"); got != "Notification" {
		t.Fatalf("en role.proactive = %q, want Notification", got)
	}
	if got := i18n.Category("tools"); got != "Tools" {
		t.Fatalf("en trCategory(tools) = %q, want Tools", got)
	}
	if got := i18n.T("sidebar.workspace"); got != "WORKSPACE" {
		t.Fatalf("en sidebar.workspace = %q, want WORKSPACE", got)
	}
	st := detectArgMenu("/settings lang ", 15, nil, nil, menuContext{})
	if !st.Open || len(st.Items) != len(i18n.LangOrder) {
		t.Fatalf("/settings lang submenu failed: %+v", st)
	}
}
