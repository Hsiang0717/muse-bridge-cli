package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/protocol"
)

func TestLocalApprovalFocusDebounceAndHeaders(t *testing.T) {
	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 100, 30, true
	m.layout()

	m.pending = []protocol.Approval{{ID: "cloud-1", Title: "Pay", Options: []protocol.ApprovalOption{{Label: "Yes"}}}}
	m.pickerOpen = true
	m.pickerOpenedAt = time.Now()
	m.localPending = []mcp.PendingApproval{{
		ID:            "apr-1",
		Nonce:         "n1",
		Tool:          "muse.exec",
		Risk:          mcp.RiskDestructive,
		CommandOrPath: "rm -rf build",
		Questions:     mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "irreversible"},
	}}
	m.localPickerOpen = true
	m.localPickerOpenedAt = time.Now()

	// Official cloud modal must take focus over local modal.
	if !m.approvalActive() || !m.localApprovalActive() {
		t.Fatal("expected both active")
	}
	m.refresh()
	if !strings.Contains(m.approvalBox(), i18n.T("[官方雲端 · 付款／帳密／對外連線]")) {
		t.Fatalf("missing cloud badge in approvalBox: %s", m.approvalBox())
	}
	if !strings.Contains(m.localApprovalBox(), i18n.T("[本機電腦 · 檔案與指令]")) {
		t.Fatalf("missing local badge in localApprovalBox: %s", m.localApprovalBox())
	}

	// Debounce blocks immediate Enter on local modal.
	m.pickerOpen = false
	m.localPickerOpenedAt = time.Now()
	handled, cmd := m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !handled || cmd != nil {
		t.Fatal("immediate Enter should be debounced")
	}

	// Esc hides local modal without deciding; F3 reopens.
	handled, _ = m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !handled || m.localPickerOpen {
		t.Fatal("Esc should hide local modal")
	}
	handled, _ = m.handleComposerKey(tea.KeyPressMsg{Code: tea.KeyF3})
	if !handled || !m.localPickerOpen {
		t.Fatal("F3 should reopen local modal")
	}
}

func TestApprovalsSlashAndPanelRender(t *testing.T) {
	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 100, 30, true
	m.localProfile = "balanced"
	m.localPolicyStatus = "ok"
	m.layout()

	// No pending: /approvals and F3 open the status panel with non-empty content.
	_ = m.slashApprovals([]string{"/approvals"})
	if !m.panel.Open {
		t.Fatal("expected /approvals with no pending to open status panel")
	}
	pv := m.panelView()
	if !strings.Contains(pv, "profile: balanced") || !strings.Contains(pv, "status: ok") {
		t.Fatalf("status panel missing expected content: %q", pv)
	}
	m.closePanel()
	handled, _ := m.handleComposerKey(tea.KeyPressMsg{Code: tea.KeyF3})
	if !handled || !m.panel.Open {
		t.Fatal("F3 with no pending should open status panel")
	}

	// With pending: /approvals closes any open panel, clears comp, and renders local modal.
	m.comp.Open = true
	m.localPending = []mcp.PendingApproval{{
		ID:            "apr-2",
		Nonce:         "n2",
		Tool:          "muse.exec",
		Risk:          mcp.RiskHighRisk,
		CommandOrPath: "hc send t107 hi",
		Questions:     mcp.ThreeQuestions{ImpactScope: "outside_project", NetworkEffect: "local_only", Reversibility: "partially_reversible"},
	}}
	_ = m.slashApprovals([]string{"/approvals"})
	if m.panel.Open || m.comp.Open || !m.localPickerOpen {
		t.Fatalf("expected panel/comp closed and localPickerOpen=true (panel=%v comp=%v picker=%v)", m.panel.Open, m.comp.Open, m.localPickerOpen)
	}
	if got := m.view.View(); strings.Contains(got, "hc send t107 hi") {
		t.Fatalf("viewport should NOT contain pinned approval modal: %q", got)
	}
	if got := m.View().Content; !strings.Contains(got, "hc send t107 hi") {
		t.Fatalf("rendered frame missing pinned approval command: %q", got)
	}

	// /approvals status always shows the status panel (including pending details).
	_ = m.slashApprovals([]string{"/approvals", "status"})
	if !m.panel.Open || !strings.Contains(m.panelView(), "hc send t107 hi") {
		t.Fatalf("/approvals status should list pending item, got: %q", m.panelView())
	}
}

func TestLocalApprovalMultiPendingSwitcher(t *testing.T) {
	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 110, 34, true
	m.layout()

	makeItem := func(id, tool, cmd string) mcp.PendingApproval {
		return mcp.PendingApproval{
			ID:              id,
			Nonce:           "nonce-" + id,
			Tool:            tool,
			Risk:            mcp.RiskRoutineChange,
			CommandOrPath:   cmd,
			AllowGrant:      true,
			AllowPersistent: true,
			Questions:       mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "partially_reversible"},
		}
	}
	items := []mcp.PendingApproval{
		makeItem("apr-1", "muse.exec", "cmd-one"),
		makeItem("apr-2", "muse.exec", "cmd-two"),
		makeItem("apr-3", "muse.write", "file-three.go"),
	}
	m.handleLocalApprovalsMsg(localApprovalsMsg{state: mcp.AdminApprovalsState{
		OK: true, PolicyStatus: "ok", Profile: "balanced", Pending: items,
	}})

	box := m.localApprovalBox()
	for _, want := range []string{"第 1 / 3 筆", "cmd-one", "cmd-two", "file-three.go", "[/] 或 PgUp/PgDn"} {
		if !strings.Contains(box, want) {
			t.Fatalf("expected %q in multi-pending box, got:\n%s", want, box)
		}
	}

	// Option navigation still moves localPickerIdx without changing selected item.
	m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.localPickerIdx != 1 || m.localSelectedID != "apr-1" {
		t.Fatalf("Tab should move option idx only, got idx=%d id=%q", m.localPickerIdx, m.localSelectedID)
	}
	// Open More + Confirm, then switch with ']' -> must reset more/confirm/idx and debounce Enter.
	m.localPickerMore = true
	m.localPickerConfirm = true
	m.localPickerOpenedAt = time.Now().Add(-time.Second)
	handled, _ := m.handleLocalApprovalKey(tea.KeyPressMsg{Text: "]"})
	if !handled || m.localSelectedID != "apr-2" {
		t.Fatalf("']' should select apr-2, got handled=%v id=%q", handled, m.localSelectedID)
	}
	if m.localPickerIdx != 0 || m.localPickerMore || m.localPickerConfirm {
		t.Fatalf("switching must reset idx/more/confirm, got idx=%d more=%v confirm=%v", m.localPickerIdx, m.localPickerMore, m.localPickerConfirm)
	}
	if handled, cmd := m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyEnter}); !handled || cmd != nil {
		t.Fatal("immediate Enter right after switching should be debounced")
	}

	// PgDown wraps from apr-2 -> apr-3 -> apr-1; '[' wraps backward to apr-3.
	m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.localSelectedID != "apr-3" {
		t.Fatalf("PgDown should select apr-3, got %q", m.localSelectedID)
	}
	m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.localSelectedID != "apr-1" {
		t.Fatalf("PgDown should wrap to apr-1, got %q", m.localSelectedID)
	}
	m.handleLocalApprovalKey(tea.KeyPressMsg{Text: "["})
	if m.localSelectedID != "apr-3" {
		t.Fatalf("'[' should wrap to apr-3, got %q", m.localSelectedID)
	}
	m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.localSelectedID != "apr-2" {
		t.Fatalf("PgUp should select apr-2, got %q", m.localSelectedID)
	}

	// New item arriving ahead in the list MUST NOT silently shift focus away from apr-2.
	m.localPickerMore = true
	m.localPickerIdx = 2
	reordered := []mcp.PendingApproval{
		makeItem("apr-0", "muse.exec", "cmd-zero"),
		items[0], items[1], items[2],
	}
	m.handleLocalApprovalsMsg(localApprovalsMsg{state: mcp.AdminApprovalsState{
		OK: true, PolicyStatus: "ok", Profile: "balanced", Pending: reordered,
	}})
	if m.localSelectedID != "apr-2" || !m.localPickerMore || m.localPickerIdx != 2 {
		t.Fatalf("focus/choice drifted on unrelated arrival: id=%q more=%v idx=%d", m.localSelectedID, m.localPickerMore, m.localPickerIdx)
	}

	// Esc collapses More first, then hides; F3 reopens preserving apr-2 selection.
	m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !m.localPickerOpen || m.localPickerMore {
		t.Fatalf("first Esc should collapse More and keep modal open, got open=%v more=%v", m.localPickerOpen, m.localPickerMore)
	}
	m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.localPickerOpen {
		t.Fatal("second Esc should hide modal")
	}
	m.handleComposerKey(tea.KeyPressMsg{Code: tea.KeyF3})
	if !m.localPickerOpen || m.localSelectedID != "apr-2" {
		t.Fatalf("F3 should reopen preserving apr-2, got open=%v id=%q", m.localPickerOpen, m.localSelectedID)
	}

	// Deciding apr-2 automatically advances to apr-3, resets choice state, keeps modal open, and debounces Enter.
	m.localPickerMore = true
	m.localPickerIdx = 2
	m.handleLocalApprovalDecidedMsg(localApprovalDecidedMsg{
		id:  "apr-2",
		res: mcp.DecideResult{OK: true, Decision: mcp.DecisionApproveOnce, Risk: mcp.RiskRoutineChange},
	})
	if !m.localPickerOpen || m.localSelectedID != "apr-3" || m.localPickerMore || m.localPickerIdx != 0 {
		t.Fatalf("after deciding apr-2 expected open=true id=apr-3 reset, got open=%v id=%q more=%v idx=%d", m.localPickerOpen, m.localSelectedID, m.localPickerMore, m.localPickerIdx)
	}
	if handled, cmd := m.handleLocalApprovalKey(tea.KeyPressMsg{Code: tea.KeyEnter}); !handled || cmd != nil {
		t.Fatal("immediate Enter after auto-advance should be debounced")
	}

	// Deciding remaining items eventually closes the modal cleanly.
	for _, id := range []string{"apr-3", "apr-1", "apr-0"} {
		m.handleLocalApprovalDecidedMsg(localApprovalDecidedMsg{
			id:  id,
			res: mcp.DecideResult{OK: true, Decision: mcp.DecisionDenyOnce, Risk: mcp.RiskRoutineChange},
		})
	}
	if m.localPickerOpen || len(m.localPending) != 0 || m.localSelectedID != "" {
		t.Fatalf("expected closed modal after last decision, got open=%v len=%d id=%q", m.localPickerOpen, len(m.localPending), m.localSelectedID)
	}
}

func TestLocalApprovalStatusANSIAndSlashStatus(t *testing.T) {
	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 100, 30, true
	m.layout()

	// Paused/locked buildStatusText must not embed ANSI resets before the outer style wraps it.
	m.localPausedUntil = "12:30"
	pausedText := m.buildStatusText()
	if !strings.Contains(pausedText, i18n.T("[授權暫停中]")) || strings.Contains(pausedText, "\x1b") {
		t.Fatalf("paused buildStatusText should be plain without ANSI escapes, got %q", pausedText)
	}
	m.localPausedUntil = ""
	m.localLocked = true
	lockedText := m.buildStatusText()
	if !strings.Contains(lockedText, i18n.T("[授權已鎖定]")) || strings.Contains(lockedText, "\x1b") {
		t.Fatalf("locked buildStatusText should be plain without ANSI escapes, got %q", lockedText)
	}
	m.localLocked = false

	// localPending (even when picker is dismissed) activates warning status & approval divider.
	m.localPending = []mcp.PendingApproval{{ID: "apr-1", Nonce: "n1", Tool: "muse.exec", CommandOrPath: "echo hi"}}
	m.localPickerOpen = false
	if status := stripANSI(m.renderStatusLeft(m.buildStatusText())); !strings.Contains(status, "⚠ ") {
		t.Fatalf("expected warning prefix for dismissed localPending, got %q", status)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, i18n.T("mode.approval")) {
		t.Fatalf("expected approval composer divider mode for localPending, got:\n%s", view)
	}

	// /status keeps hc send muse and adds local pending/paused/locked line.
	m.localPausedUntil = "12:30"
	_ = m.slash("/status")
	pv := stripANSI(m.panelView())
	for _, want := range []string{"hc send muse", i18n.Tf("待確認：官方 %d 件 / 本機 %d 件", 0, 1), i18n.T("[授權暫停中]"), "12:30"} {
		if !strings.Contains(pv, want) {
			t.Fatalf("/status panel missing %q:\n%s", want, pv)
		}
	}
	m.localPausedUntil = ""
	m.localLocked = true
	_ = m.slash("/status")
	pv = stripANSI(m.panelView())
	if !strings.Contains(pv, i18n.T("[授權已鎖定]")) {
		t.Fatalf("/status panel missing locked tag:\n%s", pv)
	}
}
