package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/session"
)

func TestFilterSlashCommands(t *testing.T) {
	if got := filterSlashCommands(""); len(got) != len(slashCommands) {
		t.Fatalf("empty query should list all, got %d", len(got))
	}
	got := filterSlashCommands("pro")
	if len(got) == 0 || got[0].Name != "project" {
		t.Fatalf("prefix match failed: %+v", got)
	}
	got = filterSlashCommands("ses")
	if len(got) == 0 || got[0].Name != "session" {
		t.Fatalf("session prefix failed: %+v", got)
	}
	if got := filterSlashCommands("zzzz"); len(got) != 0 {
		t.Fatalf("no match expected, got %+v", got)
	}
	// Every required command exists with a zh-TW description, and removed aliases/commands are absent.
	if len(slashCommands) != 16 {
		t.Fatalf("expected 16 built-in slash commands, got %d", len(slashCommands))
	}
	for _, name := range []string{"help", "project", "session", "status",
		"settings", "jobs", "approvals", "diff", "search", "export",
		"agents", "skills", "clear", "restart", "shutdown", "quit"} {
		found := false
		for _, c := range slashCommands {
			if c.Name == name && c.Desc != "" {
				found = true
			}
		}
		if !found {
			t.Fatalf("command /%s missing or undescribed", name)
		}
	}
	for _, removed := range []string{"skill", "theme", "lang", "bell", "sidebar", "playbook", "attach", "history", "copy", "exit"} {
		for _, c := range slashCommands {
			if c.Name == removed {
				t.Fatalf("removed command /%s still present in slashCommands", removed)
			}
		}
	}
}

func TestDetectAndApplySlashCompletion(t *testing.T) {
	st := detectCompletion("/pro", 4, nil)
	if !st.Open || st.Kind != compSlash || len(st.Items) == 0 ||
		st.Items[0].Insert != "/project " {
		t.Fatalf("slash detect failed: %+v", st)
	}
	out, cursor := applyCompletion("/pro", st, st.Items[0])
	if out != "/project " || cursor != len([]rune(out)) {
		t.Fatalf("apply failed: %q cursor %d", out, cursor)
	}
	// After a space the slash menu closes (arguments are free text).
	if st := detectCompletion("/project D:", 11, nil); st.Open {
		t.Fatalf("menu should close after space: %+v", st)
	}
	// Slash not at start is not a command.
	if st := detectCompletion("hi /pro", 7, nil); st.Open && st.Kind == compSlash {
		t.Fatalf("mid-text slash opened menu: %+v", st)
	}
}

func TestDetectAndApplyFileCompletion(t *testing.T) {
	files := []projectFile{
		{Path: "README.md"},
		{Path: "src/", Dir: true},
		{Path: "src/main.go"},
		{Path: "src/tui.go"},
		{Path: "my file.txt"},
	}
	st := detectCompletion("看 @src/ma", len([]rune("看 @src/ma")), files)
	if !st.Open || st.Kind != compFile || len(st.Items) == 0 ||
		st.Items[0].Insert != "@src/main.go" {
		t.Fatalf("file detect failed: %+v", st)
	}
	out, _ := applyCompletion("看 @src/ma", st, st.Items[0])
	if out != "看 @src/main.go " {
		t.Fatalf("file apply failed: %q", out)
	}
	// Directory keeps completing (no trailing space).
	st = detectCompletion("@sr", 3, files)
	found := false
	for _, item := range st.Items {
		if item.Insert == "@src/" {
			found = true
			out, _ := applyCompletion("@sr", st, item)
			if out != "@src/" {
				t.Fatalf("dir apply should not add space: %q", out)
			}
		}
	}
	if !found {
		t.Fatalf("dir not in items: %+v", st.Items)
	}
	// Spaces are quoted.
	st = detectCompletion("@my", 3, files)
	for _, item := range st.Items {
		if item.Insert == "@my file.txt" {
			out, _ := applyCompletion("@my", st, item)
			if out != `@"my file.txt" ` {
				t.Fatalf("quoted apply failed: %q", out)
			}
		}
	}
	// Email-like text does not trigger (token must start with @).
	if st := detectCompletion("mail a@b", 8, files); st.Open {
		t.Fatalf("email triggered completion: %+v", st)
	}
}

func TestListAndFilterProjectFiles(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "src"), 0o755)
	os.MkdirAll(filepath.Join(root, "node_modules", "pkg"), 0o755)
	os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	os.WriteFile(filepath.Join(root, "README.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "src", "main.go"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "node_modules", "pkg", "index.js"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, ".git", "config"), []byte("x"), 0o644)

	files := listProjectFiles(root, 5000)
	for _, f := range files {
		if strings.Contains(f.Path, "node_modules") || strings.Contains(f.Path, ".git") {
			t.Fatalf("skipped dir leaked: %+v", files)
		}
	}
	got := filterProjectFiles(files, "main", 10)
	if len(got) == 0 || got[0].Path != "src/main.go" {
		t.Fatalf("fuzzy filter failed: %+v", got)
	}
	got = filterProjectFiles(files, "rdme", 10) // subsequence of README
	found := false
	for _, f := range got {
		if f.Path == "README.md" {
			found = true
		}
	}
	if !found {
		t.Fatalf("subsequence match failed: %+v", got)
	}
}

func TestParseHCList(t *testing.T) {
	out := []byte(`{"hidden_finished":3,"terminals":[
		{"address":"t87","agent":"antigravity","state":"live","status":"idle"},
		{"address":"t8j","name":"muse","agent":"C:\\muse\\muse.exe","state":"live","cwd":"C:\\proj"}
	]}`)
	st, err := session.ParseHCList(out)
	if err != nil || !st.Found || st.Address != "t8j" || st.State != "live" {
		t.Fatalf("parse failed: %+v %v", st, err)
	}
	if !strings.Contains(st.Text(false), "muse@t8j") {
		t.Fatalf("text missing address: %s", st.Text(false))
	}
	st, err = session.ParseHCList([]byte(`{"terminals":[{"address":"t1","agent":"codex","state":"live"}]}`))
	if err != nil || st.Found || !st.Available {
		t.Fatalf("no-muse parse failed: %+v %v", st, err)
	}
	if _, err := session.ParseHCList([]byte("not json")); err == nil {
		t.Fatal("bad json accepted")
	}
	// Status text covers missing hc.
	if s := (session.HCStatus{Checked: true}).Text(true); !strings.Contains(s, "未安裝") {
		t.Fatalf("missing hc text: %s", s)
	}
}

func TestPlaceholderFor(t *testing.T) {
	if p := placeholderFor(true, 0, 0, true, 0); !strings.Contains(p, "Esc") {
		t.Fatalf("busy placeholder: %s", p)
	}
	if p := placeholderFor(false, 1, 0, true, 0); !strings.Contains(p, "F2") {
		t.Fatalf("approval placeholder: %s", p)
	}
	if p := placeholderFor(false, 0, 1, true, 0); !strings.Contains(p, "F3") {
		t.Fatalf("local approval placeholder: %s", p)
	}
	if p := placeholderFor(false, 0, 0, false, 0); !strings.Contains(p, "連接") {
		t.Fatalf("connecting placeholder: %s", p)
	}
	seen := map[string]bool{}
	for tick := 0; tick < 3*len(placeholderHints); tick += 3 {
		seen[placeholderFor(false, 0, 0, true, tick)] = true
	}
	if len(seen) != len(placeholderHints) {
		t.Fatalf("rotation did not cover hints: %v", seen)
	}
}

func testModel(t *testing.T) tuiModel {
	t.Helper()
	withTempConfig(t, t.TempDir())
	m := initialTUIModel(nil)
	m2, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	return m2.(tuiModel)
}

func typeText(m tuiModel, text string) tuiModel {
	for _, r := range text {
		m2, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = m2.(tuiModel)
	}
	return m
}

func pressKey(m tuiModel, key rune) tuiModel {
	m2, _ := m.Update(tea.KeyPressMsg{Code: key})
	return m2.(tuiModel)
}

func TestTUISlashMenuStateMachine(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "/")
	if !m.comp.Open || len(m.comp.Items) != len(slashCommands) {
		t.Fatalf("slash menu did not open with all commands: %+v", m.comp)
	}
	if view := m.View().Content; !strings.Contains(view, "/project") ||
		!strings.Contains(view, "Enter/Tab") {
		t.Fatalf("menu not in view:\n%s", view)
	}
	m = pressKey(m, tea.KeyDown)
	if m.comp.Idx != 1 {
		t.Fatalf("down did not move selection: %d", m.comp.Idx)
	}
	m = pressKey(m, tea.KeyUp)
	if m.comp.Idx != 0 {
		t.Fatalf("up did not move selection: %d", m.comp.Idx)
	}
	// Filter then Tab-complete.
	m = typeText(m, "pro")
	if len(m.comp.Items) == 0 || m.comp.Items[0].Insert != "/project " {
		t.Fatalf("filter failed: %+v", m.comp)
	}
	m = pressKey(m, tea.KeyTab)
	if m.expandedDraft() != "/project " || !m.comp.Open || m.comp.Kind != compArg {
		t.Fatalf("tab should open project submenu: %q %+v", m.expandedDraft(), m.comp)
	}
	// Esc returns to the parent menu, then closes keeping input.
	m = pressKey(m, tea.KeyEsc)
	if m.expandedDraft() != "/project" || m.comp.Kind != compSlash {
		t.Fatalf("esc back to parent: %q %+v", m.expandedDraft(), m.comp)
	}
	m = pressKey(m, tea.KeyEsc)
	if m.comp.Open || m.expandedDraft() != "/project" {
		t.Fatalf("esc should close menu, keep input: %q open=%v", m.expandedDraft(), m.comp.Open)
	}
	m = pressKey(m, tea.KeyEsc) // clears input (menu already closed)
	m = typeText(m, "/se")
	if !m.comp.Open {
		t.Fatal("menu did not reopen")
	}
	m = pressKey(m, tea.KeyEsc)
	if m.comp.Open || m.expandedDraft() != "/se" {
		t.Fatalf("esc should close menu, keep input: %q open=%v", m.expandedDraft(), m.comp.Open)
	}
	m = typeText(m, "s")
	if !m.comp.Open {
		t.Fatal("typing after esc should reopen menu")
	}
	// Enter completes a partial command instead of executing it.
	m = pressKey(m, tea.KeyEnter)
	if m.expandedDraft() != "/session " {
		t.Fatalf("enter complete failed: %q", m.expandedDraft())
	}
}

func TestTUIFileMenuAndShortcutOverlay(t *testing.T) {
	m := testModel(t)
	m.files = []projectFile{{Path: "README.md"}, {Path: "src/main.go"}}
	m.filesRoot = config.CurrentProject()
	m = typeText(m, "@READ")
	if !m.comp.Open || m.comp.Kind != compFile || len(m.comp.Items) == 0 {
		t.Fatalf("file menu did not open: %+v", m.comp)
	}
	m = pressKey(m, tea.KeyTab)
	if m.expandedDraft() != "@README.md " {
		t.Fatalf("file tab complete failed: %q", m.expandedDraft())
	}
	// ? overlay only from empty input.
	m = pressKey(m, tea.KeyEsc)
	m = typeText(m, "?")
	if !m.showShortcuts {
		t.Fatal("? did not open shortcut overlay")
	}
	if view := m.View().Content; !strings.Contains(view, "快捷鍵") ||
		!strings.Contains(view, "PgUp") {
		t.Fatalf("overlay not in view:\n%s", view)
	}
	m = pressKey(m, tea.KeyEsc)
	if m.showShortcuts {
		t.Fatal("esc did not close overlay")
	}
}

func TestTUIWelcomeHeaderFooterVisible(t *testing.T) {
	m := testModel(t)
	m.sess = session.Session{ID: "abc", Title: "muse: proj", IsThread: true}
	m.sessReady = true
	m.hc = session.HCStatus{Checked: true, Available: true, Found: true,
		Name: "muse", Address: "t8j", State: "live"}
	m.lines = welcomeLines(m.sess, true, m.hc)
	view := stripANSI(m.View().Content)
	for _, want := range []string{
		"專案:", "Session: muse: proj", "file MCP:", "hc: muse@t8j",
		"hc send muse", "/help", "? 快捷鍵", "/ 指令", "@ 檔案", "Esc 中斷",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q:\n%s", want, view)
		}
	}
	// Placeholder rotates via tick.
	before := m.composer.placeholder
	for i := 0; i < 3; i++ {
		m2, _ := m.Update(tickMsg{})
		m = m2.(tuiModel)
	}
	if m.composer.placeholder == before {
		t.Fatalf("placeholder did not rotate: %q", before)
	}
}

func TestTUIEscInterruptsBusy(t *testing.T) {
	m := testModel(t)
	m.busy = true
	m.gen = 1
	m.stream = "partial"
	m = pressKey(m, tea.KeyEsc)
	if m.busy || m.cancelledGen != 1 {
		t.Fatalf("esc did not interrupt: busy=%v cancelled=%d", m.busy, m.cancelledGen)
	}
	// Late partial/reply from the cancelled generation is ignored.
	m2, _ := m.Update(partialMsg{gen: 1, text: "late"})
	m = m2.(tuiModel)
	if m.stream == "late" {
		t.Fatal("late partial rendered after interrupt")
	}
}
