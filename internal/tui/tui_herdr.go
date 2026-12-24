package tui

import (
	tea "charm.land/bubbletea/v2"

	"muse/internal/session"
)

// desiredTUIHerdrState maps TUI state to a Herdr status. prev is the
// last reported state: after working/blocked finishes we report
// done (and keep it, like other agents) until the next turn.
func desiredTUIHerdrState(m tuiModel) (string, string) {
	switch {
	case len(m.pending) > 0 || len(m.localPending) > 0:
		return "blocked", "permission"
	case m.busy:
		return "working", ""
	case m.herdrErr:
		return "error", ""
	case m.herdrState == "working" || m.herdrState == "blocked" || m.herdrState == "done":
		return "done", ""
	default:
		return "idle", ""
	}
}

// Update wraps the TUI update loop (update in tui.go) and reports
// Herdr status transitions after every message.
func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := m.update(msg)
	if tm, ok := model.(tuiModel); ok {
		state, kind := desiredTUIHerdrState(tm)
		if state != tm.herdrState {
			session.ReportHerdrStatus(state, kind)
			tm.herdrState = state
		}
		return tm, cmd
	}
	return model, cmd
}
