package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"muse/internal/session"
)

func TestSearchHistory(t *testing.T) {
	h := []string{"git status", "build release", "git push", "test all"}
	if got := searchHistory(h, "git", 3); got != 2 {
		t.Fatalf("newest git = %d, want 2", got)
	}
	if got := searchHistory(h, "git", 1); got != 0 {
		t.Fatalf("older git = %d, want 0", got)
	}
	if got := searchHistory(h, "GIT", 3); got != 2 {
		t.Fatalf("case-insensitive = %d, want 2", got)
	}
	if got := searchHistory(h, "nope", 3); got != -1 {
		t.Fatalf("no match = %d, want -1", got)
	}
	if got := searchHistory(h, "", 99); got != 3 {
		t.Fatalf("empty query = %d, want 3", got)
	}
}

func TestExportTranscript(t *testing.T) {
	dir := t.TempDir()
	lines := []string{"\x1b[1mYou\x1b[0m", "hello", "", "Muse", "hi there"}
	path, err := exportTranscript(lines, dir, "muse: proj", "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if strings.Contains(text, "\x1b[") || !strings.Contains(text, "hello") ||
		!strings.Contains(text, "muse: proj") {
		t.Fatalf("bad export:\n%s", text)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("export dir = %s", path)
	}
}

func TestExportStripsAgentsBlock(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "secret rule")
	block := session.AgentsBlock(session.DiscoverAgentsFiles(proj, "", nil))
	lines := []string{"You", block + "\nhello", "", "Muse", "hi"}
	text := transcriptText(lines, proj, "muse: proj")
	if strings.Contains(text, "<agents-md") || strings.Contains(text, "secret rule") ||
		strings.Contains(text, "以下是本機的常駐指令") {
		t.Fatalf("block exported:\n%s", text)
	}
	if !strings.Contains(text, "[AGENTS.md 已載入: 1 檔]\nhello") {
		t.Fatalf("indicator missing:\n%s", text)
	}
	// Already-indicated lines are not double-indicated.
	text = transcriptText([]string{"[AGENTS.md 已載入: 1 檔]\nhello"}, proj, "s")
	if strings.Count(text, "[AGENTS.md 已載入:") != 1 {
		t.Fatalf("double indicator:\n%s", text)
	}
}

func TestThemeToggle(t *testing.T) {
	defer applyTheme("dark")
	if !applyTheme("light") || glamourStyle != "light" {
		t.Fatal("light theme not applied")
	}
	if applyTheme("neon") {
		t.Fatal("unknown theme accepted")
	}
}

func keyMsg(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "ctrl+j":
		return tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl}
	case "ctrl+r":
		return tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEsc}
	}
	r := []rune(s)
	code := rune(0)
	if len(r) == 1 {
		code = r[0]
	}
	return tea.KeyPressMsg{Code: code, Text: s}
}

func TestMultilineAndQueue(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.ready, m.width, m.height = true, 100, 40
	m.layout()
	m.input.SetValue("第一行")
	next, _ := m.Update(keyMsg("ctrl+j"))
	m = next.(tuiModel)
	if len(m.multiLines) != 1 || m.input.Value() != "" {
		t.Fatalf("multiline commit failed: %v %q", m.multiLines, m.input.Value())
	}
	// Busy: Enter queues after paste-burst confirm tick instead of dropping.
	m.busy = true
	m.input.SetValue("第二行")
	next, cmd := m.Update(keyMsg("enter"))
	m = next.(tuiModel)
	if cmd == nil || !m.enterPending {
		t.Fatalf("enter should defer behind confirm timer: pending=%v cmd=%v", m.enterPending, cmd != nil)
	}
	next, _ = m.Update(cmd())
	m = next.(tuiModel)
	if len(m.queue) != 1 || m.queue[0] != "第一行\n第二行" {
		t.Fatalf("queue = %q", m.queue)
	}
	// Esc on empty composer retracts the queued message.
	m.busy = false
	next, _ = m.Update(keyMsg("esc"))
	m = next.(tuiModel)
	if len(m.queue) != 0 || m.input.Value() != "第二行" ||
		len(m.multiLines) != 1 || m.multiLines[0] != "第一行" {
		t.Fatalf("retract failed: queue=%v input=%q multi=%v", m.queue, m.input.Value(), m.multiLines)
	}
}

func TestHistorySearchMode(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.ready, m.width, m.height = true, 100, 40
	m.layout()
	m.history = []string{"git status", "build", "git push"}
	m.histIdx = len(m.history)
	next, _ := m.Update(keyMsg("ctrl+r"))
	m = next.(tuiModel)
	if !m.histSearch {
		t.Fatal("search mode not entered")
	}
	for _, r := range "git" {
		next, _ = m.Update(keyMsg(string(r)))
		m = next.(tuiModel)
	}
	if m.histMatch != 2 {
		t.Fatalf("match = %d, want 2", m.histMatch)
	}
	next, _ = m.Update(keyMsg("ctrl+r"))
	m = next.(tuiModel)
	if m.histMatch != 0 {
		t.Fatalf("older match = %d, want 0", m.histMatch)
	}
	next, _ = m.Update(keyMsg("enter"))
	m = next.(tuiModel)
	if m.histSearch || m.input.Value() != "git status" {
		t.Fatalf("accept failed: search=%v input=%q", m.histSearch, m.input.Value())
	}
}
