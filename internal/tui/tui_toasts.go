package tui

import (
	"fmt"
	"strings"

	"muse/internal/session"
)

const (
	defaultNoticeTicks = 4 // ~8s at the 2s tick
	toastQueueMax      = 5 // max queued toasts behind the active notice
)

type toastItem struct {
	text  string
	ticks int
}

// enqueueNotice shows the newest transient footer toast immediately (so the
// action the user just triggered always gives instant feedback) while keeping
// still-unread prior toasts in a bounded ring queue behind it (displayed as +N
// and resumed when the newest toast expires).
func (m *tuiModel) enqueueNotice(s string, ticks int) {
	clean := session.SanitizeDisplayText(strings.TrimSpace(s))
	if clean == "" {
		return
	}
	if ticks <= 0 {
		ticks = defaultNoticeTicks
	}
	if m.notice == "" {
		m.notice = clean
		m.noticeTicks = ticks
		return
	}
	if m.notice == clean {
		if ticks > m.noticeTicks {
			m.noticeTicks = ticks
		}
		return
	}
	// Push the displaced active toast to the front of the backlog if it still
	// has time remaining and isn't already queued right behind.
	if m.noticeTicks > 0 && (len(m.noticeQueue) == 0 || m.noticeQueue[0].text != m.notice) {
		prev := toastItem{text: m.notice, ticks: m.noticeTicks}
		m.noticeQueue = append([]toastItem{prev}, m.noticeQueue...)
	}
	// Drop any duplicate copy of the new message already sitting in backlog.
	filtered := m.noticeQueue[:0]
	for _, item := range m.noticeQueue {
		if item.text != clean {
			filtered = append(filtered, item)
		}
	}
	m.noticeQueue = filtered
	if len(m.noticeQueue) > toastQueueMax {
		m.noticeQueue = m.noticeQueue[:toastQueueMax]
	}
	m.notice = clean
	m.noticeTicks = ticks
}

// tickNotice advances the active toast countdown and promotes the next queued
// toast when the current one expires.
func (m *tuiModel) tickNotice() {
	if m.noticeTicks > 0 {
		m.noticeTicks--
		if m.noticeTicks > 0 {
			return
		}
		m.promoteNextNotice()
		return
	}
	if m.notice == "" && len(m.noticeQueue) > 0 {
		m.promoteNextNotice()
	}
}

func (m *tuiModel) promoteNextNotice() {
	if len(m.noticeQueue) == 0 {
		m.notice = ""
		return
	}
	next := m.noticeQueue[0]
	if len(m.noticeQueue) == 1 {
		m.noticeQueue = nil
	} else {
		m.noticeQueue = m.noticeQueue[1:]
	}
	m.notice = next.text
	m.noticeTicks = next.ticks
}

func (m tuiModel) noticeDisplayText() string {
	if m.notice == "" {
		return ""
	}
	if n := len(m.noticeQueue); n > 0 {
		return fmt.Sprintf("%s (+%d)", m.notice, n)
	}
	return m.notice
}
