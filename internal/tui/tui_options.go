package tui

// Interactive choice options in the TUI, mirroring App semantics
// for muse.create_options buttons:
//
//   - Options render as a button list pinned above the input.
//   - ↑/↓ and Ctrl+P/Ctrl+N move, Enter sends the selected
//     option's exact text as a user message (identical to tapping
//     the button in the App), Esc dismisses, mouse click sends.
//   - Typing a reply always works and is never blocked; sending
//     any real message answers/expires the prompt.
//   - Only the latest unanswered prompt is interactive. Answered
//     (selectedText in payload, or any later user message),
//     dismissed, or superseded prompts stay as summary lines in
//     the conversation and can never be sent again; double Enter
//     cannot double-send.
//
// Option text comes from payload.widgets (see tui_sanitize.go for
// the verified shape). A widget token without payload data never
// becomes a prompt here: it degrades to a summary line instead of
// a button that does nothing.

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/i18n"
	"muse/internal/session"
)

// optionPrompt is the one interactive choice prompt, if any.
type optionPrompt struct {
	widgetID  string
	messageID string
	seq       int64
	options   []string
	idx       int
	sent      bool // Enter/click already consumed it; never resend
}

// optionVisibleCount caps pinned option rows; longer lists window
// around the selection like the completion menu.
const optionVisibleMax = 5

func (m *tuiModel) optionVisibleCount() int {
	if m.activeOptions == nil {
		return 0
	}
	n := min(len(m.activeOptions.options), optionVisibleMax)
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	if maxRows := m.height - chrome - m.draftRowCount() - 2; n > maxRows {
		n = max(maxRows, 1)
	}
	return n
}

// optionMenuRows is the layout space the pinned prompt reserves
// (visible options + hint line), 0 when no prompt is active.
func (m *tuiModel) optionMenuRows() int {
	if m.activeOptions == nil || m.activeOptions.sent {
		return 0
	}
	return m.optionVisibleCount() + 1
}

func (m *tuiModel) optionVisibleStart() int {
	visible := m.optionVisibleCount()
	start := 0
	if m.activeOptions != nil && m.activeOptions.idx >= visible {
		start = m.activeOptions.idx - visible + 1
	}
	if m.activeOptions != nil && start+visible > len(m.activeOptions.options) {
		start = max(len(m.activeOptions.options)-visible, 0)
	}
	return start
}

// optionRowRange returns the [start, end) terminal rows of the
// pinned option menu: below the viewport and completion menu,
// above the divider/draft/input. (-1, -1) when inactive.
func (m tuiModel) optionRowRange() (int, int) {
	rows := m.optionMenuRows()
	if rows == 0 {
		return -1, -1
	}
	start := m.bodyTop() + m.view.Height + m.compMenuRows()
	return start, start + rows
}

// noteSyncMessageForOptions updates prompt state from one synced
// message, in seq order. Called for every sync message, including
// ones dedupe skips: the final reply rendered from the delta
// stream has no widget payload, so the prompt can only arrive via
// this sync echo.
func (m *tuiModel) noteSyncMessageForOptions(msg session.SyncMessage) {
	if m.answeredWidgets == nil {
		m.answeredWidgets = map[string]bool{}
	}
	if msg.Role == "user" {
		if msg.Seq > m.lastUserSeq {
			m.lastUserSeq = msg.Seq
		}
		// Any later user message answers/expires the prompt,
		// exactly like replying in the App instead of tapping.
		if m.activeOptions != nil && msg.Seq > m.activeOptions.seq {
			m.answeredWidgets[m.activeOptions.widgetID] = true
			m.activeOptions = nil
			m.layout()
		}
		return
	}
	if msg.Role != "assistant" {
		return
	}
	w := session.OptionWidget(msg.Widgets)
	if w == nil {
		return
	}
	if w.Selected != "" || msg.Seq < m.lastUserSeq || m.answeredWidgets[w.ID] || m.dismissedWidgets[w.ID] {
		m.answeredWidgets[w.ID] = true
		if m.activeOptions != nil && m.activeOptions.widgetID == w.ID {
			m.activeOptions = nil
			m.layout()
		}
		return
	}
	if m.activeOptions != nil && m.activeOptions.widgetID == w.ID {
		return // same prompt re-synced; keep selection
	}
	// Latest unanswered prompt wins; the previous one expires to
	// its summary line.
	if m.activeOptions != nil {
		m.answeredWidgets[m.activeOptions.widgetID] = true
	}
	m.activeOptions = &optionPrompt{
		widgetID: w.ID, messageID: msg.ID, seq: msg.Seq,
		options: append([]string{}, w.Options...),
	}
	m.layout()
}

// expireActiveOptions answers the prompt because the user sent a
// real message (typed, queued, or a skill invocation).
func (m *tuiModel) expireActiveOptions() {
	if m.activeOptions != nil {
		if m.answeredWidgets == nil {
			m.answeredWidgets = map[string]bool{}
		}
		m.answeredWidgets[m.activeOptions.widgetID] = true
		m.activeOptions = nil
		m.layout()
	}
}

// dismissActiveOptions is Esc: hide the prompt without answering.
// The summary line stays in the conversation; typing still works.
func (m *tuiModel) dismissActiveOptions() {
	if m.activeOptions == nil {
		return
	}
	if m.dismissedWidgets == nil {
		m.dismissedWidgets = map[string]bool{}
	}
	m.dismissedWidgets[m.activeOptions.widgetID] = true
	m.activeOptions = nil
	m.layout()
	m.refresh()
}

// moveActiveOption applies one navigation key; reports handled.
func (m *tuiModel) moveActiveOption(key string) bool {
	p := m.activeOptions
	if p == nil || p.sent || len(p.options) == 0 {
		return false
	}
	idx, ok := menuNav(p.idx, len(p.options), key, m.optionVisibleCount())
	if !ok {
		return false
	}
	p.idx = idx
	return true
}

// sendActiveOption sends the selected option's exact text, the
// same message an App tap sends. The prompt is consumed before
// sending, so repeated Enter/click cannot double-send. While
// busy the choice queues like a typed message.
func (m *tuiModel) sendActiveOption() tea.Cmd {
	p := m.activeOptions
	if p == nil || p.sent || len(p.options) == 0 {
		return nil
	}
	text := p.options[p.idx]
	p.sent = true
	m.expireActiveOptions()
	m.history = append(m.history, text)
	m.histIdx = len(m.history)
	if m.busy {
		m.queue = append(m.queue, text)
		m.lines = append(m.lines, toolStyle.Render(
			fmt.Sprintf(i18n.T("（已排入佇列 #%d）%s"), len(m.queue), session.FirstLine(session.SanitizeDisplayText(text)))))
		m.refresh()
		return nil
	}
	return m.submitText(text)
}

// optionMenu renders the pinned button list above the input.
func (m tuiModel) optionMenu() string {
	p := m.activeOptions
	if p == nil || p.sent {
		return ""
	}
	var b strings.Builder
	visible := m.optionVisibleCount()
	start := m.optionVisibleStart()
	for i := start; i < start+visible && i < len(p.options); i++ {
		b.WriteString(renderOptionRow(i, p.options[i], i == p.idx, m.width) + "\n")
	}
	hint := i18n.T("選項：↑↓ 選擇 · Enter 送出 · Esc 忽略 · 或直接打字回覆")
	if len(p.options) > visible {
		hint = fmt.Sprintf(i18n.T("選項 %d/%d：↑↓ 選擇 · Enter 送出 · Esc 忽略 · 或直接打字回覆"), p.idx+1, len(p.options))
	}
	b.WriteString(truncateLine(subtleStyle.Render("  "+hint), m.width))
	return b.String()
}
