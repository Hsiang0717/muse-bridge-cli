package main

// Command panels: slash-command lists and results render as a
// menu / overlay panel above the conversation, never as text
// appended to the chat window. Switching commands open the
// existing argument submenu; informational commands (/help,
// /status, /agents, /search) open this scrollable panel;
// one-line results and errors go to the footer notice (toast).
// Esc cancels with no trace in the conversation.

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type panelItem struct {
	Label   string
	Desc    string
	Action  string // Enter executes this slash text
	Insert  string // Enter fills the input with this text
	Current bool   // marked as the current value
}

type panelState struct {
	Open       bool
	Title      string
	Lines      []string // informational content (no selection)
	Items      []panelItem
	Idx        int
	Offset     int
	Query      string
	Filterable bool
}

func (m *tuiModel) openPanel(title string, lines []string, items []panelItem, preselect int) {
	m.panel = panelState{
		Open: true, Title: title, Lines: lines, Items: items,
		Idx: preselect, Filterable: len(items) > 0,
	}
	m.comp = completionState{}
	m.showShortcuts = false
	m.layout()
}

// openArgMenu opens an existing argument submenu by filling the
// input (e.g. "/project "), so bare switching commands present
// the same menu as typing the command plus a space. When the
// submenu has no items, say so in the footer instead of leaving
// a dangling half-typed command with no explanation.
func (m *tuiModel) openArgMenu(text, emptyNotice string) tea.Cmd {
	m.input.SetValue(text)
	m.input.CursorEnd()
	m.compDismissed = ""
	cmd := m.refreshCompletion()
	if !m.comp.Open {
		m.input.Reset()
		m.setNotice(emptyNotice)
		m.layout()
	}
	return cmd
}

func (m *tuiModel) panelVisibleItems() []panelItem {
	if m.panel.Query == "" {
		return m.panel.Items
	}
	q := strings.ToLower(m.panel.Query)
	var out []panelItem
	for _, it := range m.panel.Items {
		hay := strings.ToLower(it.Label + " " + it.Desc)
		if strings.Contains(hay, q) || fuzzyMatch(q, strings.ToLower(it.Label)) {
			out = append(out, it)
		}
	}
	return out
}

// panelContentRows is the number of body rows available for panel
// content (title + hint/query rows take the first two).
func (m tuiModel) panelContentRows() int {
	return max(m.view.Height-2, 1)
}

func (m tuiModel) panelView() string {
	h := max(m.view.Height, 1)
	items := m.panelVisibleItems()
	pos := ""
	if len(items) > 0 {
		pos = fmt.Sprintf("（%d/%d）", min(m.panel.Idx+1, len(items)), len(items))
	}
	hint := "↑↓ 捲動 · PgUp/PgDn 跳頁 · Home/End 首尾 · Esc 關閉"
	if len(m.panel.Items) > 0 {
		hint = "↑↓/Ctrl+P/Ctrl+N 選擇 · Enter 確認 · 打字篩選 · PgUp/PgDn 跳頁 · Esc 取消"
	}
	if m.width > 0 && m.width < 56 {
		hint = "↑↓ 選擇 · Enter 確認 · Esc 取消"
	}
	if m.panel.Query != "" {
		hint = "篩選: " + m.panel.Query + " · " + hint
	}
	rows := []string{
		truncateLine(titleStyle.Render(sanitizeDisplayText(m.panel.Title)+pos), m.width),
		truncateLine(statusStyle.Render("  "+hint), m.width),
	}
	contentRows := m.panelContentRows()
	if len(m.panel.Items) > 0 {
		if len(items) == 0 {
			rows = append(rows, statusStyle.Render("  沒有符合的項目"))
		}
		start := 0
		if m.panel.Idx >= contentRows {
			start = m.panel.Idx - contentRows + 1
		}
		if start+contentRows > len(items) {
			start = max(len(items)-contentRows, 0)
		}
		for i := start; i < start+contentRows && i < len(items); i++ {
			it := items[i]
			mark := "  "
			if it.Current {
				mark = "* "
			}
			line := mark + sanitizeDisplayText(it.Label)
			if it.Desc != "" {
				line += "  —  " + sanitizeDisplayText(it.Desc)
			}
			if i == m.panel.Idx {
				line = selectedStyle.Render("› " + strings.TrimPrefix(line, "  "))
				if it.Current {
					line = selectedStyle.Render("›* " + sanitizeDisplayText(it.Label))
					if it.Desc != "" {
						line += selectedStyle.Render("  —  " + sanitizeDisplayText(it.Desc))
					}
				}
			} else {
				line = statusStyle.Render(line)
			}
			rows = append(rows, truncateLine(line, m.width))
		}
	} else {
		lines := m.panel.Lines
		off := min(max(m.panel.Offset, 0), max(len(lines)-contentRows, 0))
		end := min(off+contentRows, len(lines))
		for _, l := range lines[off:end] {
			rows = append(rows, truncateLine(sanitizeDisplayText(l), m.width))
		}
		if len(lines) > contentRows {
			rows = append(rows, truncateLine(statusStyle.Render(
				fmt.Sprintf("  … %d-%d / %d 行", off+1, end, len(lines))), m.width))
		}
	}
	for len(rows) < h {
		rows = append(rows, "")
	}
	return strings.Join(rows[:h], "\n")
}

func (m *tuiModel) closePanel() {
	m.panel = panelState{}
	m.layout()
}

// activatePanelItem runs the selected panel item: Action executes
// a slash command, Insert fills the input for editing.
func (m *tuiModel) activatePanelItem() tea.Cmd {
	items := m.panelVisibleItems()
	if len(items) == 0 || m.panel.Idx < 0 || m.panel.Idx >= len(items) {
		m.closePanel()
		return nil
	}
	it := items[m.panel.Idx]
	m.closePanel()
	switch {
	case it.Action != "":
		m.history = append(m.history, it.Action)
		m.histIdx = len(m.history)
		return m.slash(it.Action)
	case it.Insert != "":
		m.input.SetValue(it.Insert)
		m.input.CursorEnd()
		return m.refreshCompletion()
	default:
		return nil
	}
}

// handlePanelKey consumes keys while a panel is open. It returns
// handled=false only for keys the panel does not claim.
func (m *tuiModel) handlePanelKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.panel.Open {
		return false, nil
	}
	key := msg.String()
	items := m.panelVisibleItems()
	page := m.panelContentRows()
	switch key {
	case "ctrl+c":
		return true, tea.Quit
	case "esc":
		// Cancel: no trace in the conversation.
		m.closePanel()
		return true, nil
	case "enter":
		if len(m.panel.Items) > 0 {
			return true, m.activatePanelItem()
		}
		m.closePanel()
		return true, nil
	case "tab":
		if len(items) > 0 && m.panel.Idx < len(items) {
			it := items[m.panel.Idx]
			m.closePanel()
			fill := it.Insert
			if fill == "" {
				fill = it.Action
			}
			if fill != "" {
				m.input.SetValue(fill)
				m.input.CursorEnd()
				return true, m.refreshCompletion()
			}
		}
		return true, nil
	case "backspace":
		if m.panel.Filterable && m.panel.Query != "" {
			r := []rune(m.panel.Query)
			m.panel.Query = string(r[:len(r)-1])
			m.panel.Idx = 0
		}
		return true, nil
	}
	if len(m.panel.Items) > 0 {
		if idx, ok := menuNav(m.panel.Idx, len(items), key, page); ok {
			m.panel.Idx = idx
			return true, nil
		}
		if key == "shift+tab" && len(items) > 0 {
			m.panel.Idx = (m.panel.Idx - 1 + len(items)) % len(items)
			return true, nil
		}
	} else {
		maxOff := max(len(m.panel.Lines)-page, 0)
		switch key {
		case "down", "j", "ctrl+n":
			m.panel.Offset = min(m.panel.Offset+1, maxOff)
			return true, nil
		case "up", "k", "ctrl+p":
			m.panel.Offset = max(m.panel.Offset-1, 0)
			return true, nil
		case "pgdown", "right", " ":
			m.panel.Offset = min(m.panel.Offset+page, maxOff)
			return true, nil
		case "pgup", "left":
			m.panel.Offset = max(m.panel.Offset-page, 0)
			return true, nil
		case "home", "g":
			m.panel.Offset = 0
			return true, nil
		case "end", "G":
			m.panel.Offset = maxOff
			return true, nil
		}
	}
	if m.panel.Filterable && len(msg.Runes) > 0 {
		m.panel.Query += string(msg.Runes)
		m.panel.Idx = 0
		return true, nil
	}
	// Swallow other keys so typing never leaks into the draft
	// behind an open panel.
	return true, nil
}

// handlePanelMouse: wheel moves selection/scrolls, click on an
// item activates it. Returns handled.
func (m *tuiModel) handlePanelMouse(msg tea.MouseMsg) (bool, tea.Cmd) {
	if !m.panel.Open {
		return false, nil
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown:
		if msg.Action != tea.MouseActionPress {
			return true, nil
		}
		dir := 1
		if msg.Button == tea.MouseButtonWheelUp {
			dir = -1
		}
		items := m.panelVisibleItems()
		if len(items) > 0 {
			m.panel.Idx = min(max(m.panel.Idx+dir, 0), len(items)-1)
		} else {
			maxOff := max(len(m.panel.Lines)-m.panelContentRows(), 0)
			m.panel.Offset = min(max(m.panel.Offset+dir, 0), maxOff)
		}
		return true, nil
	case tea.MouseButtonLeft:
		if msg.Action != tea.MouseActionPress {
			return true, nil
		}
		items := m.panelVisibleItems()
		contentStart := m.bodyTop() + 2
		if len(items) > 0 && msg.Y >= contentStart &&
			msg.Y < contentStart+m.panelContentRows() {
			// Map the clicked row through the visible window.
			contentRows := m.panelContentRows()
			start := 0
			if m.panel.Idx >= contentRows {
				start = m.panel.Idx - contentRows + 1
			}
			if start+contentRows > len(items) {
				start = max(len(items)-contentRows, 0)
			}
			idx := start + (msg.Y - contentStart)
			if idx >= 0 && idx < len(items) {
				m.panel.Idx = idx
				return true, m.activatePanelItem()
			}
		}
		return true, nil
	}
	return true, nil
}
