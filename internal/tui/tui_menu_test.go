package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/protocol"
	"muse/internal/session"
)

func TestMenuNavWrapPageEnds(t *testing.T) {
	cases := []struct {
		idx, n, page int
		key          string
		want         int
	}{
		{0, 10, 8, "up", 9},   // wraps to last
		{9, 10, 8, "down", 0}, // wraps to first
		{0, 10, 8, "ctrl+p", 9},
		{0, 10, 8, "ctrl+n", 1},
		{0, 20, 8, "pgdown", 8},
		{15, 20, 8, "pgdown", 19}, // page clamps, no wrap
		{15, 20, 8, "pgup", 7},
		{3, 20, 8, "pgup", 0},
		{5, 20, 8, "home", 0},
		{5, 20, 8, "end", 19},
	}
	for _, c := range cases {
		got, ok := menuNav(c.idx, c.n, c.key, c.page)
		if !ok || got != c.want {
			t.Fatalf("menuNav(%d,%d,%q) = %d,%v want %d", c.idx, c.n, c.key, got, ok, c.want)
		}
	}
	if _, ok := menuNav(0, 10, "x", 8); ok {
		t.Fatal("typing key must not be navigation (j/k/x filter instead)")
	}
}

func TestDetectArgSubmenus(t *testing.T) {
	ctx := menuContext{
		projects:    []config.Project{{Name: "alpha", Path: `C:\alpha`}, {Name: "beta", Path: `C:\beta`}},
		currentProj: `C:\beta`,
		sessions:    []session.Session{{ID: "s1", Title: "muse: alpha"}, {ID: "s2", Title: "reviewer"}},
		currentSess: "s2",
	}
	// /project preselects the current project.
	st := detectArgMenu("/project ", 9, nil, nil, ctx)
	if !st.Open || st.Kind != compArg || len(st.Items) != 2 || st.Idx != 1 {
		t.Fatalf("project submenu: %+v", st)
	}
	// Typing filters.
	st = detectArgMenu("/project alp", 12, nil, nil, ctx)
	if len(st.Items) != 1 || st.Items[0].Action != `/project C:\alpha` {
		t.Fatalf("project filter: %+v", st.Items)
	}
	// /session lists actions plus cached sessions.
	st = detectArgMenu("/session ", 9, nil, nil, ctx)
	if len(st.Items) != 6 {
		t.Fatalf("session submenu items = %d", len(st.Items))
	}
	// /session new <name> is free text: menu closes.
	if st := detectArgMenu("/session new foo", 16, nil, nil, ctx); st.Open {
		t.Fatal("session new name should close submenu")
	}
	// /settings top-level and nested submenus.
	if st := detectArgMenu("/settings ", 10, nil, nil, menuContext{bellOn: true, diffExpanded: true}); !st.Open || len(st.Items) != 5 {
		t.Fatalf("settings submenu: %+v", st)
	}
	if st := detectArgMenu("/settings theme li", 18, nil, nil, ctx); len(st.Items) != 1 || st.Items[0].Action != "/settings theme light" {
		t.Fatalf("settings theme submenu: %+v", st.Items)
	}
	if st := detectArgMenu("/settings bell ", 15, nil, nil, menuContext{bellOn: true}); st.Idx != 0 || st.Items[0].Action != "/settings bell on" {
		t.Fatalf("settings bell preselect on: %+v", st)
	}
	if st := detectArgMenu("/settings diff ", 15, nil, nil, menuContext{diffExpanded: true}); len(st.Items) != 2 || st.Idx != 0 || st.Items[0].Action != "/settings diff expand" {
		t.Fatalf("settings diff expanded submenu: %+v", st)
	}
	if st := detectArgMenu("/settings diff ", 15, nil, nil, menuContext{diffExpanded: false}); len(st.Items) != 2 || st.Idx != 1 || st.Items[1].Action != "/settings diff collapse" {
		t.Fatalf("settings diff collapsed submenu: %+v", st)
	}
	if st := detectArgMenu("/settings lang ", 15, nil, nil, ctx); !st.Open || len(st.Items) == 0 {
		t.Fatalf("settings lang submenu: %+v", st)
	}
	if st := detectArgMenu("/help play", 10, nil, nil, ctx); len(st.Items) != 2 || st.Items[0].Action != "/help playbook" || st.Items[1].Action != "/help playbook agent" {
		t.Fatalf("help playbook submenu: %+v", st)
	}
	if st := detectArgMenu("/export co", 10, nil, nil, ctx); len(st.Items) != 1 || st.Items[0].Action != "/export copy" {
		t.Fatalf("export copy submenu: %+v", st)
	}
	if st := detectArgMenu("/agents r", 9, nil, nil, ctx); len(st.Items) != 1 || st.Items[0].Action != "/agents reload" {
		t.Fatalf("agents submenu: %+v", st.Items)
	}
	// /skills lists skills, Enter invokes via /skills <name>.
	skills := []session.AgentSkill{{Name: "archify", Desc: "diagrams"}, {Name: "herdr", Desc: "terminals"}}
	st = detectArgMenu("/skills arch", 12, nil, skills, ctx)
	if len(st.Items) != 1 || st.Items[0].Action != "/skills archify" {
		t.Fatalf("skills submenu: %+v", st.Items)
	}
	// Removed commands do not open submenus.
	for _, removed := range []string{"/theme ", "/bell ", "/lang ", "/diff ", "/skill ", "/attach "} {
		if st := detectArgMenu(removed, len(removed), nil, skills, ctx); st.Open {
			t.Fatalf("removed command %q should not open submenu: %+v", removed, st)
		}
	}
	// Unknown / free-text commands have no submenu.
	if st := detectArgMenu("/search foo", 11, nil, nil, ctx); st.Open {
		t.Fatal("search should not open submenu")
	}
}

func TestSubmenuKeyboardStateMachine(t *testing.T) {
	defer applyTheme("dark")
	m := testModel(t)
	// → enters /settings submenu from the slash menu.
	m = typeText(m, "/settings")
	if !m.comp.Open || m.comp.Kind != compSlash {
		t.Fatalf("slash menu: %+v", m.comp)
	}
	m = pressKey(m, tea.KeyRight)
	if m.expandedDraft() != "/settings " || m.comp.Kind != compArg || len(m.comp.Items) != 5 {
		t.Fatalf("right into /settings submenu: %q %+v", m.expandedDraft(), m.comp)
	}
	if view := m.View().Content; !strings.Contains(view, "子選單") || !strings.Contains(view, "Esc 返回") {
		t.Fatalf("submenu hint missing:\n%s", view)
	}
	// → enters nested /settings theme submenu.
	m = pressKey(m, tea.KeyRight)
	if m.expandedDraft() != "/settings theme " || m.comp.Kind != compArg || len(m.comp.Items) != len(tuiThemeOrder) {
		t.Fatalf("right into theme submenu: %q %+v", m.expandedDraft(), m.comp)
	}
	// Typing filters, Backspace widens again.
	m = typeText(m, "li")
	if len(m.comp.Items) != 1 || m.comp.Items[0].Label != "light" {
		t.Fatalf("filter: %+v", m.comp.Items)
	}
	m = pressKey(m, tea.KeyBackspace)
	m = pressKey(m, tea.KeyBackspace)
	if len(m.comp.Items) != len(tuiThemeOrder) {
		t.Fatalf("backspace filter: %+v", m.comp.Items)
	}
	// Esc returns to /settings submenu, then to parent slash menu.
	m = pressKey(m, tea.KeyEsc)
	if m.expandedDraft() != "/settings " || m.comp.Kind != compArg || !m.comp.Open {
		t.Fatalf("esc back to /settings: %q %+v", m.expandedDraft(), m.comp)
	}
	m = pressKey(m, tea.KeyEsc)
	if m.expandedDraft() != "/settings" || m.comp.Kind != compSlash || !m.comp.Open {
		t.Fatalf("esc back to slash menu: %q %+v", m.expandedDraft(), m.comp)
	}
	if got := m.comp.Items[m.comp.Idx].Insert; !strings.HasPrefix(got, "/settings") {
		t.Fatalf("parent selection = %q, want /settings", got)
	}
	// Re-enter with → -> →, move down, Enter executes the action.
	m = pressKey(m, tea.KeyRight)
	m = pressKey(m, tea.KeyRight)
	if m.comp.Kind != compArg {
		t.Fatalf("enter into theme submenu: %+v", m.comp)
	}
	m = pressKey(m, tea.KeyDown)
	m = pressKey(m, tea.KeyEnter)
	if glamourStyle != "light" || m.expandedDraft() != "" || m.comp.Open {
		t.Fatalf("submenu execute: theme=%s input=%q open=%v", glamourStyle, m.expandedDraft(), m.comp.Open)
	}
	// ← and Shift+Tab also go back one level.
	m = typeText(m, "/settings bell ")
	if m.comp.Kind != compArg {
		t.Fatalf("bell submenu: %+v", m.comp)
	}
	m = pressKey(m, tea.KeyLeft)
	if m.comp.Kind != compArg || m.expandedDraft() != "/settings " {
		t.Fatalf("left back to /settings: %q %+v", m.expandedDraft(), m.comp)
	}
	if got := m.comp.Items[m.comp.Idx].Label; got != "bell" {
		t.Fatalf("left back from /settings bell should preserve cursor on bell, got %q (idx=%d)", got, m.comp.Idx)
	}
	m = pressKey(m, tea.KeyLeft)
	if m.comp.Kind != compSlash || m.expandedDraft() != "/settings" {
		t.Fatalf("left back to slash: %q %+v", m.expandedDraft(), m.comp)
	}
	m = pressKey(m, tea.KeyRight)
	m = func(m tuiModel) tuiModel { m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); return m2.(tuiModel) }(m)
	if m.comp.Kind != compSlash {
		t.Fatalf("shift+tab back: %+v", m.comp)
	}
	// Tab fills in without executing.
	m = typeText(m, " bell ")
	if m.comp.Kind != compArg || m.comp.Title != "/settings bell" {
		t.Fatalf("bell submenu reopen: %+v", m.comp)
	}
	m = pressKey(m, tea.KeyTab)
	if m.expandedDraft() != "/settings bell off" { // preselected: current state
		t.Fatalf("tab fill: %q", m.expandedDraft())
	}
}

func TestSlashMenuPageWrapAndShiftTab(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "/")
	n := len(m.comp.Items)
	m = pressKey(m, tea.KeyUp) // wraps to last
	if m.comp.Idx != n-1 {
		t.Fatalf("up wrap: %d want %d", m.comp.Idx, n-1)
	}
	m = pressKey(m, tea.KeyDown) // wraps to first
	if m.comp.Idx != 0 {
		t.Fatalf("down wrap: %d", m.comp.Idx)
	}
	m = pressKey(m, tea.KeyPgDown)
	if m.comp.Idx != m.compVisibleCount() {
		t.Fatalf("pgdown: %d want %d", m.comp.Idx, m.compVisibleCount())
	}
	m = pressKey(m, tea.KeyPgUp)
	if m.comp.Idx != 0 {
		t.Fatalf("pgup: %d", m.comp.Idx)
	}
	m = pressKey(m, tea.KeyEnd)
	if m.comp.Idx != n-1 {
		t.Fatalf("end: %d", m.comp.Idx)
	}
	m = pressKey(m, tea.KeyHome)
	m = func(m tuiModel) tuiModel { m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); return m2.(tuiModel) }(m) // reverse selection
	if m.comp.Idx != n-1 {
		t.Fatalf("shift+tab: %d want %d", m.comp.Idx, n-1)
	}
	// Narrow terminal hint stays one short line.
	if h := menuHint(m.comp, 40); strings.Contains(h, "PgUp") || len([]rune(h)) > 40 {
		t.Fatalf("narrow hint: %q", h)
	}
}

func TestFileMenuFolderNavigation(t *testing.T) {
	m := testModel(t)
	m.files = []projectFile{{Path: "src/", Dir: true}, {Path: "src/main.go"}, {Path: "README.md"}}
	m.filesRoot = config.CurrentProject()
	m = typeText(m, "@src")
	if m.comp.Kind != compFile || len(m.comp.Items) == 0 {
		t.Fatalf("file menu: %+v", m.comp)
	}
	// → enters the folder.
	m.comp.Idx = 0
	for i, it := range m.comp.Items {
		if it.Insert == "@src/" {
			m.comp.Idx = i
		}
	}
	m = pressKey(m, tea.KeyRight)
	if m.expandedDraft() != "@src/" || m.comp.Kind != compFile {
		t.Fatalf("right into folder: %q %+v", m.expandedDraft(), m.comp)
	}
	// ← goes back up one level.
	m = pressKey(m, tea.KeyLeft)
	if m.expandedDraft() != "@" || m.comp.Kind != compFile {
		t.Fatalf("left up a level: %q %+v", m.expandedDraft(), m.comp)
	}
}

func TestHistorySearchNavigation(t *testing.T) {
	m := testModel(t)
	m.history = []string{"git a", "build", "git b", "test", "git c"}
	m.histIdx = len(m.history)
	m2, _ := m.Update(keyMsg("ctrl+r"))
	m = m2.(tuiModel)
	m = typeText(m, "git")
	if m.histMatch != 4 {
		t.Fatalf("newest match %d want 4", m.histMatch)
	}
	m = pressKey(m, tea.KeyUp)
	if m.histMatch != 2 {
		t.Fatalf("up older %d want 2", m.histMatch)
	}
	m = pressKey(m, tea.KeyDown)
	if m.histMatch != 4 {
		t.Fatalf("down newer %d want 4", m.histMatch)
	}
	m = pressKey(m, tea.KeyHome)
	if m.histMatch != 0 {
		t.Fatalf("home oldest %d want 0", m.histMatch)
	}
	m = pressKey(m, tea.KeyEnd)
	if m.histMatch != 4 {
		t.Fatalf("end newest %d want 4", m.histMatch)
	}
	m = pressKey(m, tea.KeyPgUp)
	if m.histMatch != 0 {
		t.Fatalf("pgup clamp oldest %d want 0", m.histMatch)
	}
	m = pressKey(m, tea.KeyTab) // accept like Enter
	if m.histSearch || m.expandedDraft() != "git a" {
		t.Fatalf("tab accept: search=%v input=%q", m.histSearch, m.expandedDraft())
	}
}

func TestApprovalPickerKeyboard(t *testing.T) {
	m := testModel(t)
	m.pending = []protocol.Approval{{
		ID: "a1", Title: "run command", Detail: "details",
		Options: []protocol.ApprovalOption{{Label: "allow"}, {Label: "deny"}, {Label: "always"}},
	}}
	m.pickerOpen = true
	m = pressKey(m, tea.KeyUp) // wraps to last
	if m.pickerIdx != 2 {
		t.Fatalf("up wrap %d", m.pickerIdx)
	}
	m = pressKey(m, tea.KeyTab) // wraps to first
	if m.pickerIdx != 0 {
		t.Fatalf("tab wrap %d", m.pickerIdx)
	}
	m = pressKey(m, tea.KeyDown)
	if m.pickerIdx != 1 {
		t.Fatalf("down %d", m.pickerIdx)
	}
	m = typeText(m, "3") // number direct-select, does not decide
	if m.pickerIdx != 2 || !m.pickerOpen {
		t.Fatalf("number select idx=%d open=%v", m.pickerIdx, m.pickerOpen)
	}
	m = pressKey(m, tea.KeyHome)
	if m.pickerIdx != 0 {
		t.Fatalf("home %d", m.pickerIdx)
	}
	m = pressKey(m, tea.KeyEnd)
	if m.pickerIdx != 2 {
		t.Fatalf("end %d", m.pickerIdx)
	}
	// i / d toggles detail; Esc closes detail first, picker second.
	m = typeText(m, "i")
	if !m.pickerDetail {
		t.Fatal("i detail")
	}
	m = pressKey(m, tea.KeyEsc)
	if m.pickerDetail || !m.pickerOpen {
		t.Fatal("esc should close detail only")
	}
	m = typeText(m, "d")
	if !m.pickerDetail {
		t.Fatal("d detail")
	}
	m = pressKey(m, tea.KeyEsc)
	if m.pickerDetail || !m.pickerOpen {
		t.Fatal("second esc should close detail only")
	}
	m = pressKey(m, tea.KeyEsc)
	if m.pickerOpen {
		t.Fatal("third esc should close picker")
	}
}

func TestUnifiedKeymapWordNavF1F4QAndOfficialSwitcher(t *testing.T) {
	m := testModel(t)

	// Alt+B / Alt+F / Ctrl+Left / Ctrl+Right word movement in composer.
	m.composer.SetValue("alpha beta gamma")
	m.composer.CursorEnd()
	m = pressKey(m, tea.KeyLeft) // inside "gamma"
	mm, _ := m.handleKeyMsg(tea.KeyPressMsg{Code: 'b', Mod: tea.ModAlt})
	m = mm.(tuiModel)
	if got := m.composer.Cursor(); got != 11 {
		t.Fatalf("Alt+B expected cursor 11, got %d", got)
	}
	mm, _ = m.handleKeyMsg(tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl})
	m = mm.(tuiModel)
	if got := m.composer.Cursor(); got != 6 {
		t.Fatalf("Ctrl+Left expected cursor 6, got %d", got)
	}
	mm, _ = m.handleKeyMsg(tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt})
	m = mm.(tuiModel)
	if got := m.composer.Cursor(); got != 11 {
		t.Fatalf("Alt+F expected cursor 11, got %d", got)
	}
	mm, _ = m.handleKeyMsg(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl})
	m = mm.(tuiModel)
	if got := m.composer.Cursor(); got != len("alpha beta gamma") {
		t.Fatalf("Ctrl+Right expected end, got %d", got)
	}

	// F1 opens shortcuts overlay; q closes it.
	m.composer.Reset()
	m = pressKey(m, tea.KeyF1)
	if !m.showShortcuts {
		t.Fatal("F1 should open shortcuts overlay")
	}
	m = typeText(m, "q")
	if m.showShortcuts {
		t.Fatal("q should close shortcuts overlay")
	}

	// Info-only panel closes on 'q'.
	m.openPanel("info", []string{"line 1", "line 2"}, nil, 0)
	m = typeText(m, "q")
	if m.panel.Open {
		t.Fatal("q should close info-only panel")
	}

	// F4 opens /jobs manager; q closes it.
	m = pressKey(m, tea.KeyF4)
	if !m.jobMgr.open {
		t.Fatal("F4 should open /jobs manager")
	}
	m = typeText(m, "q")
	if m.jobMgr.open {
		t.Fatal("q should close /jobs manager")
	}

	// Official F2 multi-pending switcher: [/] and PgUp/PgDn switch items and pin ID.
	p1 := protocol.Approval{ID: "off-1", Title: "Pay 1", Options: []protocol.ApprovalOption{{Label: "Allow"}, {Label: "Deny"}}}
	p2 := protocol.Approval{ID: "off-2", Title: "Pay 2", Options: []protocol.ApprovalOption{{Label: "Allow"}, {Label: "Deny"}}}
	m.handleApprovalsMsg(approvalsMsg{pending: []protocol.Approval{p1, p2}})
	if !strings.Contains(m.approvalBox(), "第 1 / 2 筆") {
		t.Fatalf("expected F2 position badge, got:\n%s", m.approvalBox())
	}
	m.pickerDetail = true
	m.pickerIdx = 1
	m = typeText(m, "]")
	if m.pickerSelectedID != "off-2" || m.pickerDetail || m.pickerIdx != 0 {
		t.Fatalf("']' should switch to off-2 and reset state, got id=%q detail=%v idx=%d", m.pickerSelectedID, m.pickerDetail, m.pickerIdx)
	}
	m = pressKey(m, tea.KeyPgUp)
	if m.pickerSelectedID != "off-1" {
		t.Fatalf("PgUp should switch back to off-1, got %q", m.pickerSelectedID)
	}
	// Arrival ahead of off-1 must keep off-1 pinned.
	p0 := protocol.Approval{ID: "off-0", Title: "Pay 0", Options: []protocol.ApprovalOption{{Label: "Allow"}}}
	m.handleApprovalsMsg(approvalsMsg{pending: []protocol.Approval{p0, p1, p2}})
	if m.pickerSelectedID != "off-1" {
		t.Fatalf("expected off-1 pinned after arrival, got %q", m.pickerSelectedID)
	}
	// Deciding off-1 advances to off-2 and keeps modal open.
	mm, _ = m.Update(approvalDecidedMsg{id: "off-1", label: "Allow"})
	m = mm.(tuiModel)
	if !m.pickerOpen || m.pickerSelectedID != "off-2" {
		t.Fatalf("expected auto-advance to off-2, got open=%v id=%q", m.pickerOpen, m.pickerSelectedID)
	}
}

func TestShortcutOverlayHomeEnd(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "?")
	if !m.showShortcuts {
		t.Fatal("overlay not open")
	}
	m = pressKey(m, tea.KeyEnd)
	if m.shortcutsOffset == 0 {
		t.Fatal("end should scroll to bottom")
	}
	m = pressKey(m, tea.KeyHome)
	if m.shortcutsOffset != 0 {
		t.Fatalf("home offset %d", m.shortcutsOffset)
	}
	m = pressKey(m, tea.KeyRight)
	if m.shortcutsOffset == 0 {
		t.Fatal("right should page down")
	}
}

func TestCompletionMenuCompactTranslatesCategory(t *testing.T) {
	i18n.ApplyLang("en")
	t.Cleanup(func() { i18n.ApplyLang("zh-TW") })
	m := testModel(t)
	m.width = 60
	m.height = 12
	m.comp = completionState{
		Open: true,
		Kind: compSlash,
		Items: []completionItem{
			{Label: "/jobs", Category: "tools", Desc: "jobs"},
		},
	}
	out := stripANSI(m.completionMenuCompact())
	if !strings.Contains(out, i18n.Category("tools")) {
		t.Fatalf("expected translated category %q in compact menu:\n%s", i18n.Category("tools"), out)
	}
}
