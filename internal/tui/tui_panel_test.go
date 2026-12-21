package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/session"
)

func linesSnapshot(m tuiModel) string { return strings.Join(m.lines, "\n") }

func TestBareSwitchCommandsOpenMenusNotChat(t *testing.T) {
	defer applyTheme("dark")
	for _, cmd := range []string{"/theme", "/bell", "/project", "/agents"} {
		m := testModel(t)
		before := linesSnapshot(m)
		m.slash(cmd)
		if !m.comp.Open || m.comp.Kind != compArg {
			t.Fatalf("%s did not open submenu: %+v", cmd, m.comp)
		}
		if linesSnapshot(m) != before {
			t.Fatalf("%s appended chat text:\n%s", cmd, linesSnapshot(m))
		}
		if !strings.Contains(m.View(), "子選單") {
			t.Fatalf("%s menu not in view:\n%s", cmd, m.View())
		}
	}
	// Current value is preselected and marked.
	m := testModel(t)
	m.slash("/theme")
	if m.comp.Items[m.comp.Idx].Label != "dark" ||
		!strings.Contains(m.comp.Items[m.comp.Idx].Desc, "目前") {
		t.Fatalf("theme current not preselected/marked: %+v", m.comp.Items)
	}
	// Enter on a submenu item executes and reports via notice only.
	before := linesSnapshot(m)
	m.comp.Idx = 1 // light
	m.activateSelectedCompletion()
	if glamourStyle != "light" || !strings.Contains(m.notice, "主題: light") {
		t.Fatalf("theme switch: style=%q notice=%q", glamourStyle, m.notice)
	}
	if linesSnapshot(m) != before {
		t.Fatal("theme switch appended chat text")
	}
}

func TestInfoCommandsOpenPanelsNotChat(t *testing.T) {
	for _, cmd := range []string{"/help", "/status", "/agents view"} {
		m := testModel(t)
		before := linesSnapshot(m)
		m.slash(cmd)
		if !m.panel.Open {
			t.Fatalf("%s did not open panel", cmd)
		}
		if linesSnapshot(m) != before {
			t.Fatalf("%s appended chat text", cmd)
		}
		if view := m.View(); !strings.Contains(view, "Esc") {
			t.Fatalf("%s panel hint missing:\n%s", cmd, view)
		}
		// Esc cancels with no trace.
		m = pressKey(m, tea.KeyEsc)
		if m.panel.Open || linesSnapshot(m) != before {
			t.Fatalf("%s esc left trace: panel=%v", cmd, m.panel.Open)
		}
	}
}

func TestPanelScrollAndFilter(t *testing.T) {
	m := testModel(t)
	m.slash("/help")
	m = pressKey(m, tea.KeyPgDown)
	if m.panel.Offset == 0 {
		t.Fatal("pgdown did not scroll help panel")
	}
	m = pressKey(m, tea.KeyHome)
	if m.panel.Offset != 0 {
		t.Fatal("home did not return to top")
	}
	m = pressKey(m, tea.KeyEnd)
	if m.panel.Offset == 0 {
		t.Fatal("end did not scroll to bottom")
	}

	m = testModel(t)
	m.history = []string{"alpha task", "beta task", "gamma alpha"}
	m.slash("/history")
	if !m.panel.Open || m.panel.Idx != 2 {
		t.Fatalf("history panel: %+v", m.panel)
	}
	m = typeText(m, "beta")
	if got := m.panelVisibleItems(); len(got) != 1 || got[0].Label != "beta task" {
		t.Fatalf("history filter: %+v", got)
	}
	m = pressKey(m, tea.KeyEnter)
	if m.panel.Open || m.input.Value() != "beta task" {
		t.Fatalf("history enter fill: panel=%v input=%q", m.panel.Open, m.input.Value())
	}
}

func TestSearchPanelAndNoticeResults(t *testing.T) {
	m := testModel(t)
	m.lines = append(m.lines, "needle one", "other", "needle two")
	before := linesSnapshot(m)
	m.slash("/search needle")
	if !m.panel.Open || len(m.panel.Items) != 2 {
		t.Fatalf("search panel: %+v", m.panel)
	}
	if linesSnapshot(m) != before {
		t.Fatal("search appended chat text")
	}
	m = pressKey(m, tea.KeyEsc)
	m.slash("/search absent-xyz")
	if m.panel.Open || !strings.Contains(m.notice, "找不到") {
		t.Fatalf("search no-match notice: panel=%v notice=%q", m.panel.Open, m.notice)
	}
	m.slash("/copy")
	if !strings.Contains(m.notice, "還沒有可複製") || linesSnapshot(m) != before {
		t.Fatalf("copy notice: %q", m.notice)
	}
	m.slash("/nope")
	if !strings.Contains(m.notice, "未知指令") || linesSnapshot(m) != before {
		t.Fatalf("unknown notice: %q", m.notice)
	}
	m.slash("/bell maybe")
	if !strings.Contains(m.notice, "用法: /bell") {
		t.Fatalf("bell usage notice overwritten: %q", m.notice)
	}
}

func TestSessionListPanelCurrentAndMouse(t *testing.T) {
	m := testModel(t)
	m.sess = session.Session{ID: "s2", Title: "reviewer"}
	before := linesSnapshot(m)
	msg := sessionMsg{action: "list", list: []session.Session{
		{ID: "s1", Title: "muse: alpha"},
		{ID: "s2", Title: "reviewer"},
	}}
	m2, _ := m.Update(msg)
	m = m2.(tuiModel)
	if !m.panel.Open || linesSnapshot(m) != before {
		t.Fatalf("session list panel: open=%v", m.panel.Open)
	}
	cur := m.panel.Items[m.panel.Idx]
	if !cur.Current || cur.Action != "/session s2" {
		t.Fatalf("session current not preselected/marked: %+v", cur)
	}
	if view := m.View(); !strings.Contains(view, "目前") {
		t.Fatalf("session current mark missing:\n%s", view)
	}
	// Mouse click on the first item (default) activates it.
	clickY := m.bodyTop() + 2
	m3, cmd := m.Update(tea.MouseMsg{
		X: 3, Y: clickY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m3.(tuiModel)
	if m.panel.Open || cmd == nil {
		t.Fatalf("panel mouse click did not activate: open=%v cmd=%v", m.panel.Open, cmd)
	}
	if len(m.history) == 0 || m.history[len(m.history)-1] != "/session default" {
		t.Fatalf("panel click history: %v", m.history)
	}
}

func TestPanelNarrowLayout(t *testing.T) {
	m := testModel(t)
	m2, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 16})
	m = m2.(tuiModel)
	m.slash("/help")
	view := m.View()
	if got := len(strings.Split(view, "\n")); got != 16 {
		t.Fatalf("panel view height = %d, want 16:\n%s", got, view)
	}
	for _, l := range strings.Split(view, "\n") {
		if len([]rune(stripANSI(l))) > 44 {
			t.Fatalf("panel line too wide: %q", stripANSI(l))
		}
	}
}
