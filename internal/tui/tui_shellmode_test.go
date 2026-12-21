package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"muse/internal/session"
)

func shellTestModel() tuiModel {
	m := initialTUIModel(&session.GatewaySender{})
	m.ready, m.width, m.height = true, 100, 30
	m.sessReady = true
	m.layout()
	m.refresh()
	return m
}

func sendKey(m tuiModel, msg tea.Msg) (tuiModel, tea.Cmd) {
	mm, cmd := m.Update(msg)
	return mm.(tuiModel), cmd
}

func TestShellModeEnterExit(t *testing.T) {
	m := shellTestModel()
	if m.shellMode || stripANSI(m.promptGlyph()) != "> " {
		t.Fatal("should start in normal mode")
	}
	// ! on empty input enters bash mode, glyph switches, ! not in value.
	m, _ = sendKey(m, keyMsg("!"))
	if !m.shellMode || m.expandedDraft() != "" {
		t.Fatalf("! should enter shell mode empty: mode=%v value=%q", m.shellMode, m.expandedDraft())
	}
	if stripANSI(m.promptGlyph()) != "! " {
		t.Fatalf("glyph = %q", stripANSI(m.promptGlyph()))
	}
	if !strings.Contains(m.composer.placeholder, "本機指令") {
		t.Fatalf("placeholder = %q", m.composer.placeholder)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "本機指令模式") ||
		!strings.Contains(view, "! 輸入本機指令") {
		t.Fatalf("view missing shell mode indicators:\n%s", view)
	}
	// Backspace on empty command exits (deleting the !).
	m, _ = sendKey(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.shellMode {
		t.Fatal("backspace on empty should exit shell mode")
	}
	// Esc exits, keeping the typed command as a chat draft.
	m, _ = sendKey(m, keyMsg("!"))
	for _, r := range "git status" {
		m, _ = sendKey(m, keyMsg(string(r)))
	}
	if m.expandedDraft() != "git status" {
		t.Fatalf("command value = %q", m.expandedDraft())
	}
	m, _ = sendKey(m, keyMsg("esc"))
	if m.shellMode || m.expandedDraft() != "git status" {
		t.Fatalf("esc should exit keeping draft: mode=%v value=%q", m.shellMode, m.expandedDraft())
	}
}

func TestShellModeExecuteReturnsToNormal(t *testing.T) {
	m := shellTestModel()
	m, _ = sendKey(m, keyMsg("!"))
	for _, r := range "echo hi" {
		m, _ = sendKey(m, keyMsg(string(r)))
	}
	m, cmd := sendKey(m, keyMsg("enter"))
	if cmd == nil || !m.enterPending {
		t.Fatalf("enter should defer behind confirm timer: pending=%v cmd=%v", m.enterPending, cmd != nil)
	}
	mm, cmd := m.Update(cmd())
	m = mm.(tuiModel)
	if m.shellMode || m.expandedDraft() != "" {
		t.Fatalf("after execute: mode=%v value=%q", m.shellMode, m.expandedDraft())
	}
	if cmd == nil {
		t.Fatal("enter should return shell command")
	}
	msg := cmd()
	sm, ok := msg.(shellMsg)
	if !ok || sm.cmd != "echo hi" || !strings.Contains(sm.out, "hi") {
		t.Fatalf("shell result = %#v", msg)
	}
	if len(m.history) != 1 || m.history[0] != "!echo hi" {
		t.Fatalf("history = %v", m.history)
	}
	// History recall re-enters bash mode without the ! in value.
	m, _ = sendKey(m, tea.KeyPressMsg{Code: tea.KeyUp})
	if !m.shellMode || m.expandedDraft() != "echo hi" {
		t.Fatalf("recall: mode=%v value=%q", m.shellMode, m.expandedDraft())
	}
}

func TestShellModePasteAndLiteralBang(t *testing.T) {
	m := shellTestModel()
	// Pasting !cmd converts to bash mode.
	m, _ = sendKey(m, tea.PasteMsg{Content: "!ls -la"})
	if !m.shellMode || m.expandedDraft() != "ls -la" {
		t.Fatalf("paste: mode=%v value=%q", m.shellMode, m.expandedDraft())
	}
	// ! inside a command stays literal.
	m, _ = sendKey(m, keyMsg("!"))
	if !strings.HasSuffix(m.expandedDraft(), "!") {
		t.Fatalf("literal ! lost: %q", m.expandedDraft())
	}
	// ! in normal non-empty chat text stays literal.
	m2 := shellTestModel()
	m2.composer.SetValue("hello")
	m2, _ = sendKey(m2, keyMsg("!"))
	if m2.shellMode || m2.expandedDraft() != "hello!" {
		t.Fatalf("chat !: mode=%v value=%q", m2.shellMode, m2.expandedDraft())
	}
}
