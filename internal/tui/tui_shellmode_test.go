package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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

func sendKey(m tuiModel, msg tea.KeyMsg) (tuiModel, tea.Cmd) {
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
	if !m.shellMode || m.input.Value() != "" {
		t.Fatalf("! should enter shell mode empty: mode=%v value=%q", m.shellMode, m.input.Value())
	}
	if stripANSI(m.promptGlyph()) != "! " {
		t.Fatalf("glyph = %q", stripANSI(m.promptGlyph()))
	}
	if !strings.Contains(m.input.Placeholder, "本機指令") {
		t.Fatalf("placeholder = %q", m.input.Placeholder)
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "本機指令模式") ||
		!strings.Contains(view, "! 輸入本機指令") {
		t.Fatalf("view missing shell mode indicators:\n%s", view)
	}
	// Backspace on empty command exits (deleting the !).
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.shellMode {
		t.Fatal("backspace on empty should exit shell mode")
	}
	// Esc exits, keeping the typed command as a chat draft.
	m, _ = sendKey(m, keyMsg("!"))
	for _, r := range "git status" {
		m, _ = sendKey(m, keyMsg(string(r)))
	}
	if m.input.Value() != "git status" {
		t.Fatalf("command value = %q", m.input.Value())
	}
	m, _ = sendKey(m, keyMsg("esc"))
	if m.shellMode || m.input.Value() != "git status" {
		t.Fatalf("esc should exit keeping draft: mode=%v value=%q", m.shellMode, m.input.Value())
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
	if m.shellMode || m.input.Value() != "" {
		t.Fatalf("after execute: mode=%v value=%q", m.shellMode, m.input.Value())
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
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyUp})
	if !m.shellMode || m.input.Value() != "echo hi" {
		t.Fatalf("recall: mode=%v value=%q", m.shellMode, m.input.Value())
	}
}

func TestShellModePasteAndLiteralBang(t *testing.T) {
	m := shellTestModel()
	// Pasting !cmd converts to bash mode.
	m, _ = sendKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("!ls -la"), Paste: true})
	if !m.shellMode || m.input.Value() != "ls -la" {
		t.Fatalf("paste: mode=%v value=%q", m.shellMode, m.input.Value())
	}
	// ! inside a command stays literal.
	m, _ = sendKey(m, keyMsg("!"))
	if !strings.HasSuffix(m.input.Value(), "!") {
		t.Fatalf("literal ! lost: %q", m.input.Value())
	}
	// ! in normal non-empty chat text stays literal.
	m2 := shellTestModel()
	m2.input.SetValue("hello")
	m2, _ = sendKey(m2, keyMsg("!"))
	if m2.shellMode || m2.input.Value() != "hello!" {
		t.Fatalf("chat !: mode=%v value=%q", m2.shellMode, m2.input.Value())
	}
}
