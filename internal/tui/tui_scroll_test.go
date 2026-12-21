package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestScrollbarThumbMath(t *testing.T) {
	cases := []struct {
		total, height, offset int
		wantStart, wantSize   int
	}{
		{5, 10, 0, 0, 10},    // fits: full-height thumb
		{10, 10, 0, 0, 10},   // exactly fits
		{100, 10, 0, 0, 1},   // top
		{100, 10, 90, 9, 1},  // bottom
		{100, 10, 45, 5, 1},  // middle (rounded)
		{50, 10, 0, 0, 2},    // proportional size
		{50, 10, 40, 8, 2},   // bottom with size 2
		{50, 10, 20, 4, 2},   // middle
		{100, 10, -5, 0, 1},  // clamped low
		{100, 10, 999, 9, 1}, // clamped high
		{100, 0, 0, 0, 0},    // degenerate height
	}
	for _, c := range cases {
		start, size := scrollbarThumb(c.total, c.height, c.offset)
		if start != c.wantStart || size != c.wantSize {
			t.Errorf("thumb(total=%d h=%d off=%d) = (%d,%d), want (%d,%d)",
				c.total, c.height, c.offset, start, size, c.wantStart, c.wantSize)
		}
	}
	// Start is monotonic in offset and thumb stays in track.
	prev := -1
	for off := 0; off <= 190; off += 7 {
		start, size := scrollbarThumb(200, 20, off)
		if start < prev || start+size > 20 || size < 1 {
			t.Fatalf("thumb off=%d start=%d size=%d not monotonic/in-track", off, start, size)
		}
		prev = start
	}
}

func TestWheelDeltaAndNearBottom(t *testing.T) {
	if wheelDelta(false) != 3 || wheelDelta(true) != 9 {
		t.Fatalf("wheel delta = %d/%d, want 3/9", wheelDelta(false), wheelDelta(true))
	}
	if !isNearBottom(90, 100, 10) || !isNearBottom(88, 100, 10) {
		t.Fatal("at/near bottom not detected")
	}
	if isNearBottom(80, 100, 10) {
		t.Fatal("far from bottom reported near")
	}
	if !isNearBottom(0, 5, 10) {
		t.Fatal("content that fits should count as bottom")
	}
}

func scrollModel(t *testing.T, n int) tuiModel {
	t.Helper()
	m := testModel(t)
	m.lines = nil
	for i := 0; i < n; i++ {
		m.lines = append(m.lines, fmt.Sprintf("line %d", i))
	}
	m.refresh()
	return m
}

func wheel(m tuiModel, button tea.MouseButton, shift bool, x, y int) tuiModel {
	m2, _ := m.Update(tea.MouseMsg{
		X: x, Y: y, Button: button, Action: tea.MouseActionPress, Shift: shift,
	})
	return m2.(tuiModel)
}

func TestMouseWheelScrolling(t *testing.T) {
	m := scrollModel(t, 100)
	if !m.view.AtBottom() {
		t.Fatal("should start at bottom (auto-follow)")
	}
	bottom := m.view.YOffset
	m = wheel(m, tea.MouseButtonWheelUp, false, 10, 5)
	if m.view.YOffset != bottom-3 {
		t.Fatalf("wheel up: offset %d, want %d", m.view.YOffset, bottom-3)
	}
	if m.followBottom {
		t.Fatal("scrolled up but still following")
	}
	m = wheel(m, tea.MouseButtonWheelUp, true, 10, 5)
	if m.view.YOffset != bottom-12 {
		t.Fatalf("shift+wheel up: offset %d, want %d", m.view.YOffset, bottom-12)
	}
	m = wheel(m, tea.MouseButtonWheelDown, false, 10, 5)
	if m.view.YOffset != bottom-9 {
		t.Fatalf("wheel down: offset %d, want %d", m.view.YOffset, bottom-9)
	}
	// Wheel down past bottom clamps and re-engages follow.
	for i := 0; i < 10; i++ {
		m = wheel(m, tea.MouseButtonWheelDown, true, 10, 5)
	}
	if !m.view.AtBottom() || !m.followBottom || m.newBelow {
		t.Fatalf("not back at bottom: off=%d follow=%v newBelow=%v",
			m.view.YOffset, m.followBottom, m.newBelow)
	}
}

func TestAutoFollowAndNewBelowIndicator(t *testing.T) {
	m := scrollModel(t, 100)
	// At bottom: new content sticks to bottom, no indicator.
	m.lines = append(m.lines, "new at bottom")
	m.refresh()
	if !m.view.AtBottom() || m.newBelow {
		t.Fatal("auto-follow broke at bottom")
	}
	// Scroll up, then new content must not yank the view.
	m = wheel(m, tea.MouseButtonWheelUp, true, 10, 5)
	m = wheel(m, tea.MouseButtonWheelUp, true, 10, 5)
	off := m.view.YOffset
	m.lines = append(m.lines, "arrived while scrolled up")
	m.refresh()
	if m.view.YOffset != off {
		t.Fatalf("view yanked: offset %d -> %d", off, m.view.YOffset)
	}
	if !m.newBelow {
		t.Fatal("newBelow indicator not set")
	}
	if view := m.View(); !strings.Contains(view, "↓ 新訊息") {
		t.Fatalf("indicator missing from view:\n%s", view)
	}
	// End returns to bottom and clears the indicator.
	m = pressKey(m, tea.KeyEnd)
	if !m.view.AtBottom() || m.newBelow || !m.followBottom {
		t.Fatal("End did not return to bottom")
	}
	// Clicking the footer indicator also returns to bottom.
	m = wheel(m, tea.MouseButtonWheelUp, true, 10, 5)
	m.lines = append(m.lines, "another")
	m.refresh()
	if !m.newBelow {
		t.Fatal("indicator not set again")
	}
	m2, _ := m.Update(tea.MouseMsg{
		X: 5, Y: m.height - 1,
		Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m2.(tuiModel)
	if !m.view.AtBottom() || m.newBelow {
		t.Fatal("footer click did not return to bottom")
	}
}

func TestKeyboardScrollHomeEndPg(t *testing.T) {
	m := scrollModel(t, 100)
	m = pressKey(m, tea.KeyPgUp)
	if m.view.AtBottom() || m.followBottom {
		t.Fatal("PgUp did not scroll up / unfollow")
	}
	m = pressKey(m, tea.KeyPgDown)
	if !m.view.AtBottom() {
		t.Fatal("PgDown did not return to bottom")
	}
	m = pressKey(m, tea.KeyHome) // empty input: top
	if m.view.YOffset != 0 {
		t.Fatalf("Home offset = %d, want 0", m.view.YOffset)
	}
	m = pressKey(m, tea.KeyEnd)
	if !m.view.AtBottom() {
		t.Fatal("End did not go to bottom")
	}
}

func TestScrollbarRenderedAndLayout(t *testing.T) {
	m := scrollModel(t, 100)
	if m.view.Width != m.width-scrollbarCols {
		t.Fatalf("viewport width %d, want %d (scrollbar cols reserved)",
			m.view.Width, m.width-scrollbarCols)
	}
	view := m.View()
	if !strings.Contains(view, "█") || !strings.Contains(view, "│") {
		t.Fatalf("scrollbar glyphs missing:\n%s", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > m.width {
			t.Fatalf("line wider than terminal (%d > %d): %q", w, m.width, line)
		}
	}
	// Resize keeps scrollbar and follow state sane.
	m2, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = m2.(tuiModel)
	if m.view.Width != 60-scrollbarCols || !m.view.AtBottom() {
		t.Fatalf("after resize width=%d atBottom=%v", m.view.Width, m.view.AtBottom())
	}
	if view := m.View(); !strings.Contains(view, "█") {
		t.Fatal("scrollbar missing after resize")
	}
}

func TestWheelOverMenuScrollsSelection(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "/")
	if !m.comp.Open {
		t.Fatal("menu not open")
	}
	menuStart, _ := m.menuRowRange()
	off := m.view.YOffset
	m = wheel(m, tea.MouseButtonWheelDown, false, 10, menuStart)
	if m.comp.Idx != 1 {
		t.Fatalf("wheel over menu: idx %d, want 1", m.comp.Idx)
	}
	if m.view.YOffset != off {
		t.Fatal("wheel over menu also scrolled conversation")
	}
	m = wheel(m, tea.MouseButtonWheelUp, false, 10, menuStart)
	if m.comp.Idx != 0 {
		t.Fatalf("wheel up over menu: idx %d, want 0", m.comp.Idx)
	}
	// Clicking a menu item applies it.
	m2, _ := m.Update(tea.MouseMsg{
		X: 5, Y: menuStart + 1, // second item: /project
		Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m2.(tuiModel)
	if m.input.Value() != "/project " {
		t.Fatalf("menu click apply failed: %q", m.input.Value())
	}
}

func TestScrollbarClickJumpAndInputClick(t *testing.T) {
	m := scrollModel(t, 100)
	// Click top of scrollbar track -> near top.
	m2, _ := m.Update(tea.MouseMsg{
		X: m.width - 1, Y: 2,
		Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m2.(tuiModel)
	if m.view.YOffset != 0 {
		t.Fatalf("scrollbar top click offset %d, want 0", m.view.YOffset)
	}
	// Click bottom of track -> bottom.
	m2, _ = m.Update(tea.MouseMsg{
		X: m.width - 1, Y: 2 + m.view.Height - 1,
		Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m2.(tuiModel)
	if !m.view.AtBottom() {
		t.Fatal("scrollbar bottom click did not go to bottom")
	}
	// Click input row focuses input (returns blink cmd, stays focused).
	m.input.Blur()
	m2, cmd := m.Update(tea.MouseMsg{
		X: 5, Y: m.height - 2,
		Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m2.(tuiModel)
	if !m.input.Focused() || cmd == nil {
		t.Fatal("input click did not focus input")
	}
}
