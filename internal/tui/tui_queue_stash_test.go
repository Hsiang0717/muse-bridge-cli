package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/i18n"
)

func TestQueueDockRowsAndOverflow(t *testing.T) {
	m := layoutModel(t, 80, 24)
	if got := m.queueDockRows(); got != 0 {
		t.Fatalf("empty queue dock rows = %d, want 0", got)
	}
	if got := m.renderQueueDock(80); got != "" {
		t.Fatalf("empty queue dock output = %q, want empty", got)
	}

	m.busy = true
	m.queue = []string{"first queued item"}
	m.layout()
	if got := m.queueDockRows(); got != 2 {
		t.Fatalf("1-item queue dock rows = %d, want 2", got)
	}
	dock1 := m.renderQueueDock(80)
	if lines := strings.Split(dock1, "\n"); len(lines) != 2 {
		t.Fatalf("1-item dock lines = %d, want 2:\n%s", len(lines), dock1)
	}
	plain1 := stripANSI(dock1)
	if !strings.Contains(plain1, i18n.T("執行後自動送出")) || strings.Contains(plain1, i18n.T("Esc 收回")) {
		t.Fatalf("busy dock should show auto-send hint and not Esc retract: %q", plain1)
	}

	m.busy = false
	plainIdle := stripANSI(m.renderQueueDock(80))
	if !strings.Contains(plainIdle, i18n.T("Esc 收回")) {
		t.Fatalf("idle dock should show Esc retract hint: %q", plainIdle)
	}

	m.queue = []string{"one", "two", "three", "four"}
	m.layout()
	if got := m.queueDockRows(); got != queueDockMaxRows {
		t.Fatalf("4-item queue dock rows = %d, want %d", got, queueDockMaxRows)
	}
	dock4 := m.renderQueueDock(80)
	lines4 := strings.Split(dock4, "\n")
	if len(lines4) != queueDockMaxRows {
		t.Fatalf("4-item dock lines = %d, want %d:\n%s", len(lines4), queueDockMaxRows, dock4)
	}
	plain4 := stripANSI(dock4)
	if !strings.Contains(plain4, "+2") {
		t.Fatalf("4-item dock missing overflow +2: %q", plain4)
	}
	for i, l := range lines4 {
		if lw := lipgloss.Width(l); lw > 80 {
			t.Errorf("dock line %d width %d > 80: %q", i, lw, stripANSI(l))
		}
	}
}

func TestQueueDockSanitizeAndFirstLine(t *testing.T) {
	m := layoutModel(t, 80, 24)
	m.queue = []string{"<hc from=\"bot\">hello</hc>\nsecond line that must not appear"}
	m.layout()
	plain := stripANSI(m.renderQueueDock(80))
	if strings.Contains(plain, "<hc") || strings.Contains(plain, "second line") {
		t.Fatalf("dock leaked raw marker or second line: %q", plain)
	}
	if !strings.Contains(plain, "hello") {
		t.Fatalf("dock missing sanitized first line: %q", plain)
	}
}

func TestQueueDockClampingAndGeometry(t *testing.T) {
	sizes := [][2]int{{30, 10}, {40, 15}, {60, 20}, {80, 24}, {120, 40}, {200, 50}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m := layoutModel(t, w, h)
		m.busy = true
		m.queue = []string{"q1", "q2", "q3", "q4"}
		m.comp.Open = true
		m.comp.Items = []completionItem{{Label: "/help", Desc: "help"}, {Label: "/status", Desc: "status"}}
		m.activeOptions = &optionPrompt{
			widgetID: "w1",
			options:  []string{"Option A", "Option B"},
		}
		m.layout()
		m.refresh()
		if m.view.Height() < 1 {
			t.Errorf("[%dx%d] view.Height() = %d < 1", w, h, m.view.Height())
		}
		assertLayout(t, "queue+comp+opt", m, w, h)
	}

	// Exact rendered row alignment on a normal terminal (80x24).
	m := layoutModel(t, 80, 24)
	m.busy = true
	m.queue = []string{"queued-alpha", "queued-beta"}
	m.comp.Open = true
	m.comp.Items = []completionItem{{Label: "/help", Desc: "help"}, {Label: "/status", Desc: "status"}}
	m.activeOptions = &optionPrompt{
		widgetID: "w1",
		options:  []string{"Pick One", "Pick Two"},
	}
	m.layout()
	m.refresh()

	lines := strings.Split(stripANSI(m.View().Content), "\n")
	menuStart, menuEnd := m.menuRowRange()
	optStart, optEnd := m.optionRowRange()
	dockRows := m.queueDockRows()
	composerStart := m.height - m.composerChromeRows() - m.draftRowCount()
	dockStart := composerStart - dockRows

	if menuStart < 0 || !strings.Contains(lines[menuStart], "/help") {
		t.Fatalf("menuRowRange [%d,%d) mismatch, row %d = %q", menuStart, menuEnd, menuStart, lines[menuStart])
	}
	if optStart < 0 || !strings.Contains(lines[optStart], "Pick One") {
		t.Fatalf("optionRowRange [%d,%d) mismatch, row %d = %q", optStart, optEnd, optStart, lines[optStart])
	}
	if optEnd != dockStart {
		t.Fatalf("expected option menu end (%d) == dockStart (%d)", optEnd, dockStart)
	}
	if !strings.Contains(lines[dockStart], i18n.Tf("佇列 %d", 2)) {
		t.Fatalf("dockStart row %d = %q, want queue header", dockStart, lines[dockStart])
	}
	if !strings.Contains(lines[dockStart+1], "queued-alpha") {
		t.Fatalf("dock item row %d = %q, want queued-alpha", dockStart+1, lines[dockStart+1])
	}
	if composerStart <= dockStart+dockRows-1 {
		t.Fatalf("composerStart (%d) must be strictly below dock [%d,%d)", composerStart, dockStart, dockStart+dockRows)
	}
}

func TestQueueDockNoPermanentTranscriptLineAndDrain(t *testing.T) {
	m := layoutModel(t, 80, 24)
	m.busy = true
	m.lines = []string{"existing line"}
	m.refresh()
	baseH := m.view.Height()

	// Submit while busy queues without appending a permanent transcript line.
	m.composer.SetValue("follow up message")
	m.handleSubmitEnter()
	if len(m.queue) != 1 || m.queue[0] != "follow up message" {
		t.Fatalf("queue = %q", m.queue)
	}
	for _, l := range m.lines {
		if strings.Contains(stripANSI(l), "已排入佇列") {
			t.Fatalf("submit while busy appended permanent queue line: %q", l)
		}
	}
	if m.view.Height() >= baseH {
		t.Fatalf("layout should shrink viewport for queue dock: before=%d after=%d", baseH, m.view.Height())
	}

	// sendActiveOption while busy queues without appending a permanent transcript line.
	m.activeOptions = &optionPrompt{
		widgetID: "w1",
		options:  []string{"Yes please"},
	}
	m.sendActiveOption()
	if len(m.queue) != 2 || m.queue[1] != "Yes please" {
		t.Fatalf("queue after option = %q", m.queue)
	}
	for _, l := range m.lines {
		if strings.Contains(stripANSI(l), "已排入佇列") {
			t.Fatalf("sendActiveOption while busy appended permanent queue line: %q", l)
		}
	}

	// Esc retract (when idle) shrinks dock and restores viewport height.
	m.busy = false
	hWith2 := m.view.Height()
	m.handleComposerEsc()
	if len(m.queue) != 1 {
		t.Fatalf("after Esc retract queue len = %d, want 1", len(m.queue))
	}
	if m.composer.ExpandAll() != "Yes please" {
		t.Fatalf("retracted draft = %q, want Yes please", m.composer.ExpandAll())
	}
	// Clear draft to compare height with 1 queued item vs 2.
	m.composer.Reset()
	m.layout()
	if m.view.Height() != hWith2+1 {
		t.Fatalf("height after retracting 2->1 items = %d, want %d", m.view.Height(), hWith2+1)
	}

	// replyMsg drain pops last queued item, calls layout(), and empties dock.
	m.gen = 1
	m.busy = true
	sent := make(chan string, 2)
	m.sender = captureSender(sent)
	m2, _ := m.Update(replyMsg{gen: 1, text: "done"})
	got := m2.(tuiModel)
	if len(got.queue) != 0 {
		t.Fatalf("queue after replyMsg drain = %q, want empty", got.queue)
	}
	if got.queueDockRows() != 0 {
		t.Fatalf("dock rows after drain = %d, want 0", got.queueDockRows())
	}
	if got.view.Height() != baseH {
		t.Fatalf("viewport height after drain = %d, want %d", got.view.Height(), baseH)
	}
	if drained := waitSent(t, sent); drained != "follow up message" {
		t.Fatalf("drained message = %q, want follow up message", drained)
	}
}

func TestDraftStashRoundTripSwapAndPasteExpansion(t *testing.T) {
	m := testModel(t)
	big := strings.Join([]string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"}, "\n")

	// Paste chip expands losslessly into stash on Ctrl+S.
	m2, _ := m.Update(tea.PasteMsg{Content: big})
	m = m2.(tuiModel)
	if m.composer.PasteCount() != 1 {
		t.Fatalf("expected 1 paste chip, got %d", m.composer.PasteCount())
	}
	m2, _ = m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	m = m2.(tuiModel)
	if m.stashedDraft != big {
		t.Fatalf("stashedDraft lost paste content:\ngot:  %q\nwant: %q", m.stashedDraft, big)
	}
	if m.composer.HasVisibleContent() {
		t.Fatal("composer should be empty after stashing")
	}
	if m.notice != i18n.T("已暫存草稿（Ctrl+S 或送出後還原）") {
		t.Fatalf("unexpected stash notice: %q", m.notice)
	}

	// Swap with a shell-mode draft preserves each draft's shellMode.
	m.composer.SetValue("echo hi")
	m.setShellMode(true)
	m2, _ = m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	m = m2.(tuiModel)
	if m.stashedDraft != "echo hi" || !m.stashedShell {
		t.Fatalf("swap stash = (%q, %v), want (echo hi, true)", m.stashedDraft, m.stashedShell)
	}
	if m.expandedDraft() != big || m.shellMode {
		t.Fatalf("swap restored = (%q, %v), want (big, false)", m.expandedDraft(), m.shellMode)
	}
	if m.notice != i18n.T("已交換暫存草稿") {
		t.Fatalf("unexpected swap notice: %q", m.notice)
	}

	// Stash empty? Clear composer and restore shell-mode draft with Ctrl+S.
	m.composer.Reset()
	m.layout()
	m2, _ = m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	m = m2.(tuiModel)
	if m.expandedDraft() != "echo hi" || !m.shellMode {
		t.Fatalf("restore = (%q, %v), want (echo hi, true)", m.expandedDraft(), m.shellMode)
	}
	if m.stashedDraft != "" || m.stashedShell {
		t.Fatalf("stash should be cleared after restore: (%q, %v)", m.stashedDraft, m.stashedShell)
	}
	if m.notice != i18n.T("已還原暫存草稿") {
		t.Fatalf("unexpected restore notice: %q", m.notice)
	}
}

func TestDraftStashAutoRestoreAndExitGuards(t *testing.T) {
	// 1. Busy queue submit auto-restores stash.
	m := testModel(t)
	m.busy = true
	m.stashedDraft = "stashed note"
	m.stashedShell = true
	m.composer.SetValue("urgent question")
	m.handleSubmitEnter()
	if len(m.queue) != 1 || m.queue[0] != "urgent question" {
		t.Fatalf("queue = %q", m.queue)
	}
	if m.expandedDraft() != "stashed note" || !m.shellMode || m.stashedDraft != "" {
		t.Fatalf("auto-restore after busy queue failed: draft=%q shell=%v stash=%q", m.expandedDraft(), m.shellMode, m.stashedDraft)
	}

	// 2. Shell submit auto-restores stash.
	m = testModel(t)
	m.stashedDraft = "after shell"
	m.stashedShell = false
	m.composer.SetValue("echo ok")
	m.setShellMode(true)
	m.handleSubmitEnter()
	if m.expandedDraft() != "after shell" || m.shellMode || m.stashedDraft != "" {
		t.Fatalf("auto-restore after shell submit failed: draft=%q shell=%v stash=%q", m.expandedDraft(), m.shellMode, m.stashedDraft)
	}

	// 3. Normal submit auto-restores stash.
	m = testModel(t)
	sent := make(chan string, 2)
	m.sender = captureSender(sent)
	m.stashedDraft = "after normal"
	m.composer.SetValue("hello muse")
	m.handleSubmitEnter()
	if m.expandedDraft() != "after normal" || m.stashedDraft != "" {
		t.Fatalf("auto-restore after normal submit failed: draft=%q stash=%q", m.expandedDraft(), m.stashedDraft)
	}
	if got := waitSent(t, sent); got != "hello muse" {
		t.Fatalf("normal submit sent = %q, want hello muse", got)
	}

	// 4. /restart and /shutdown do NOT auto-restore stash.
	for _, cmd := range []string{"/restart", "/shutdown"} {
		m = testModel(t)
		m.stashedDraft = "keep stashed"
		m.composer.SetValue(cmd)
		m.handleSubmitEnter()
		if !m.restartRequested && !m.shutdownRequested {
			t.Fatalf("%s did not set exit flag", cmd)
		}
		if m.stashedDraft != "keep stashed" || m.expandedDraft() != "" {
			t.Fatalf("%s unexpectedly restored stash: draft=%q stash=%q", cmd, m.expandedDraft(), m.stashedDraft)
		}
	}
	// 5. Slash command that populates composer (e.g. /project) keeps menu intact and preserves stash.
	m = testModel(t)
	m.stashedDraft = "keep while picking project"
	m.composer.SetValue("/project")
	m.handleSubmitEnter()
	if m.composer.ExpandAll() == "keep while picking project" || m.stashedDraft != "keep while picking project" {
		t.Fatalf("/project clobbered composer/stash: draft=%q stash=%q", m.expandedDraft(), m.stashedDraft)
	}
}

func TestDraftStashDoesNotConflictWithApprovalEditorCtrlS(t *testing.T) {
	m := testModel(t)
	m.editor.open = true
	m.editor.loading = false
	m.composer.SetValue("draft in background")
	m2, _ := m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	got := m2.(tuiModel)
	if got.stashedDraft != "" {
		t.Fatalf("Ctrl+S inside approval editor leaked to draft stash: %q", got.stashedDraft)
	}
	if got.expandedDraft() != "draft in background" {
		t.Fatalf("approval editor Ctrl+S mutated composer draft: %q", got.expandedDraft())
	}
}

func TestFooterHintsContextualModes(t *testing.T) {
	// 1. Shell mode: only show keys active in shell mode (Enter, Esc, F1, optional Ctrl+B).
	m := layoutModel(t, 100, 24)
	m.shellMode = true
	h := stripANSI(renderFooterHints(m))
	if !strings.Contains(h, i18n.T("hint.exec")) || !strings.Contains(h, i18n.T("hint.exitShell")) ||
		!strings.Contains(h, "F1") || strings.Contains(h, i18n.T("hint.files")) {
		t.Fatalf("shell footer hints = %q", h)
	}

	// 2. Busy mode (takes priority over HasPaste): narrow omits sidebar, wide includes sidebar
	m = layoutModel(t, sidebarMinTerminalWidth-1, 24)
	m.busy = true
	m.composer.InsertPaste(strings.Repeat("line\n", 10))
	h = stripANSI(renderFooterHints(m))
	if !strings.Contains(h, i18n.T("hint.interrupt")) || !strings.Contains(h, i18n.T("hint.queue")) {
		t.Fatalf("narrow busy footer hints = %q", h)
	}
	if strings.Contains(h, i18n.T("hint.sidebar")) {
		t.Fatalf("narrow busy footer should omit sidebar hint: %q", h)
	}

	m = layoutModel(t, sidebarMinTerminalWidth, 24)
	m.busy = true
	m.composer.InsertPaste(strings.Repeat("line\n", 10))
	h = stripANSI(renderFooterHints(m))
	if !strings.Contains(h, i18n.T("hint.interrupt")) || !strings.Contains(h, i18n.T("hint.queue")) ||
		!strings.Contains(h, i18n.T("hint.sidebar")) {
		t.Fatalf("wide busy footer hints = %q", h)
	}

	// 3. HasPaste (idle)
	m = layoutModel(t, 100, 24)
	m.composer.InsertPaste(strings.Repeat("line\n", 10))
	h = stripANSI(renderFooterHints(m))
	if !strings.Contains(h, i18n.T("hint.expand")) || !strings.Contains(h, i18n.T("hint.stash")) {
		t.Fatalf("HasPaste footer hints = %q", h)
	}

	// 4. Empty + queue (idle)
	m = layoutModel(t, 100, 24)
	m.queue = []string{"queued"}
	h = stripANSI(renderFooterHints(m))
	if !strings.Contains(h, i18n.T("hint.retract")) {
		t.Fatalf("empty+queue footer hints = %q", h)
	}

	// 5. Empty + stashedDraft (idle)
	m = layoutModel(t, 100, 24)
	m.stashedDraft = "saved"
	h = stripANSI(renderFooterHints(m))
	if !strings.Contains(h, i18n.T("hint.restore")) {
		t.Fatalf("empty+stash footer hints = %q", h)
	}

	// 6. Default idle: narrow omits sidebar, wide includes sidebar
	mNarrow := layoutModel(t, sidebarMinTerminalWidth-1, 24)
	hn := stripANSI(renderFooterHints(mNarrow))
	if strings.Contains(hn, i18n.T("hint.sidebar")) {
		t.Fatalf("narrow idle footer should omit sidebar hint: %q", hn)
	}
	if !strings.Contains(hn, i18n.T("hint.shortcuts")) || !strings.Contains(hn, i18n.T("hint.slash")) ||
		!strings.Contains(hn, i18n.T("hint.files")) || !strings.Contains(hn, i18n.T("hint.interrupt")) {
		t.Fatalf("narrow idle footer missing default hints: %q", hn)
	}

	mWide := layoutModel(t, sidebarMinTerminalWidth, 24)
	hw := stripANSI(renderFooterHints(mWide))
	if !strings.Contains(hw, i18n.T("hint.sidebar")) {
		t.Fatalf("wide idle footer should include sidebar hint: %q", hw)
	}
}
