package tui

import (
	"fmt"
	"strings"

	"muse/internal/i18n"
	"muse/internal/session"
)

const queueDockMaxRows = 3

// queueDockRows returns the exact terminal rows reserved by the live
// queue dock immediately above the composer (0 when empty or when the
// terminal is too short). It clamps against chrome + draftRowCount() + 1
// and MUST NOT call compMenuRows() or optionMenuRows() (avoids layout cycles).
func (m tuiModel) queueDockRows() int {
	if len(m.queue) == 0 {
		return 0
	}
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	avail := m.height - chrome - m.draftRowCount() - 1
	want := min(len(m.queue)+1, queueDockMaxRows)
	return max(min(want, avail), 0)
}

// renderQueueDock renders the live busy-queue preview immediately above
// the composer. Its line count always equals queueDockRows() and every
// row is truncated to width.
func (m tuiModel) renderQueueDock(width int) string {
	rows := m.queueDockRows()
	if rows == 0 {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	hint := i18n.T("執行後自動送出")
	if !m.busy {
		hint = i18n.T("Esc 收回")
	}
	if rows == 1 {
		headerLabel := i18n.Tf("佇列 %d", len(m.queue))
		preview := queueItemPreview(m.queue[0])
		line := fmt.Sprintf("  %s · %s · %s",
			accentStyle.Render(headerLabel),
			statusStyle.Render("#1 "+preview),
			subtleStyle.Render(hint))
		return truncateLine(line, width)
	}
	visible := min(rows-1, len(m.queue))
	headerLabel := i18n.Tf("佇列 %d", len(m.queue))
	if overflow := len(m.queue) - visible; overflow > 0 {
		headerLabel = i18n.Tf("佇列 %d（+%d）", len(m.queue), overflow)
	}
	lines := make([]string, 0, rows)
	header := fmt.Sprintf("  %s · %s",
		accentStyle.Render(headerLabel),
		subtleStyle.Render(hint))
	lines = append(lines, truncateLine(header, width))
	for i := 0; i < visible; i++ {
		preview := queueItemPreview(m.queue[i])
		line := fmt.Sprintf("  %s %s",
			subtleStyle.Render(fmt.Sprintf("#%d", i+1)),
			statusStyle.Render(preview))
		lines = append(lines, truncateLine(line, width))
	}
	return strings.Join(lines, "\n")
}

func queueItemPreview(raw string) string {
	return session.FirstLine(session.SanitizeDisplayText(raw))
}
