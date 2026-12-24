package tui

// Mouse wheel scrolling, visible scrollbar, and auto-follow logic
// for the conversation viewport. Pure math helpers live here so the
// thumb/auto-follow behavior is unit-testable without a TTY.
//
// Text selection is native (tui_select.go): drag selects, release
// copies by default, Ctrl+C copies a selection. The terminal's own
// Shift+drag selection also still works.

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	wheelLines      = 3 // lines per wheel notch
	wheelShiftLines = 9 // Shift+wheel: faster (when terminal reports it)
	nearBottomLines = 2 // within this many lines of bottom = following
	scrollbarCols   = 2 // reserved columns: space + scrollbar glyph
)

// wheelDelta is how many lines one wheel notch scrolls.
func wheelDelta(shift bool) int {
	if shift {
		return wheelShiftLines
	}
	return wheelLines
}

func maxYOffsetFor(total, height int) int {
	if height <= 0 {
		return 0
	}
	return max(total-height, 0)
}

// isNearBottom reports whether offset is at/near the bottom, i.e.
// new content should keep the view stuck to the bottom.
func isNearBottom(offset, total, height int) bool {
	return maxYOffsetFor(total, height)-offset <= nearBottomLines
}

// scrollbarThumb returns the thumb start row and size (in track
// rows) for a viewport of height rows showing total lines at
// offset. Content that fits gets a full-height thumb.
func scrollbarThumb(total, height, offset int) (start, size int) {
	if height <= 0 {
		return 0, 0
	}
	if total <= height {
		return 0, height
	}
	// Thumb size proportional to the visible fraction.
	size = (height*height + total/2) / total
	if size < 1 {
		size = 1
	}
	if size > height {
		size = height
	}
	maxOff := maxYOffsetFor(total, height)
	if offset < 0 {
		offset = 0
	}
	if offset > maxOff {
		offset = maxOff
	}
	if maxOff == 0 {
		return 0, size
	}
	start = ((height-size)*offset + maxOff/2) / maxOff
	if start > height-size {
		start = height - size
	}
	return start, size
}

// renderWithScrollbar appends a scrollbar column to body: █ thumb,
// │ track. Body lines are padded/truncated to width first so the
// scrollbar stays aligned on the right edge.
func renderWithScrollbar(body string, width, height, total, offset int) string {
	if height <= 0 {
		return body
	}
	lines := strings.Split(body, "\n")
	for len(lines) < height {
		lines = append(lines, "")
	}
	lines = lines[:height]
	scrollable := total > height
	start, size := scrollbarThumb(total, height, offset)
	out := make([]string, height)
	for i, line := range lines {
		line = truncateLine(line, width)
		if pad := width - lipgloss.Width(line); pad > 0 {
			line += strings.Repeat(" ", pad)
		}
		glyph := " "
		if scrollable {
			glyph = scrollTrackStyle.Render("│")
			if i >= start && i < start+size {
				glyph = scrollThumbStyle.Render("█")
			}
		}
		out[i] = line + " " + glyph
	}
	return strings.Join(out, "\n")
}

// syncFollowState recomputes follow/newBelow after a manual scroll.
func (m *tuiModel) syncFollowState() {
	m.followBottom = isNearBottom(m.view.YOffset(), m.view.TotalLineCount(), m.view.Height())
	if m.view.AtBottom() {
		m.newBelow = false
	}
}

// scrollLines scrolls by delta (negative = up) and updates follow.
func (m *tuiModel) scrollLines(delta int) {
	if delta < 0 {
		m.view.ScrollUp(-delta)
	} else if delta > 0 {
		m.view.ScrollDown(delta)
	}
	m.syncFollowState()
}

func (m *tuiModel) gotoBottom() {
	m.view.GotoBottom()
	m.followBottom = true
	m.newBelow = false
}

func (m *tuiModel) gotoTop() {
	m.view.GotoTop()
	m.syncFollowState()
}

// compVisibleStart is the first menu item index shown, shared by
// rendering and mouse hit-testing.
func (m tuiModel) compVisibleStart() int {
	visible := m.compVisibleCount()
	start := 0
	if m.comp.Idx >= visible {
		start = m.comp.Idx - visible + 1
	}
	if start+visible > len(m.comp.Items) {
		start = max(len(m.comp.Items)-visible, 0)
	}
	return start
}

// menuRowRange returns the [start, end) terminal rows of the
// completion menu's item+hint body, or (-1, -1) when closed.
// When compFramed() is true, the top border sits at start-1 so
// start+i always maps directly to visible item i.
func (m tuiModel) menuRowRange() (int, int) {
	if !m.comp.Open {
		return -1, -1
	}
	start := m.bodyTop() + m.view.Height()
	if m.compFramed() {
		start++
	}
	return start, start + m.compVisibleCount() + 1 // items + hint/bottom border
}

// handleMouse implements wheel scrolling (conversation or menu
// selection), mouse text selection drag, scrollbar click/drag
// jump, new-message indicator click, menu item click, and input
// focus click.
func (m *tuiModel) handleMouse(msg tea.MouseMsg) tea.Cmd {
	if m.editor.open {
		return nil
	}
	if handled, cmd := m.handleJobManagerMouse(msg); handled {
		return cmd
	}
	if handled, cmd := m.handlePanelMouse(msg); handled {
		return cmd
	}
	if m.handleSelectionMouse(msg) {
		return nil
	}
	ev := msg.Mouse()
	_, isClick := msg.(tea.MouseClickMsg)
	_, isMotion := msg.(tea.MouseMotionMsg)
	_, isWheel := msg.(tea.MouseWheelMsg)
	shift := ev.Mod&tea.ModShift != 0

	menuStart, menuEnd := m.menuRowRange()
	menuTop := menuStart
	if m.compFramed() && menuStart > 0 {
		menuTop = menuStart - 1
	}
	overMenu := menuStart >= 0 && ev.Y >= menuTop && ev.Y < menuEnd
	optStart, optEnd := m.optionRowRange()
	overOptions := optStart >= 0 && ev.Y >= optStart && ev.Y < optEnd
	pinStart, pinEnd := m.pinnedApprovalRowRange()
	overPinnedApproval := pinStart >= 0 && ev.Y >= pinStart && ev.Y < pinEnd
	composerStart := m.height - m.composerChromeRows() - m.draftRowCount()
	footerRow := m.height - 1

	switch ev.Button {
	case tea.MouseWheelUp, tea.MouseWheelDown:
		if !isWheel || m.showShortcuts {
			return nil
		}
		dir := 1
		if ev.Button == tea.MouseWheelUp {
			dir = -1
		}
		if overPinnedApproval {
			return nil
		}
		if overOptions && m.activeOptions != nil {
			key := "down"
			if dir < 0 {
				key = "up"
			}
			m.moveActiveOption(key)
			return nil
		}
		if overMenu && len(m.comp.Items) > 0 {
			step := 1
			if shift {
				step = 3
			}
			m.comp.Idx += dir * step
			if m.comp.Idx < 0 {
				m.comp.Idx = 0
			}
			if m.comp.Idx > len(m.comp.Items)-1 {
				m.comp.Idx = len(m.comp.Items) - 1
			}
			return nil
		}
		m.scrollLines(dir * wheelDelta(shift))
		return nil
	case tea.MouseLeft:
		if !isClick && !isMotion {
			return nil
		}
		// Scrollbar click/drag: jump proportionally.
		if ev.X >= m.scrollbarX() && ev.X < m.chatAreaWidth() && ev.Y >= m.bodyTop() && ev.Y < m.bodyTop()+m.view.Height() {
			if m.view.Height() > 1 {
				frac := float64(ev.Y-m.bodyTop()) / float64(m.view.Height()-1)
				maxOff := maxYOffsetFor(m.view.TotalLineCount(), m.view.Height())
				m.view.SetYOffset(int(frac*float64(maxOff) + 0.5))
				m.syncFollowState()
			}
			return nil
		}
		if !isClick {
			return nil
		}
		switch {
		case overPinnedApproval:
			return nil
		case overOptions && m.activeOptions != nil && ev.Y < optEnd-1:
			// Click = App tap: select and send that option.
			idx := m.optionVisibleStart() + (ev.Y - optStart)
			if idx >= 0 && idx < len(m.activeOptions.options) {
				m.activeOptions.idx = idx
				return m.sendActiveOption()
			}
		case overMenu && len(m.comp.Items) > 0 && ev.Y >= menuStart && ev.Y < menuEnd-1:
			idx := m.compVisibleStart() + (ev.Y - menuStart)
			if idx >= 0 && idx < len(m.comp.Items) {
				m.comp.Idx = idx
				return m.activateSelectedCompletion()
			}
		case ev.Y == footerRow && m.newBelow:
			m.gotoBottom()
		case ev.Y >= composerStart && ev.Y <= footerRow:
			return m.composer.Focus()
		}
		return nil
	}
	return nil
}
