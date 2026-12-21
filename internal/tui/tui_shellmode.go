package tui

import "strings"

// Bash mode (Claude Code style): typing ! on an empty input
// switches the prompt glyph from > to ! and the input holds the
// shell command without the leading !. Esc or Backspace on an
// empty command exits back to normal chat mode. Enter executes
// locally and returns to normal mode with an empty input.

// setShellMode toggles bash mode and refreshes dependent UI
// (placeholder hint, completion menu).
func (m *tuiModel) setShellMode(on bool) {
	m.shellMode = on
	if on {
		// Slash/@ completion does not apply to shell commands.
		m.comp = completionState{}
		m.layout()
	}
	m.updatePlaceholder()
}

// promptGlyph is the input prompt: ! in bash mode (orange),
// > otherwise.
func (m *tuiModel) promptGlyph() string {
	if m.shellMode {
		return shellPromptStyle.Render("! ")
	}
	return promptStyle.Render("> ")
}

// syncShellFromValue converts a value that starts with ! (pasted
// text, history recall, editor draft) into bash mode, stripping
// the !. Returns true when it converted.
func (m *tuiModel) syncShellFromValue() bool {
	v := m.input.Value()
	if m.shellMode || len(m.multiLines) > 0 || !strings.HasPrefix(v, "!") {
		return false
	}
	m.input.SetValue(v[1:])
	m.input.CursorEnd()
	m.setShellMode(true)
	return true
}

// applyHistoryValue loads a history entry into the input,
// entering bash mode for !commands and leaving it otherwise.
func (m *tuiModel) applyHistoryValue(v string) {
	m.input.SetValue(v)
	m.input.CursorEnd()
	if !m.syncShellFromValue() && m.shellMode {
		m.setShellMode(false)
	}
}
