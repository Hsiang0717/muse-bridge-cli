package tui

// TUI keyboard focus dispatch chain. Keys flow strictly top-down from
// highest-priority modal overlays to the composer textinput:
//
//   1. Approval picker modal    (handleApprovalKey)
//   2. Command overlay panel    (handlePanelKey, tui_panel.go)
//   3. Shortcuts overlay (?)    (handleShortcutsKey)
//   4. Reverse history search   (handleHistSearchKey)
//   5. Interactive option bar   (handleOptionPromptKey)
//   6. Global compose shortcuts (handleGlobalComposeShortcut)
//   7. Completion menu (/, @)   (handleCompletionKey)
//   8. Composer & viewport keys (handleComposerKey)
//   9. Default textinput update + shell/completion sync

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/session"
)

const (
	enterConfirmDelay = 40 * time.Millisecond
	pasteBurstWindow  = 60 * time.Millisecond
)

func (m tuiModel) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if handled, cmd := m.handleApprovalKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handlePanelKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleShortcutsKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleHistSearchKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleOptionPromptKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handlePasteBurst(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handlePaste(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleGlobalComposeShortcut(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleCompletionKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleComposerKey(msg); handled {
		return m, cmd
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	// Pasted/typed leading ! converts to bash mode.
	m.syncShellFromValue()
	if c := m.refreshCompletion(); c != nil {
		return m, tea.Batch(cmd, c)
	}
	return m, cmd
}

func isPasteBurstFollowUp(msg tea.KeyMsg) bool {
	switch msg.Type {
	case tea.KeyRunes, tea.KeySpace, tea.KeyTab, tea.KeyEnter:
		return true
	}
	return false
}

func (m *tuiModel) cancelPendingEnter() {
	if !m.enterPending {
		return
	}
	m.enterPending = false
	m.enterSeq++
}

func (m *tuiModel) commitComposerNewline() {
	m.multiLines = append(m.multiLines, m.input.Value())
	m.input.Reset()
	m.comp = completionState{}
	m.layout()
	m.notice = fmt.Sprintf(i18n.T("多行輸入中（%d 行，Enter 送出）"), len(m.multiLines))
	m.noticeTicks = 6
}

// handlePasteBurst detects terminals (such as Herdr panes) that do not
// forward bracketed paste and instead emit pasted lines as rapid key
// events. While an Enter confirmation timer is pending or a burst window
// is active, follow-up input turns Enter into a newline in multiLines
// instead of submitting line by line.
func (m *tuiModel) handlePasteBurst(msg tea.KeyMsg) (bool, tea.Cmd) {
	now := time.Now()
	if m.enterPending {
		if msg.Type == tea.KeyEnter {
			m.cancelPendingEnter()
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
			m.commitComposerNewline()
			m.commitComposerNewline()
			return true, nil
		}
		if isPasteBurstFollowUp(msg) {
			m.cancelPendingEnter()
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
			m.commitComposerNewline()
			return false, nil
		}
		switch msg.String() {
		case "esc", "ctrl+c", "ctrl+g", "ctrl+r", "ctrl+p", "ctrl+j", "alt+enter", "shift+enter", "backspace":
			m.cancelPendingEnter()
		}
		return false, nil
	}
	if !m.pasteBurstUntil.IsZero() && now.Before(m.pasteBurstUntil) {
		if msg.Type == tea.KeyEnter {
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
			m.commitComposerNewline()
			return true, nil
		}
		if isPasteBurstFollowUp(msg) {
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
		}
	}
	return false, nil
}

// handlePaste keeps multi-line bracketed paste in the composer as
// multiLines instead of letting each newline act as Enter/submit.
func (m *tuiModel) handlePaste(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !msg.Paste {
		return false, nil
	}
	text := strings.ReplaceAll(string(msg.Runes), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if !strings.Contains(text, "\n") {
		return false, nil // single-line paste: normal textinput path
	}
	parts := strings.Split(text, "\n")
	parts[0] = m.input.Value() + parts[0]
	m.multiLines = append(m.multiLines, parts[:len(parts)-1]...)
	m.input.SetValue(parts[len(parts)-1])
	m.input.CursorEnd()
	m.comp = completionState{}
	m.syncShellFromValue()
	m.layout()
	m.notice = fmt.Sprintf(i18n.T("多行輸入中（%d 行，Enter 送出）"), len(m.multiLines))
	m.noticeTicks = 6
	return true, nil
}

func (m *tuiModel) handleApprovalKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.approvalActive() {
		return false, nil
	}
	a := m.pending[0]
	switch msg.String() {
	case "left", "up", "h", "k", "shift+tab":
		if n := len(a.Options); n > 0 {
			m.pickerIdx = (m.pickerIdx - 1 + n) % n
		}
		m.refresh()
		return true, nil
	case "right", "down", "l", "j", "tab":
		if n := len(a.Options); n > 0 {
			m.pickerIdx = (m.pickerIdx + 1) % n
		}
		m.refresh()
		return true, nil
	case "home":
		m.pickerIdx = 0
		m.refresh()
		return true, nil
	case "end":
		if n := len(a.Options); n > 0 {
			m.pickerIdx = n - 1
		}
		m.refresh()
		return true, nil
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		if i := int(msg.String()[0] - '1'); i < len(a.Options) {
			m.pickerIdx = i
		}
		m.refresh()
		return true, nil
	case "pgup", "pgdown":
		m.pickerDetail = !m.pickerDetail
		m.refresh()
		return true, nil
	case "esc":
		if m.pickerDetail {
			m.pickerDetail = false // back one level first
		} else {
			m.pickerOpen = false // close only, does NOT decide
		}
		m.refresh()
		return true, nil
	case "enter":
		if m.deciding || len(a.Options) == 0 {
			return true, nil
		}
		opt := a.Options[m.pickerIdx]
		m.deciding = true
		m.pickerOpen = false
		sender := m.sender
		return true, func() tea.Msg {
			err := sender.Decide(a, opt)
			return approvalDecidedMsg{label: opt.Label, err: err}
		}
	case "ctrl+c":
		return true, tea.Quit
	}
	return true, nil
}

func (m *tuiModel) handleShortcutsKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.showShortcuts {
		return false, nil
	}
	maxOff := max(len(shortcutLines())-max(m.view.Height, 1), 0)
	switch msg.String() {
	case "esc", "?", "q":
		m.showShortcuts = false
		m.shortcutsOffset = 0
		m.layout()
		m.refresh()
	case "down", "j":
		m.shortcutsOffset = min(m.shortcutsOffset+1, maxOff)
	case "up", "k":
		m.shortcutsOffset = max(m.shortcutsOffset-1, 0)
	case "pgdown", "right", " ":
		m.shortcutsOffset = min(m.shortcutsOffset+max(m.view.Height, 1), maxOff)
	case "pgup", "left":
		m.shortcutsOffset = max(m.shortcutsOffset-max(m.view.Height, 1), 0)
	case "home", "g":
		m.shortcutsOffset = 0
	case "end", "G":
		m.shortcutsOffset = maxOff
	case "ctrl+c":
		return true, tea.Quit
	}
	return true, nil
}

func (m *tuiModel) handleHistSearchKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.histSearch {
		return false, nil
	}
	switch msg.String() {
	case "esc", "ctrl+c":
		m.histSearch = false
		m.applyHistoryValue(m.histSaved)
		return true, m.refreshCompletion()
	case "enter":
		m.histSearch = false
		if m.histMatch >= 0 {
			m.applyHistoryValue(m.history[m.histMatch])
		}
		return true, m.refreshCompletion()
	case "ctrl+r", "up", "ctrl+p":
		m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, -1)
		return true, nil
	case "down", "ctrl+n":
		m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, 1)
		return true, nil
	case "pgup":
		m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, -5)
		return true, nil
	case "pgdown":
		m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, 5)
		return true, nil
	case "home":
		m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, -len(m.history))
		return true, nil
	case "end":
		m.histMatch = historyStep(m.history, m.histQuery, m.histMatch, len(m.history))
		return true, nil
	case "tab":
		m.histSearch = false
		if m.histMatch >= 0 {
			m.applyHistoryValue(m.history[m.histMatch])
		}
		return true, m.refreshCompletion()
	case "backspace":
		if r := []rune(m.histQuery); len(r) > 0 {
			m.histQuery = string(r[:len(r)-1])
		}
		m.histMatch = searchHistory(m.history, m.histQuery, len(m.history)-1)
		return true, nil
	default:
		if len(msg.Runes) > 0 {
			m.histQuery += string(msg.Runes)
			m.histMatch = searchHistory(m.history, m.histQuery, len(m.history)-1)
		}
		return true, nil
	}
}

// handleOptionPromptKey handles App option buttons pinned above input.
// Navigation and Enter/Esc only claim keys that cannot be typing. A
// non-empty draft keeps Enter/↑↓ for compose/history, and an open
// completion menu keeps its keys; typing a reply is never blocked.
func (m *tuiModel) handleOptionPromptKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if m.activeOptions == nil || m.comp.Open || m.shellMode {
		return false, nil
	}
	emptyDraft := strings.TrimSpace(m.input.Value()) == "" && len(m.multiLines) == 0
	switch msg.String() {
	case "ctrl+p", "ctrl+n":
		if m.moveActiveOption(msg.String()) {
			return true, nil
		}
	case "up", "down":
		if emptyDraft && m.moveActiveOption(msg.String()) {
			return true, nil
		}
	case "enter":
		if emptyDraft {
			return true, m.sendActiveOption()
		}
	case "esc":
		if emptyDraft && !m.busy && !m.sel.active {
			m.dismissActiveOptions()
			return true, nil
		}
	}
	return false, nil
}

func (m *tuiModel) handleGlobalComposeShortcut(msg tea.KeyMsg) (bool, tea.Cmd) {
	switch msg.String() {
	case "ctrl+r":
		m.histSearch = true
		m.histSaved = m.input.Value()
		m.histQuery = ""
		m.histMatch = searchHistory(m.history, "", len(m.history)-1)
		m.comp = completionState{}
		m.layout()
		return true, nil
	case "ctrl+g":
		draft := strings.Join(append(append([]string{}, m.multiLines...), m.input.Value()), "\n")
		return true, openEditorCmd(draft)
	case "ctrl+b":
		m.toggleSidebar()
		return true, nil
	case "ctrl+p":
		if m.comp.Open {
			return false, nil // menu navigation below handles Ctrl+P = up
		}
		// Command palette: slash menu over all commands.
		m.setShellMode(false)
		m.input.SetValue("/")
		m.input.CursorEnd()
		return true, m.refreshCompletion()
	case "ctrl+j", "alt+enter", "shift+enter":
		// Multiline compose: commit current line, keep typing.
		m.commitComposerNewline()
		return true, nil
	}
	return false, nil
}

// handleCompletionKey handles slash/@/submenu navigation. Unified keys
// (tui_menu.go): ↑↓/Ctrl+P/N wrap, PgUp/PgDn page, Home/End ends,
// → enter submenu, ←/Shift+Tab/Esc back one level before closing.
func (m *tuiModel) handleCompletionKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	if !m.comp.Open {
		return false, nil
	}
	key := msg.String()
	if idx, ok := menuNav(m.comp.Idx, len(m.comp.Items), key, m.compVisibleCount()); ok {
		m.comp.Idx = idx
		return true, nil
	}
	switch key {
	case "shift+tab":
		if m.comp.Kind == compArg {
			return true, m.backToParentMenu()
		}
		if n := len(m.comp.Items); n > 0 {
			m.comp.Idx = (m.comp.Idx - 1 + n) % n
		}
		return true, nil
	case "tab":
		m.applySelectedCompletion()
		return true, m.refreshCompletion()
	case "right":
		// Enter the selected submenu / folder.
		if m.comp.Kind == compFile {
			m.applySelectedCompletion()
			return true, m.refreshCompletion()
		}
		if m.comp.Kind == compSlash && len(m.comp.Items) > 0 {
			name := strings.Fields(strings.TrimPrefix(m.comp.Items[m.comp.Idx].Insert, "/"))
			if len(name) > 0 && hasSubmenu(name[0]) {
				m.applySelectedCompletion()
				// /skills inserts "/skills" (no trailing space needed
				// for bare list); add one so its submenu opens.
				if !strings.HasSuffix(m.input.Value(), " ") {
					m.input.SetValue(m.input.Value() + " ")
					m.input.CursorEnd()
				}
				return true, m.refreshCompletion()
			}
		}
		return false, nil // fall through: cursor moves right
	case "left":
		if m.comp.Kind == compArg {
			return true, m.backToParentMenu()
		}
		if m.comp.Kind == compFile && strings.Contains(m.comp.Query, "/") {
			// Back up one folder level in the @ query.
			q := strings.TrimSuffix(m.comp.Query, "/")
			if i := strings.LastIndex(q, "/"); i >= 0 {
				q = q[:i+1]
			} else {
				q = ""
			}
			runes := []rune(m.input.Value())
			value := string(runes[:m.comp.Start]) + "@" + q + string(runes[m.comp.End:])
			m.input.SetValue(value)
			m.input.SetCursor(m.comp.Start + 1 + len([]rune(q)))
			return true, m.refreshCompletion()
		}
		return false, nil // fall through: cursor moves left
	case "esc":
		if m.comp.Kind == compArg {
			return true, m.backToParentMenu()
		}
		m.compDismissed = m.input.Value()
		m.comp = completionState{}
		m.layout()
		return true, nil
	case "enter":
		if m.comp.Kind == compArg {
			return true, m.activateSelectedCompletion()
		}
		if m.comp.Kind == compSlash && !m.isExactNoArgSlash(strings.TrimSpace(m.input.Value())) {
			m.applySelectedCompletion()
			return true, m.refreshCompletion()
		}
		if m.comp.Kind == compFile {
			m.applySelectedCompletion()
			return true, m.refreshCompletion()
		}
		return false, nil // fall through to normal Enter handling
	}
	return false, nil
}

// isExactNoArgSlash reports whether value is an exact slash command that
// should execute immediately on Enter rather than completing first.
func (m *tuiModel) isExactNoArgSlash(value string) bool {
	for _, c := range slashCommands {
		if value == "/"+c.Name && c.Name != "attach" &&
			c.Name != "search" && c.Name != "skill" {
			return true
		}
	}
	for _, cc := range loadCustomCommands(config.CurrentProject()) {
		if value == "/"+cc.Name {
			return true
		}
	}
	// Bare /<skill-name> executes the skill.
	m.ensureSkills()
	if sk, ok := session.FindSkill(m.skills, strings.TrimPrefix(value, "/")); ok &&
		value == "/"+sk.Name && !builtinSlashNames()[sk.Name] {
		return true
	}
	return false
}

func (m *tuiModel) handleComposerKey(msg tea.KeyMsg) (bool, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		// With a selection, Ctrl+C copies (terminal convention);
		// without one it quits as before.
		if m.sel.active && m.copySelection() {
			return true, nil
		}
		return true, tea.Quit
	case "ctrl+shift+c":
		m.copySelection()
		return true, nil
	case "shift+up", "shift+down", "shift+left", "shift+right":
		m.extendSelectionKeyboard(msg.String())
		return true, nil
	case "f2":
		if len(m.pending) > 0 {
			m.pickerOpen = true
			m.comp = completionState{}
			m.layout()
			m.refresh()
		}
		return true, nil
	case "!":
		// Bash mode: ! on an empty input switches the prompt glyph to !;
		// the ! itself is not part of the command.
		if !m.shellMode && m.input.Value() == "" && len(m.multiLines) == 0 {
			m.setShellMode(true)
			return true, nil
		}
	case "backspace":
		// Backspace on an empty bash command exits bash mode (deleting
		// the !), back to the > prompt.
		if m.shellMode && m.input.Value() == "" && len(m.multiLines) == 0 {
			m.setShellMode(false)
			return true, nil
		}
	case "?":
		if !m.shellMode && strings.TrimSpace(m.input.Value()) == "" {
			m.showShortcuts = true
			m.comp = completionState{}
			m.layout()
			return true, nil
		}
	case "pgup":
		m.view.HalfViewUp()
		m.syncFollowState()
		return true, nil
	case "pgdown":
		m.view.HalfViewDown()
		m.syncFollowState()
		return true, nil
	case "ctrl+home":
		m.gotoTop()
		return true, nil
	case "ctrl+end":
		m.gotoBottom()
		return true, nil
	case "home":
		if strings.TrimSpace(m.input.Value()) == "" {
			m.gotoTop()
			return true, nil
		}
	case "end":
		if m.newBelow || !m.view.AtBottom() ||
			strings.TrimSpace(m.input.Value()) == "" {
			m.gotoBottom()
			return true, nil
		}
	case "esc":
		return true, m.handleComposerEsc()
	case "up":
		if len(m.history) > 0 && m.histIdx > 0 {
			m.histIdx--
			m.applyHistoryValue(m.history[m.histIdx])
			return true, m.refreshCompletion()
		}
		return true, nil
	case "down":
		if m.histIdx < len(m.history) {
			m.histIdx++
			if m.histIdx == len(m.history) {
				m.input.Reset()
				m.setShellMode(false)
			} else {
				m.applyHistoryValue(m.history[m.histIdx])
			}
			return true, m.refreshCompletion()
		}
		return true, nil
	case "enter":
		return true, m.scheduleOrSubmitEnter()
	}
	return false, nil
}

func (m *tuiModel) handleComposerEsc() tea.Cmd {
	if m.sel.active {
		m.clearSelection()
		return nil
	}
	if m.shellMode {
		// Esc exits bash mode; the typed command stays as a normal chat draft.
		m.setShellMode(false)
		return nil
	}
	if m.busy {
		return m.interruptActiveTurn()
	}
	if strings.TrimSpace(m.input.Value()) == "" && len(m.multiLines) == 0 && len(m.queue) > 0 {
		// Retract newest queued message back to composer.
		parts := strings.Split(m.queue[len(m.queue)-1], "\n")
		m.multiLines = parts[:len(parts)-1]
		m.input.SetValue(parts[len(parts)-1])
		m.queue = m.queue[:len(m.queue)-1]
		m.input.CursorEnd()
		m.refresh()
		return m.refreshCompletion()
	}
	m.input.Reset()
	m.multiLines = nil
	m.compDismissed = ""
	m.comp = completionState{}
	m.layout()
	return nil
}

func (m *tuiModel) interruptActiveTurn() tea.Cmd {
	// Interrupt display of this generation and send chat.cancel to stop the
	// cloud turn as well. If the server reply still finishes before cancel
	// takes effect, sync will surface it in history without duplicating it.
	m.cancelledGen = m.gen
	m.busy = false
	m.remoteActivity = ""
	m.remoteActivityAt = time.Time{}
	m.resetScrollToBottom()
	if m.stream != "" {
		start := len(m.lines)
		m.lines = append(m.lines, museStyle.Render("Muse"), m.stream,
			toolStyle.Render(i18n.T("（已中斷顯示；回覆完成後會取代這段）")), "")
		m.pendingPartial = &partialBlock{
			start: start, count: 4,
			norm: session.NormalizeForDedupe(m.stream),
		}
	} else {
		m.lines = append(m.lines, toolStyle.Render(i18n.T("（已中斷等待回覆）")), "")
	}
	m.stream, m.tools = "", nil
	m.updatePlaceholder()
	m.refresh()
	return cancelChatCmd(m.sender, m.sess.ID)
}

// shouldSubmitImmediately bypasses the paste-burst confirmation delay for
// exact no-arg slash commands when composing a single-line chat command.
func (m *tuiModel) shouldSubmitImmediately() bool {
	return !m.shellMode && len(m.multiLines) == 0 &&
		m.isExactNoArgSlash(strings.TrimSpace(m.input.Value()))
}

func (m *tuiModel) scheduleOrSubmitEnter() tea.Cmd {
	if m.shouldSubmitImmediately() {
		return m.handleSubmitEnter()
	}
	text := strings.TrimSpace(strings.Join(
		append(append([]string{}, m.multiLines...), m.input.Value()), "\n"))
	if text == "" && len(m.pendingAttachments) == 0 {
		return nil
	}
	m.enterPending = true
	m.enterSeq++
	seq := m.enterSeq
	return tea.Tick(enterConfirmDelay, func(time.Time) tea.Msg {
		return enterConfirmMsg{seq: seq}
	})
}

func (m *tuiModel) handleSubmitEnter() tea.Cmd {
	text := strings.TrimSpace(strings.Join(
		append(append([]string{}, m.multiLines...), m.input.Value()), "\n"))
	if text == "" && len(m.pendingAttachments) == 0 {
		return nil
	}
	m.input.Reset()
	m.multiLines = nil
	m.comp = completionState{}
	m.compDismissed = ""
	m.layout()
	if m.shellMode {
		// Execute locally, then back to normal mode with an empty input.
		// History keeps the ! prefix so recall re-enters bash mode.
		m.setShellMode(false)
		m.history = append(m.history, "!"+text)
		m.histIdx = len(m.history)
		return shellCmd(text, config.CurrentProject())
	}
	m.history = append(m.history, text)
	m.histIdx = len(m.history)
	if strings.HasPrefix(text, "/") && !strings.Contains(text, "\n") {
		return m.slash(text)
	}
	if strings.HasPrefix(text, "!") && !strings.Contains(text, "\n") {
		return shellCmd(strings.TrimSpace(text[1:]), config.CurrentProject())
	}
	if m.busy {
		// Queue like mainstream CLIs: sends automatically when the
		// current reply finishes. Queueing a real message answers any
		// pending option prompt.
		m.expireActiveOptions()
		m.queue = append(m.queue, text)
		m.lines = append(m.lines, toolStyle.Render(
			fmt.Sprintf(i18n.T("（已排入佇列 #%d）%s"), len(m.queue), session.FirstLine(text))))
		m.refresh()
		return nil
	}
	return m.submitText(text)
}
