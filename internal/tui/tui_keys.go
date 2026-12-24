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

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/session"
)

const (
	enterConfirmDelay = 40 * time.Millisecond
	pasteBurstWindow  = 60 * time.Millisecond
)

func (m tuiModel) handleKeyMsg(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if handled, cmd := m.handleApprovalKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleLocalApprovalKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleApprovalEditorKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleJobManagerKey(msg); handled {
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
	if handled, cmd := m.handleGlobalComposeShortcut(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleCompletionKey(msg); handled {
		return m, cmd
	}
	if handled, cmd := m.handleComposerKey(msg); handled {
		return m, cmd
	}
	text := msg.Text
	if text == "" && msg.Code == tea.KeySpace && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
		text = " "
	}
	if text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
		m.composer.Insert(text)
		// Pasted/typed leading ! converts to bash mode.
		m.syncShellFromValue()
		m.layout()
		if c := m.refreshCompletion(); c != nil {
			return m, c
		}
	}
	return m, nil
}

func isPasteBurstFollowUp(msg tea.KeyPressMsg) bool {
	if msg.Text != "" {
		return true
	}
	switch msg.Code {
	case tea.KeySpace, tea.KeyTab, tea.KeyEnter:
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
	m.composer.InsertNewline()
	m.comp = completionState{}
	m.layout()
	m.enqueueNotice(fmt.Sprintf(i18n.T("多行輸入中（%d 行，Enter 送出）"), m.composer.LineCount()), 6)
}

func (m *tuiModel) foldActivePasteBurst() {
	if !m.pasteBurstActive {
		return
	}
	m.pasteBurstActive = false
	if folded, ch := m.composer.FoldRange(m.pasteBurstStart, m.composer.Cursor()); folded {
		if ch.lines >= pasteFoldLines {
			m.enqueueNotice(i18n.Tf("已摺疊貼上內容（%d 行，Ctrl+O 展開）", ch.lines), 6)
		} else {
			m.enqueueNotice(i18n.Tf("已摺疊貼上內容（%d 字，Ctrl+O 展開）", ch.runes), 6)
		}
		m.layout()
	}
}

// handlePasteBurst detects terminals (such as Herdr panes) that do not
// forward bracketed paste and instead emit pasted lines as rapid key
// events. While an Enter confirmation timer is pending or a burst window
// is active, follow-up input turns Enter into a newline in composerBuffer
// instead of submitting line by line.
func (m *tuiModel) handlePasteBurst(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	now := time.Now()
	if m.enterPending {
		if msg.Code == tea.KeyEnter {
			if !m.pasteBurstActive {
				m.pasteBurstActive = true
				m.pasteBurstStart = 0
			}
			m.cancelPendingEnter()
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
			m.commitComposerNewline()
			m.commitComposerNewline()
			return true, nil
		}
		if isPasteBurstFollowUp(msg) {
			if !m.pasteBurstActive {
				m.pasteBurstActive = true
				m.pasteBurstStart = 0
			}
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
		if msg.Code == tea.KeyEnter {
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
			m.commitComposerNewline()
			return true, nil
		}
		if isPasteBurstFollowUp(msg) {
			m.pasteBurstUntil = now.Add(pasteBurstWindow)
		}
		return false, nil
	}
	if m.pasteBurstActive {
		m.foldActivePasteBurst()
	}
	return false, nil
}

// handlePaste inserts bracketed paste directly into composerBuffer, folding
// large pastes (>= 8 lines or >= 800 runes) into atomic placeholder chips.
func (m *tuiModel) handlePaste(msg tea.PasteMsg) (bool, tea.Cmd) {
	folded, ch := m.composer.InsertPaste(msg.Content)
	m.comp = completionState{}
	m.syncShellFromValue()
	m.layout()
	if folded {
		if ch.lines >= pasteFoldLines {
			m.enqueueNotice(i18n.Tf("已摺疊貼上內容（%d 行，Ctrl+O 展開）", ch.lines), 6)
		} else {
			m.enqueueNotice(i18n.Tf("已摺疊貼上內容（%d 字，Ctrl+O 展開）", ch.runes), 6)
		}
	} else if m.composer.LineCount() > 1 {
		m.enqueueNotice(fmt.Sprintf(i18n.T("多行輸入中（%d 行，Enter 送出）"), m.composer.LineCount()), 6)
	}
	return true, m.refreshCompletion()
}

func (m *tuiModel) handleApprovalKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if !m.approvalActive() {
		return false, nil
	}
	selIdx := m.selectedOfficialPendingIndex()
	if selIdx < 0 {
		return true, nil
	}
	key := msg.String()
	switch key {
	case "shift+up":
		m.scrollLines(-3)
		return true, nil
	case "shift+down":
		m.scrollLines(3)
		return true, nil
	}
	// Multi-pending switcher (harmonized with F3 local approval modal).
	if len(m.pending) > 1 {
		switch key {
		case "[", "pgup":
			m.selectApprovalByOffset(-1)
			m.layout()
			m.refresh()
			return true, nil
		case "]", "pgdown":
			m.selectApprovalByOffset(1)
			m.layout()
			m.refresh()
			return true, nil
		}
	}
	a := m.pending[selIdx]
	m.pickerSelectedID = a.ID
	switch key {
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
		if i := int(key[0] - '1'); i < len(a.Options) {
			m.pickerIdx = i
		}
		m.refresh()
		return true, nil
	case "i", "I", "d", "D":
		m.pickerDetail = !m.pickerDetail
		m.layout()
		m.refresh()
		return true, nil
	case "esc":
		if m.pickerDetail {
			m.pickerDetail = false // back one level first
		} else {
			m.pickerOpen = false // close only, does NOT decide
		}
		m.layout()
		m.refresh()
		return true, nil
	case "enter":
		if m.deciding || len(a.Options) == 0 {
			return true, nil
		}
		if time.Since(m.pickerOpenedAt) < approvalEnterDebounce {
			return true, nil
		}
		opt := a.Options[m.pickerIdx]
		m.deciding = true
		m.pickerOpen = len(m.pending) > 1
		m.pickerDetail = false
		m.layout()
		m.refresh()
		sender := m.sender
		return true, func() tea.Msg {
			err := sender.Decide(a, opt)
			return approvalDecidedMsg{id: a.ID, label: opt.Label, err: err}
		}
	case "ctrl+c":
		return true, tea.Quit
	}
	return true, nil
}

func (m *tuiModel) handleShortcutsKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if !m.showShortcuts {
		return false, nil
	}
	kb := m.effectiveKeybindings()
	key := msg.String()
	maxOff := max(len(shortcutLinesFor(kb))-max(m.view.Height(), 1), 0)
	if key == "esc" || key == "?" || key == "q" || kb.matches("help_shortcuts", key) {
		m.showShortcuts = false
		m.shortcutsOffset = 0
		m.layout()
		m.refresh()
		return true, nil
	}
	switch key {
	case "down", "j":
		m.shortcutsOffset = min(m.shortcutsOffset+1, maxOff)
	case "up", "k":
		m.shortcutsOffset = max(m.shortcutsOffset-1, 0)
	case "pgdown", "right", " ", "space":
		m.shortcutsOffset = min(m.shortcutsOffset+max(m.view.Height(), 1), maxOff)
	case "pgup", "left":
		m.shortcutsOffset = max(m.shortcutsOffset-max(m.view.Height(), 1), 0)
	case "home", "g":
		m.shortcutsOffset = 0
	case "end", "G":
		m.shortcutsOffset = maxOff
	case "ctrl+c":
		return true, tea.Quit
	}
	return true, nil
}

func (m *tuiModel) handleHistSearchKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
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
		if msg.Text != "" {
			m.histQuery += msg.Text
			m.histMatch = searchHistory(m.history, m.histQuery, len(m.history)-1)
		}
		return true, nil
	}
}

// handleOptionPromptKey handles App option buttons pinned above input.
// Navigation and Enter/Esc only claim keys that cannot be typing. A
// non-empty draft keeps Enter/↑↓ for compose/history, and an open
// completion menu keeps its keys; typing a reply is never blocked.
func (m *tuiModel) handleOptionPromptKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if m.activeOptions == nil || m.comp.Open || m.shellMode {
		return false, nil
	}
	emptyDraft := m.composer.IsEmpty()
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

func (m *tuiModel) handleGlobalComposeShortcut(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch m.effectiveKeybindings().actionFor(msg.String()) {
	case "history_search":
		m.histSearch = true
		m.histSaved = m.expandedDraft()
		m.histQuery = ""
		m.histMatch = searchHistory(m.history, "", len(m.history)-1)
		m.comp = completionState{}
		m.layout()
		return true, nil
	case "external_editor":
		return true, openEditorCmd(m.expandedDraft())
	case "expand_paste":
		if ok, ch := m.composer.ExpandNearest(); ok {
			m.enqueueNotice(i18n.Tf("已展開貼上區塊 #%d", ch.id), 6)
			m.layout()
			return true, m.refreshCompletion()
		}
		return true, nil
	case "draft_stash":
		draft := m.expandedDraft()
		if m.composer.HasVisibleContent() {
			prev, prevShell := m.stashedDraft, m.stashedShell
			m.stashedDraft = draft
			m.stashedShell = m.shellMode
			if prev != "" {
				m.composer.SetValue(prev)
				m.setShellMode(prevShell)
				m.comp = completionState{}
				m.compDismissed = ""
				m.setNotice(i18n.T("已交換暫存草稿"))
			} else {
				m.composer.Reset()
				m.setShellMode(false)
				m.comp = completionState{}
				m.compDismissed = ""
				m.setNotice(i18n.T("已暫存草稿（Ctrl+S 或送出後還原）"))
			}
			m.layout()
			return true, m.refreshCompletion()
		}
		if m.stashedDraft != "" {
			return true, m.restoreStashIfAny()
		}
		return true, nil
	case "sidebar_toggle":
		m.toggleSidebar()
		return true, nil
	case "command_palette":
		if m.comp.Open {
			return false, nil // menu navigation below handles Ctrl+P = up
		}
		// Command palette: slash menu over all commands.
		m.setShellMode(false)
		m.composer.SetValue("/")
		m.layout()
		return true, m.refreshCompletion()
	case "newline":
		// Multiline compose: commit current line, keep typing.
		m.commitComposerNewline()
		return true, nil
	}
	return false, nil
}

// handleCompletionKey handles slash/@/submenu navigation. Unified keys
// (tui_menu.go): ↑↓/Ctrl+P/N wrap, PgUp/PgDn page, Home/End ends,
// → enter submenu, ←/Shift+Tab/Esc back one level before closing.
func (m *tuiModel) handleCompletionKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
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
		if m.comp.Kind == compArg && len(m.comp.Items) > 0 && m.comp.Items[m.comp.Idx].Action == "" {
			m.applySelectedCompletion()
			return true, m.refreshCompletion()
		}
		if m.comp.Kind == compSlash && len(m.comp.Items) > 0 {
			name := strings.Fields(strings.TrimPrefix(m.comp.Items[m.comp.Idx].Insert, "/"))
			if len(name) > 0 && hasSubmenu(name[0]) {
				m.applySelectedCompletion()
				// /skills inserts "/skills" (no trailing space needed
				// for bare list); add one so its submenu opens.
				if !strings.HasSuffix(m.composer.DisplayText(), " ") {
					m.composer.Insert(" ")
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
			m.composer.ReplaceLineRuneSpan(m.comp.Start, m.comp.End, "@"+q)
			return true, m.refreshCompletion()
		}
		return false, nil // fall through: cursor moves left
	case "esc":
		if m.comp.Kind == compArg {
			return true, m.backToParentMenu()
		}
		_, lineText, _, _ := m.composer.CurrentLineCompletionCtx()
		m.compDismissed = lineText
		m.comp = completionState{}
		m.layout()
		return true, nil
	case "enter":
		if m.comp.Kind == compArg {
			return true, m.activateSelectedCompletion()
		}
		if m.comp.Kind == compSlash && !m.isExactNoArgSlash(strings.TrimSpace(m.composer.DisplayText())) {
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
		if value == "/"+c.Name && c.Name != "search" {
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

func (m *tuiModel) handleComposerKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch m.effectiveKeybindings().actionFor(msg.String()) {
	case "help_shortcuts":
		m.showShortcuts = true
		m.comp = completionState{}
		m.layout()
		return true, nil
	case "approval_cloud":
		if len(m.pending) > 0 {
			if idx := m.selectedOfficialPendingIndex(); idx >= 0 {
				m.pickerSelectedID = m.pending[idx].ID
			}
			m.pickerOpen = true
			m.pickerOpenedAt = time.Now()
			m.comp = completionState{}
			m.layout()
			m.refresh()
		}
		return true, nil
	case "approval_local":
		if len(m.localPending) > 0 || m.localPolicyStatus == "hash_mismatch" || m.localPolicyStatus == "corrupt" {
			m.openLocalApprovalModal()
			return true, fetchLocalApprovalsCmd()
		}
		return true, m.openApprovalsStatusPanel()
	case "jobs_manager":
		m.openJobManager()
		return true, jobsCmd()
	}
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
	case "!":
		// Bash mode: ! on an empty input switches the prompt glyph to !;
		// the ! itself is not part of the command.
		if !m.shellMode && m.composer.IsEmpty() {
			m.setShellMode(true)
			return true, nil
		}
	case "backspace":
		// Backspace on an empty bash command exits bash mode (deleting
		// the !), back to the > prompt.
		if m.shellMode && m.composer.IsEmpty() {
			m.setShellMode(false)
			return true, nil
		}
		m.composer.Backspace()
		m.layout()
		return true, m.refreshCompletion()
	case "delete":
		m.composer.Delete()
		m.layout()
		return true, m.refreshCompletion()
	case "left":
		m.composer.MoveLeft()
		return true, m.refreshCompletion()
	case "right":
		m.composer.MoveRight()
		return true, m.refreshCompletion()
	case "alt+b", "ctrl+left":
		m.composer.MoveWordLeft()
		return true, m.refreshCompletion()
	case "alt+f", "ctrl+right":
		m.composer.MoveWordRight()
		return true, m.refreshCompletion()
	case "ctrl+a":
		m.composer.MoveLineHome()
		return true, m.refreshCompletion()
	case "ctrl+e":
		m.composer.MoveLineEnd()
		return true, m.refreshCompletion()
	case "ctrl+u":
		m.composer.DeleteToLineStart()
		m.layout()
		return true, m.refreshCompletion()
	case "ctrl+k":
		m.composer.DeleteToLineEnd()
		m.layout()
		return true, m.refreshCompletion()
	case "ctrl+w":
		m.composer.DeleteWordLeft()
		m.layout()
		return true, m.refreshCompletion()
	case "?":
		if !m.shellMode && !m.composer.HasVisibleContent() {
			m.showShortcuts = true
			m.comp = completionState{}
			m.layout()
			return true, nil
		}
	case "pgup":
		m.view.HalfPageUp()
		m.syncFollowState()
		return true, nil
	case "pgdown":
		m.view.HalfPageDown()
		m.syncFollowState()
		return true, nil
	case "ctrl+home":
		m.gotoTop()
		return true, nil
	case "ctrl+end":
		m.gotoBottom()
		return true, nil
	case "home":
		if !m.composer.HasVisibleContent() {
			m.gotoTop()
			return true, nil
		}
		m.composer.MoveLineHome()
		return true, m.refreshCompletion()
	case "end":
		if m.newBelow || !m.view.AtBottom() || !m.composer.HasVisibleContent() {
			m.gotoBottom()
			return true, nil
		}
		m.composer.MoveLineEnd()
		return true, m.refreshCompletion()
	case "esc":
		return true, m.handleComposerEsc()
	case "up":
		if m.composer.MoveUp(m.composerInputWidth()) {
			return true, m.refreshCompletion()
		}
		if len(m.history) > 0 && m.histIdx > 0 {
			m.histIdx--
			m.applyHistoryValue(m.history[m.histIdx])
			m.layout()
			return true, m.refreshCompletion()
		}
		return true, nil
	case "down":
		if m.composer.MoveDown(m.composerInputWidth()) {
			return true, m.refreshCompletion()
		}
		if m.histIdx < len(m.history) {
			m.histIdx++
			if m.histIdx == len(m.history) {
				m.composer.Reset()
				m.setShellMode(false)
			} else {
				m.applyHistoryValue(m.history[m.histIdx])
			}
			m.layout()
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
	if !m.composer.HasVisibleContent() && len(m.queue) > 0 {
		// Retract newest queued message back to composer.
		m.composer.SetValue(m.queue[len(m.queue)-1])
		m.queue = m.queue[:len(m.queue)-1]
		m.layout()
		m.refresh()
		return m.refreshCompletion()
	}
	m.composer.Reset()
	m.pasteBurstActive = false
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
		m.lines = append(m.lines, renderMuseHeader(false), m.stream,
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
	return !m.shellMode && !m.composer.HasNewline() && !m.composer.HasPaste() &&
		m.isExactNoArgSlash(strings.TrimSpace(m.expandedDraft()))
}

func (m *tuiModel) scheduleOrSubmitEnter() tea.Cmd {
	if m.shouldSubmitImmediately() {
		return m.handleSubmitEnter()
	}
	text := strings.TrimSpace(m.expandedDraft())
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

func (m *tuiModel) restoreStashIfAny() tea.Cmd {
	if m.stashedDraft == "" {
		return nil
	}
	m.composer.SetValue(m.stashedDraft)
	m.setShellMode(m.stashedShell)
	m.stashedDraft = ""
	m.stashedShell = false
	m.setNotice(i18n.T("已還原暫存草稿"))
	m.layout()
	return m.refreshCompletion()
}

func (m *tuiModel) handleSubmitEnter() tea.Cmd {
	m.foldActivePasteBurst()
	text := strings.TrimSpace(m.expandedDraft())
	if text == "" && len(m.pendingAttachments) == 0 {
		return nil
	}
	wasShell := m.shellMode
	m.composer.Reset()
	m.comp = completionState{}
	m.compDismissed = ""
	if wasShell {
		// Execute locally, then back to normal mode with an empty input.
		// History keeps the ! prefix so recall re-enters bash mode.
		m.setShellMode(false)
	}
	m.layout()
	var cmd tea.Cmd
	if wasShell {
		m.history = append(m.history, "!"+text)
		m.histIdx = len(m.history)
		cmd = shellCmd(text, config.CurrentProject())
	} else {
		m.history = append(m.history, text)
		m.histIdx = len(m.history)
		switch {
		case strings.HasPrefix(text, "/") && !strings.Contains(text, "\n"):
			cmd = m.slash(text)
		case strings.HasPrefix(text, "!") && !strings.Contains(text, "\n"):
			cmd = shellCmd(strings.TrimSpace(text[1:]), config.CurrentProject())
		case m.busy:
			// Queue like mainstream CLIs: sends automatically when the
			// current reply finishes. Queueing a real message answers any
			// pending option prompt.
			m.expireActiveOptions()
			m.queue = append(m.queue, text)
			m.layout()
			m.refresh()
		default:
			cmd = m.submitText(text)
		}
	}
	if !m.restartRequested && !m.shutdownRequested && m.composer.IsEmpty() {
		if rc := m.restoreStashIfAny(); rc != nil {
			if cmd == nil {
				return rc
			}
			return tea.Batch(cmd, rc)
		}
	}
	return cmd
}
