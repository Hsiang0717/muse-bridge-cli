package tui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/protocol"
)

// Focus priority contract: higher-priority overlays swallow keys before
// lower layers (panel, shortcuts, completion, composer) can react.
func TestFocusPriorityApprovalSwallowsPanelAndComposer(t *testing.T) {
	m := testModel(t)
	m.openPanel("/help", []string{"line 1", "line 2"}, nil, 0)
	m.pending = []protocol.Approval{{
		ID:      "a1",
		Title:   "Run command",
		Options: []protocol.ApprovalOption{{Label: "Allow"}, {Label: "Deny"}},
	}}
	m.pickerOpen = true
	m.pickerIdx = 0

	// Right arrow moves approval selection; panel stays open untouched.
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	got := m2.(tuiModel)
	if got.pickerIdx != 1 {
		t.Fatalf("pickerIdx = %d, want 1", got.pickerIdx)
	}
	if !got.panel.Open {
		t.Fatal("panel should remain open behind approval modal")
	}

	// Esc closes approval modal first, leaving the underlying panel open.
	m3, _ := got.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got = m3.(tuiModel)
	if got.pickerOpen {
		t.Fatal("Esc must close approval modal")
	}
	if !got.panel.Open {
		t.Fatal("Esc for approval modal must not leak to panel")
	}

	// Next Esc closes the panel itself.
	m4, _ := got.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got = m4.(tuiModel)
	if got.panel.Open {
		t.Fatal("second Esc must close panel")
	}
}

func TestFocusPriorityShortcutsSwallowsTyping(t *testing.T) {
	m := testModel(t)
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	got := m2.(tuiModel)
	if !got.showShortcuts {
		t.Fatal("? on empty input must open shortcuts overlay")
	}

	// Typing 'x' while shortcuts overlay is open must not enter composer.
	m3, _ := got.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	got = m3.(tuiModel)
	if got.input.Value() != "" {
		t.Fatalf("shortcuts overlay leaked key to input: %q", got.input.Value())
	}

	// Esc closes shortcuts overlay cleanly.
	m4, _ := got.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got = m4.(tuiModel)
	if got.showShortcuts {
		t.Fatal("Esc must close shortcuts overlay")
	}
}

func TestCtrlPOpensPaletteWhenClosedAndMovesUpWhenOpen(t *testing.T) {
	m := testModel(t)
	// Closed menu: Ctrl+P opens slash command palette.
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	got := m2.(tuiModel)
	if !got.comp.Open || got.comp.Kind != compSlash || got.input.Value() != "/" {
		t.Fatalf("Ctrl+P did not open command palette: open=%v kind=%v val=%q",
			got.comp.Open, got.comp.Kind, got.input.Value())
	}
	if got.comp.Idx != 0 {
		t.Fatalf("initial comp.Idx = %d, want 0", got.comp.Idx)
	}

	// Open menu: Ctrl+P wraps selection upward instead of resetting "/".
	m3, _ := got.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	got = m3.(tuiModel)
	want := len(got.comp.Items) - 1
	if got.comp.Idx != want {
		t.Fatalf("Ctrl+P in open menu: idx=%d, want %d", got.comp.Idx, want)
	}
}

func TestSubstateResetHelpersClearAllSessionFields(t *testing.T) {
	now := time.Now()
	var syncSt tuiSyncState
	syncSt.seen = map[string]bool{"m1": true}
	syncSt.echoes = []echoEntry{{role: "user", norm: "hi"}}
	syncSt.renderedFP = map[string]bool{"fp": true}
	syncSt.maxSyncSeq = 42
	syncSt.pendingPartial = &partialBlock{start: 1, count: 2, norm: "abc"}
	syncSt.pendingShell = []shellMsg{{cmd: "ls"}}
	syncSt.syncErrCount = 3
	syncSt.syncErrShown = true
	syncSt.syncFromEvent = true
	syncSt.syncFollowUpAt = now.Add(time.Second)

	syncSt.resetSessionSync(now)
	if len(syncSt.seen) != 0 || len(syncSt.echoes) != 0 || len(syncSt.renderedFP) != 0 ||
		syncSt.maxSyncSeq != 0 || syncSt.pendingPartial != nil || len(syncSt.pendingShell) != 0 ||
		syncSt.syncErrCount != 0 || syncSt.syncErrShown || syncSt.syncFromEvent ||
		!syncSt.syncFollowUpAt.IsZero() || !syncSt.lastSyncAt.Equal(now) {
		t.Fatalf("resetSessionSync left stale state: %+v", syncSt)
	}

	var optSt tuiOptionState
	optSt.activeOptions = &optionPrompt{widgetID: "w1", options: []string{"A"}}
	optSt.answeredWidgets = map[string]bool{"w1": true}
	optSt.dismissedWidgets = map[string]bool{"w2": true}
	optSt.lastUserSeq = 9
	optSt.resetOptions()
	if optSt.activeOptions != nil || len(optSt.answeredWidgets) != 0 ||
		len(optSt.dismissedWidgets) != 0 || optSt.lastUserSeq != 0 {
		t.Fatalf("resetOptions left stale state: %+v", optSt)
	}
}

func TestMultiLinePasteStaysInComposer(t *testing.T) {
	m := testModel(t)
	m.input.SetValue("prefix ")
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("line1\r\nline2\nline3"), Paste: true})
	got := m2.(tuiModel)
	if len(got.multiLines) != 2 || got.multiLines[0] != "prefix line1" || got.multiLines[1] != "line2" {
		t.Fatalf("multiLines = %q", got.multiLines)
	}
	if got.input.Value() != "line3" {
		t.Fatalf("input = %q, want line3", got.input.Value())
	}
}
