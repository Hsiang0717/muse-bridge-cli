package tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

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
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	got := m2.(tuiModel)
	if got.pickerIdx != 1 {
		t.Fatalf("pickerIdx = %d, want 1", got.pickerIdx)
	}
	if !got.panel.Open {
		t.Fatal("panel should remain open behind approval modal")
	}

	// Esc closes approval modal first, leaving the underlying panel open.
	m3, _ := got.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	got = m3.(tuiModel)
	if got.pickerOpen {
		t.Fatal("Esc must close approval modal")
	}
	if !got.panel.Open {
		t.Fatal("Esc for approval modal must not leak to panel")
	}

	// Next Esc closes the panel itself.
	m4, _ := got.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	got = m4.(tuiModel)
	if got.panel.Open {
		t.Fatal("second Esc must close panel")
	}
}

func TestFocusPriorityShortcutsSwallowsTyping(t *testing.T) {
	m := testModel(t)
	m2, _ := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	got := m2.(tuiModel)
	if !got.showShortcuts {
		t.Fatal("? on empty input must open shortcuts overlay")
	}

	// Typing 'x' while shortcuts overlay is open must not enter composer.
	m3, _ := got.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	got = m3.(tuiModel)
	if got.expandedDraft() != "" {
		t.Fatalf("shortcuts overlay leaked key to input: %q", got.expandedDraft())
	}

	// Esc closes shortcuts overlay cleanly.
	m4, _ := got.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	got = m4.(tuiModel)
	if got.showShortcuts {
		t.Fatal("Esc must close shortcuts overlay")
	}
}

func TestCtrlPOpensPaletteWhenClosedAndMovesUpWhenOpen(t *testing.T) {
	m := testModel(t)
	// Closed menu: Ctrl+P opens slash command palette.
	m2, _ := m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	got := m2.(tuiModel)
	if !got.comp.Open || got.comp.Kind != compSlash || got.expandedDraft() != "/" {
		t.Fatalf("Ctrl+P did not open command palette: open=%v kind=%v val=%q",
			got.comp.Open, got.comp.Kind, got.expandedDraft())
	}
	if got.comp.Idx != 0 {
		t.Fatalf("initial comp.Idx = %d, want 0", got.comp.Idx)
	}

	// Open menu: Ctrl+P wraps selection upward instead of resetting "/".
	m3, _ := got.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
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
	m.composer.SetValue("prefix ")
	m2, _ := m.Update(tea.PasteMsg{Content: "line1\r\nline2\nline3"})
	got := m2.(tuiModel)
	if got.expandedDraft() != "prefix line1\nline2\nline3" {
		t.Fatalf("draft = %q", got.expandedDraft())
	}
	if got.expandedDraft() != "prefix line1\nline2\nline3" {
		t.Fatalf("input = %q, want line3", got.expandedDraft())
	}
}

func TestPasteBurstEnterKeepsLinesInComposer(t *testing.T) {
	m := testModel(t)
	m.busy = true // submitting would queue instead of needing a live gateway

	// Simulate rapid key-by-key multi-line paste without bracketed paste.
	m = typeText(m, "line1")
	m2, cmd1 := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	if !m.enterPending || cmd1 == nil {
		t.Fatal("first Enter should defer submission behind confirm timer")
	}
	if len(m.queue) != 0 {
		t.Fatalf("first Enter submitted immediately: queue=%q", m.queue)
	}
	firstSeq := m.enterSeq

	m = typeText(m, "line2")
	if m.enterPending {
		t.Fatal("follow-up rune should cancel pending Enter submit")
	}
	if m.expandedDraft() != "line1\nline2" {
		t.Fatalf("draft after line2 = %q, want line1\\nline2", m.expandedDraft())
	}

	// Trailing Enter arriving inside the burst window stays a newline.
	m2, cmd2 := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	if cmd2 != nil {
		t.Fatal("Enter inside active paste burst must not schedule submit")
	}
	if m.expandedDraft() != "line1\nline2\n" {
		t.Fatalf("after trailing Enter: draft=%q", m.expandedDraft())
	}

	// Stale confirm message from Enter #1 must be ignored.
	m2, _ = m.Update(enterConfirmMsg{seq: firstSeq})
	m = m2.(tuiModel)
	if len(m.queue) != 0 {
		t.Fatalf("stale enterConfirmMsg submitted: queue=%q", m.queue)
	}
}

func TestPasteBurstDoubleEnterPreservesBlankLine(t *testing.T) {
	m := testModel(t)
	m.busy = true
	m = typeText(m, "line1")
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	m2, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	if cmd != nil || m.enterPending {
		t.Fatalf("second Enter inside window should convert to newline: pending=%v cmd=%v", m.enterPending, cmd != nil)
	}
	m = typeText(m, "line3")
	if m.expandedDraft() != "line1\n\nline3" {
		t.Fatalf("draft=%q", m.expandedDraft())
	}
	if len(m.queue) != 0 {
		t.Fatalf("double Enter burst submitted: queue=%q", m.queue)
	}
}

func TestNormalEnterSubmitsAfterConfirmDelay(t *testing.T) {
	m := testModel(t)
	m.busy = true
	m = typeText(m, "hello")
	m2, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	if !m.enterPending || cmd == nil || len(m.queue) != 0 {
		t.Fatalf("Enter should wait for confirm: pending=%v cmd=%v queue=%q", m.enterPending, cmd != nil, m.queue)
	}
	msg := cmd()
	cm, ok := msg.(enterConfirmMsg)
	if !ok {
		t.Fatalf("confirm cmd returned %T, want enterConfirmMsg", msg)
	}
	m2, _ = m.Update(cm)
	m = m2.(tuiModel)
	if m.enterPending {
		t.Fatal("enterPending should clear after confirm")
	}
	if len(m.queue) != 1 || m.queue[0] != "hello" {
		t.Fatalf("queue = %q, want [hello]", m.queue)
	}
}

func TestEscCancelsPendingEnter(t *testing.T) {
	m := testModel(t)
	m.busy = true
	m = typeText(m, "oops")
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	seq := m.enterSeq
	m2, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = m2.(tuiModel)
	if m.enterPending {
		t.Fatal("Esc should cancel pending Enter")
	}
	m2, _ = m.Update(enterConfirmMsg{seq: seq})
	m = m2.(tuiModel)
	if len(m.queue) != 0 {
		t.Fatalf("cancelled Enter still submitted: queue=%q", m.queue)
	}
}

func TestExactSlashCommandEnterIsImmediate(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "/help")
	m2, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	got := m2.(tuiModel)
	if got.enterPending || cmd != nil {
		t.Fatalf("exact slash /help should execute immediately: pending=%v cmd=%v", got.enterPending, cmd != nil)
	}
	if !got.panel.Open {
		t.Fatal("expected /help panel to open immediately")
	}
}

func TestPasteBurstInShellModeStaysInComposer(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "!echo 1")
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	m = typeText(m, "echo 2")
	if !m.shellMode {
		t.Fatal("shellMode should remain active across burst newline")
	}
	if m.expandedDraft() != "echo 1\necho 2" {
		t.Fatalf("shell burst: draft=%q", m.expandedDraft())
	}
}

func TestShiftEnterAndDeclarativeCursor(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "hello")
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if m.expandedDraft() != "hello\n" {
		t.Fatalf("shift+enter: draft=%q", m.expandedDraft())
	}
	v := m.View()
	if !v.AltScreen || v.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("unexpected view flags: alt=%v mouse=%v", v.AltScreen, v.MouseMode)
	}
	if v.Cursor == nil {
		t.Fatal("expected declarative cursor on focused input")
	}
}

func TestOverlayGuardsJobMgrHistSearchAndInterruptHeader(t *testing.T) {
	m := testModel(t)
	m.jobMgr.open = true
	if v := m.View(); v.Cursor != nil {
		t.Fatalf("expected cursor hidden when jobMgr.open, got %+v", v.Cursor)
	}
	before := m.expandedDraft()
	m2, _ := m.Update(tea.PasteMsg{Content: "should not paste"})
	m = m2.(tuiModel)
	if m.expandedDraft() != before {
		t.Fatalf("paste should be ignored when jobMgr.open, got %q", m.expandedDraft())
	}

	m.jobMgr.open = false
	m.histSearch = true
	if v := m.View(); v.Cursor != nil {
		t.Fatalf("expected cursor hidden when histSearch, got %+v", v.Cursor)
	}

	m.histSearch = false
	m.busy = true
	m.stream = "partial output"
	m.lines = nil
	_ = m.interruptActiveTurn()
	if len(m.lines) == 0 || m.lines[0] != renderMuseHeader(false) {
		t.Fatalf("interruptActiveTurn header = %q, want %q", m.lines[0], renderMuseHeader(false))
	}
}
