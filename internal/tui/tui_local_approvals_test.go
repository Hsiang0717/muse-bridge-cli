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
	if got := m.view.View(); !strings.Contains(got, "hc send t107 hi") {
		t.Fatalf("rendered viewport missing pending command: %q", got)
	}

	// /approvals status always shows the status panel (including pending details).
	_ = m.slashApprovals([]string{"/approvals", "status"})
	if !m.panel.Open || !strings.Contains(m.panelView(), "hc send t107 hi") {
		t.Fatalf("/approvals status should list pending item, got: %q", m.panelView())
	}
}
