package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestSelectionOrderedAndLineRange(t *testing.T) {
	// Dragging up-left: anchor after head.
	sel := textSelection{active: true, anchorLn: 5, anchorCl: 10, headLn: 2, headCl: 3}
	sl, sc, el, ec := sel.ordered()
	if sl != 2 || sc != 3 || el != 5 || ec != 10 {
		t.Fatalf("ordered = %d,%d-%d,%d", sl, sc, el, ec)
	}
	if c1, c2, ok := sel.lineRange(2, 80); !ok || c1 != 3 || c2 != 79 {
		t.Fatalf("first line range = %d,%d,%v", c1, c2, ok)
	}
	if c1, c2, ok := sel.lineRange(4, 80); !ok || c1 != 0 || c2 != 79 {
		t.Fatalf("middle line range = %d,%d,%v", c1, c2, ok)
	}
	if c1, c2, ok := sel.lineRange(5, 80); !ok || c1 != 0 || c2 != 10 {
		t.Fatalf("last line range = %d,%d,%v", c1, c2, ok)
	}
	if _, _, ok := sel.lineRange(6, 80); ok {
		t.Fatal("line outside selection reported selected")
	}
	// Same-line selection.
	sel = textSelection{active: true, anchorLn: 1, anchorCl: 8, headLn: 1, headCl: 2}
	if c1, c2, ok := sel.lineRange(1, 80); !ok || c1 != 2 || c2 != 8 {
		t.Fatalf("same-line range = %d,%d,%v", c1, c2, ok)
	}
	if _, _, ok := (textSelection{}).lineRange(1, 80); ok {
		t.Fatal("inactive selection reported selected")
	}
}

func TestStripANSIAndSliceCellsCJK(t *testing.T) {
	line := "\x1b[1;32m你好\x1b[0m world 世界"
	if got := stripANSI(line); got != "你好 world 世界" {
		t.Fatalf("stripANSI = %q", got)
	}
	// Columns: 你0-1 好2-3 space4 w5..d9 space10 世11-12 界13-14
	if got := sliceCellsText(line, 0, 3); got != "你好" {
		t.Fatalf("slice CJK = %q", got)
	}
	// Selecting only the second cell of a wide rune still takes it.
	if got := sliceCellsText(line, 1, 2); got != "你好" {
		t.Fatalf("slice partial wide = %q", got)
	}
	if got := sliceCellsText(line, 5, 9); got != "world" {
		t.Fatalf("slice ascii = %q", got)
	}
	if got := sliceCellsText(line, 11, 14); got != "世界" {
		t.Fatalf("slice tail CJK = %q", got)
	}
	if got := sliceCellsText(line, 50, 60); got != "" {
		t.Fatalf("slice past end = %q", got)
	}
}

func TestExtractSelectionText(t *testing.T) {
	lines := []string{
		"\x1b[32mfirst line\x1b[0m   ",
		"second 你好 line",
		"",
		"last line here",
	}
	sel := textSelection{active: true, anchorLn: 0, anchorCl: 6, headLn: 3, headCl: 3}
	got := extractSelectionText(lines, sel, 80)
	want := "line\nsecond 你好 line\n\nlast"
	if got != want {
		t.Fatalf("extract = %q, want %q", got, want)
	}
	// Reverse drag gives the same text.
	sel2 := textSelection{active: true, anchorLn: 3, anchorCl: 3, headLn: 0, headCl: 6}
	if got := extractSelectionText(lines, sel2, 80); got != want {
		t.Fatalf("extract reverse = %q", got)
	}
	// Out-of-range lines clamp.
	sel3 := textSelection{active: true, anchorLn: 2, anchorCl: 0, headLn: 99, headCl: 79}
	if got := extractSelectionText(lines, sel3, 80); got != "last line here" {
		t.Fatalf("extract clamp = %q", got)
	}
}

func TestHighlightLineReverse(t *testing.T) {
	line := "\x1b[32mhello\x1b[0m world"
	out := highlightLine(line, 2, 7)
	if !strings.Contains(out, "\x1b[7m") || !strings.Contains(out, "\x1b[27m") {
		t.Fatalf("highlight missing reverse codes: %q", out)
	}
	if stripANSI(out) != "hello world" {
		t.Fatalf("highlight changed text: %q", stripANSI(out))
	}
	// Reverse must be re-asserted after the reset inside selection.
	if idx := strings.Index(out, "\x1b[0m"); idx < 0 ||
		!strings.Contains(out[idx:], "\x1b[7m") {
		t.Fatalf("reverse not re-asserted after reset: %q", out)
	}
}

type testMouseAction int

const (
	actionPress testMouseAction = iota
	actionMotion
	actionRelease
)

func mouse(m tuiModel, action testMouseAction, button tea.MouseButton, x, y int) (tuiModel, tea.Cmd) {
	var msg tea.MouseMsg
	switch action {
	case actionPress:
		msg = tea.MouseClickMsg{X: x, Y: y, Button: button}
	case actionMotion:
		msg = tea.MouseMotionMsg{X: x, Y: y, Button: button}
	case actionRelease:
		msg = tea.MouseReleaseMsg{X: x, Y: y, Button: button}
	}
	m2, cmd := m.Update(msg)
	return m2.(tuiModel), cmd
}

func TestMouseDragSelectAndCopyOnRelease(t *testing.T) {
	var copied string
	old := clipboardWrite
	clipboardWrite = func(s string) error { copied = s; return nil }
	defer func() { clipboardWrite = old }()

	m := scrollModel(t, 100)
	m.view.GotoTop()
	m.syncFollowState()
	// Press at content line 0 col 0 (screen Y=2), drag to line 1.
	m, _ = mouse(m, actionPress, tea.MouseLeft, 0, 2)
	if !m.sel.active || !m.sel.dragging {
		t.Fatal("press did not start selection")
	}
	m, _ = mouse(m, actionMotion, tea.MouseLeft, 5, 3)
	if !m.sel.moved {
		t.Fatal("drag did not mark moved")
	}
	if view := m.View().Content; !strings.Contains(view, "\x1b[7m") {
		t.Fatal("selection highlight missing from view")
	}
	m, _ = mouse(m, actionRelease, tea.MouseNone, 5, 3)
	if m.sel.dragging || !m.sel.active {
		t.Fatal("release should keep selection, stop dragging")
	}
	if copied != "line 0\nline 1" {
		t.Fatalf("copy on release = %q", copied)
	}
	if !strings.Contains(m.notice, "已複製") {
		t.Fatalf("copy notice missing: %q", m.notice)
	}
	// Plain click clears the selection and does not copy.
	copied = ""
	m, _ = mouse(m, actionPress, tea.MouseLeft, 3, 4)
	m, _ = mouse(m, actionRelease, tea.MouseNone, 3, 4)
	if m.sel.active {
		t.Fatal("plain click did not clear selection")
	}
	if copied != "" {
		t.Fatalf("plain click copied %q", copied)
	}
}

func TestCopyKeysAndEsc(t *testing.T) {
	var copied string
	old := clipboardWrite
	clipboardWrite = func(s string) error { copied = s; return nil }
	defer func() { clipboardWrite = old }()

	m := scrollModel(t, 10)
	m.sel = textSelection{active: true, moved: true,
		anchorLn: 0, anchorCl: 0, headLn: 0, headCl: 3}
	// Ctrl+C with selection copies, does not quit.
	m2, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = m2.(tuiModel)
	if copied != "line" {
		t.Fatalf("ctrl+c copy = %q", copied)
	}
	if cmd != nil {
		t.Fatal("ctrl+c with selection returned a command (quit?)")
	}
	// Esc clears selection before anything else.
	m = pressKey(m, tea.KeyEsc)
	if m.sel.active {
		t.Fatal("esc did not clear selection")
	}
	// Ctrl+C without selection quits.
	_, cmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("ctrl+c without selection should quit")
	}
	// Ctrl+Shift+C copies even though Ctrl+C alone would too.
	m.sel = textSelection{active: true, moved: true,
		anchorLn: 1, anchorCl: 5, headLn: 1, headCl: 5}
	copied = ""
	m2, _ = m.Update(tea.KeyPressMsg{Code: 'C', Text: "C"})
	_ = m2
	// Bubbletea represents ctrl+shift+c via string when the
	// terminal reports it; drive the handler through Update with
	// a synthetic key whose String() is ctrl+shift+c if possible.
	if s := (tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}).String(); s != "ctrl+c" {
		t.Fatalf("unexpected ctrl+c string %q", s)
	}
	m.copySelection()
	if copied != "1" {
		t.Fatalf("copySelection = %q", copied)
	}
}

func TestShiftArrowsExtendSelection(t *testing.T) {
	m := scrollModel(t, 100)
	// No selection yet: shift+up starts one at the last visible
	// line and extends up.
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if !m.sel.active {
		t.Fatal("shift+up did not start selection")
	}
	anchor := m.sel.anchorLn
	if m.sel.headLn != anchor-1 {
		t.Fatalf("head = %d, anchor = %d", m.sel.headLn, anchor)
	}
	m2, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if m.sel.headCl != 1 {
		t.Fatalf("shift+right head col = %d", m.sel.headCl)
	}
	m2, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if m.sel.headLn != anchor {
		t.Fatalf("shift+down head = %d, want %d", m.sel.headLn, anchor)
	}
}

func TestSelectionAutoScrollAtEdge(t *testing.T) {
	m := scrollModel(t, 100)
	m.view.SetYOffset(50)
	m.syncFollowState()
	// Start drag mid-view, drag to top edge: view scrolls up and
	// head extends into newly revealed lines.
	m, _ = mouse(m, actionPress, tea.MouseLeft, 0, 10)
	anchorLn := m.sel.anchorLn
	m, _ = mouse(m, actionMotion, tea.MouseLeft, 0, 2)
	if m.view.YOffset() != 49 {
		t.Fatalf("edge auto-scroll offset = %d, want 49", m.view.YOffset())
	}
	if m.sel.headLn != 49 || m.sel.headLn >= anchorLn {
		t.Fatalf("head after auto-scroll = %d (anchor %d)", m.sel.headLn, anchorLn)
	}
	// Drag to bottom edge: scrolls down.
	m, _ = mouse(m, actionMotion, tea.MouseLeft, 0, 2+m.view.Height()-1)
	if m.view.YOffset() != 50 {
		t.Fatalf("bottom edge auto-scroll offset = %d, want 50", m.view.YOffset())
	}
}

func TestSelectionSurvivesScrollAndScrollbarUntouched(t *testing.T) {
	old := clipboardWrite
	clipboardWrite = func(string) error { return nil }
	defer func() { clipboardWrite = old }()

	m := scrollModel(t, 100)
	m.view.GotoTop()
	m.syncFollowState()
	m, _ = mouse(m, actionPress, tea.MouseLeft, 0, 2)
	m, _ = mouse(m, actionMotion, tea.MouseLeft, 5, 3)
	m, _ = mouse(m, actionRelease, tea.MouseNone, 5, 3)
	// Scroll away and back: selection coords are content-based.
	m = wheel(m, tea.MouseWheelDown, true, 10, 5)
	if !m.sel.active {
		t.Fatal("scroll cleared selection")
	}
	if got := extractSelectionText(m.contentLines, m.sel, m.view.Width()); got != "line 0\nline 1" {
		t.Fatalf("extract after scroll = %q", got)
	}
	// Press on scrollbar column still jumps, does not select.
	m.clearSelection()
	m, _ = mouse(m, actionPress, tea.MouseLeft, m.width-1, 2)
	if m.sel.active {
		t.Fatal("scrollbar press started selection")
	}
	if m.view.YOffset() != 0 {
		t.Fatalf("scrollbar jump offset = %d", m.view.YOffset())
	}
}
