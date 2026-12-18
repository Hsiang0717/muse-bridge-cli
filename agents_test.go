package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAgentsFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverAgentsOrderAndOverride(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(home, ".codex", "AGENTS.md"), "codex global")
	writeAgentsFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "claude global")
	writeAgentsFile(t, filepath.Join(home, ".agents", "AGENTS.md"), "agents global")
	writeAgentsFile(t, filepath.Join(home, ".muse", "AGENTS.md"), "muse global")
	writeAgentsFile(t, filepath.Join(proj, ".agents", "AGENTS.md"), "project base")
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "project agents")
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.override.md"), "project override")
	writeAgentsFile(t, filepath.Join(proj, "CLAUDE.md"), "project claude")
	writeAgentsFile(t, filepath.Join(proj, "CLAUDE.local.md"), "project local")
	writeAgentsFile(t, filepath.Join(proj, "sub", "AGENTS.md"), "nested agents")

	files := discoverAgentsFiles(proj, home, []string{"sub/main.go"})
	var got []string
	for _, f := range files {
		got = append(got, f.Content)
	}
	want := []string{
		"codex global", "claude global", "agents global", "muse global",
		"project base", "project override", "project claude", "project local",
		"nested agents",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("order = %v, want %v", got, want)
	}
	// Without a mention, nested files are not loaded.
	files = discoverAgentsFiles(proj, home, nil)
	for _, f := range files {
		if f.Content == "nested agents" {
			t.Fatal("nested loaded without mention")
		}
	}
}

func TestDiscoverAgentsClaudeDirFallback(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, ".claude", "CLAUDE.md"), "dotclaude")
	files := discoverAgentsFiles(proj, "", nil)
	if len(files) != 1 || files[0].Content != "dotclaude" {
		t.Fatalf("files = %+v", files)
	}
}

func TestAgentsCapAndTruncationNotice(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"),
		strings.Repeat("a", agentsCapBytes+5000))
	files := discoverAgentsFiles(proj, "", nil)
	if len(files) != 1 || !files[0].Truncated || files[0].Size > agentsCapBytes {
		t.Fatalf("files = %+v", files)
	}
	if !strings.Contains(agentsBlock(files), "已截斷") {
		t.Fatal("block missing truncation notice")
	}
}

func TestAgentsImports(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "docs", "rules.md"), "imported rules\n@../loop.md")
	writeAgentsFile(t, filepath.Join(proj, "loop.md"), "loop\n@docs/rules.md")
	writeAgentsFile(t, filepath.Join(proj, "CLAUDE.md"), "main\n@docs/rules.md\n@missing.md")
	files := discoverAgentsFiles(proj, "", nil)
	if len(files) != 1 {
		t.Fatalf("files = %+v", files)
	}
	c := files[0].Content
	if !strings.Contains(c, "imported rules") || !strings.Contains(c, "loop") {
		t.Fatalf("imports not expanded: %q", c)
	}
	if strings.Count(c, "imported rules") != 1 {
		t.Fatalf("cycle not guarded: %q", c)
	}
	if !strings.Contains(c, "@missing.md") {
		t.Fatalf("missing import should stay: %q", c)
	}
}

func TestAgentsInjectionOncePerSession(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "be terse")
	sess := "test-agents-" + filepath.Base(proj)
	clearAgentsInjected(sess)
	defer clearAgentsInjected(sess)

	block, fp := agentsInjection(sess, proj, "", "hello")
	if block == "" || fp == "" || !strings.Contains(block, "be terse") {
		t.Fatalf("first injection block=%q fp=%q", block, fp)
	}
	markAgentsInjected(sess, fp)
	if block, _ := agentsInjection(sess, proj, "", "again"); block != "" {
		t.Fatal("second message re-injected")
	}
	// Editing the file changes the fingerprint: re-inject.
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "be verbose")
	if block, _ := agentsInjection(sess, proj, "", "again"); !strings.Contains(block, "be verbose") {
		t.Fatal("edited file not re-injected")
	}
	// /agents reload clears state.
	clearAgentsInjected(sess)
	if block, _ := agentsInjection(sess, proj, "", "again"); block == "" {
		t.Fatal("reload did not re-inject")
	}
	// Other sessions are independent.
	if block, _ := agentsInjection(sess+"-2", proj, "", "hi"); block == "" {
		t.Fatal("other session should inject")
	}
	clearAgentsInjected(sess + "-2")
}

func TestSendStreamInInjectsAgentsOnce(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "standing rule")
	sess := "test-send-" + filepath.Base(proj)
	clearAgentsInjected(sess)
	defer clearAgentsInjected(sess)
	var sent []string
	s := &gatewaySender{
		agentsProject: proj,
		agentsHome:    t.TempDir(),
		sendFn: func(sessionID, text string, _, _ func(string)) (string, error) {
			sent = append(sent, text)
			return "ok", nil
		},
	}
	if _, err := s.SendStreamIn(sess, "first", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SendStreamIn(sess, "second", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SendStreamIn(sess, "third", nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent[0], "<agents-md") || !strings.HasSuffix(sent[0], "first") {
		t.Fatalf("first send = %q", sent[0])
	}
	if sent[1] != "second" || sent[2] != "third" {
		t.Fatalf("later sends must be plain: %q %q", sent[1], sent[2])
	}
	injected := 0
	for _, text := range sent {
		if strings.Contains(text, "<agents-md") {
			injected++
		}
	}
	if injected != 1 {
		t.Fatalf("injected %d times in 3 sends, want 1", injected)
	}
}

func TestStripAgentsBlock(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "rule")
	writeAgentsFile(t, filepath.Join(proj, ".agents", "AGENTS.md"), "base rule")
	block := agentsBlock(discoverAgentsFiles(proj, "", nil))
	cases := map[string]string{
		"leading":          block + "\nactual question",
		"after project":    "[project: C:\\proj]\n" + block + "\nactual question",
		"after via hc":     "[project: C:\\proj]\n[via hc]\n" + block + "\nactual question",
		"before markers":   block + "[via hc]\nactual question",
		"mid text":         "prefix\n" + block + "\nactual question",
		"intro only":       "以下是本機的常駐指令（AGENTS.md / CLAUDE.md），請遵守。\nactual question",
		"unclosed display": "actual question\n" + block[:len(block)-len("</agents-md>\n")],
	}
	for name, in := range cases {
		clean, _, n := stripMessageMarkersInfo(in)
		if strings.Contains(clean, "<agents-md") ||
			strings.Contains(clean, "以下是本機的常駐指令") ||
			strings.Contains(clean, "standing") && strings.Contains(clean, "rule") && name != "mid text" {
			t.Fatalf("%s: block leaked: %q", name, clean)
		}
		if !strings.Contains(clean, "actual question") {
			t.Fatalf("%s: question lost: %q", name, clean)
		}
		if name != "intro only" && n != 2 {
			t.Fatalf("%s: stripped %d files, want 2", name, n)
		}
	}
	// via hc still detected when markers follow the block.
	if _, via, _ := stripMessageMarkersInfo(block + "[via hc]\nq"); !via {
		t.Fatal("via hc not detected after block")
	}
	if got := agentsLoadedIndicator(3); got != "[AGENTS.md 已載入: 3 檔]" {
		t.Fatalf("indicator = %q", got)
	}
}

func TestRenderSyncAgentsIndicator(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "secret rule")
	block := agentsBlock(discoverAgentsFiles(proj, "", nil))
	m := &tuiModel{seen: map[string]bool{}}
	m.renderSync([]syncMessage{
		{Seq: 1, ID: "u1", Role: "user", Text: "[project: C:\\proj]\n" + block + "\nhello"},
		{Seq: 2, ID: "a1", Role: "assistant", Text: block + "\nanswer"},
	})
	joined := strings.Join(m.lines, "\n")
	if strings.Contains(joined, "<agents-md") || strings.Contains(joined, "secret rule") ||
		strings.Contains(joined, "以下是本機的常駐指令") {
		t.Fatalf("block rendered:\n%s", joined)
	}
	if !strings.Contains(joined, "[AGENTS.md 已載入: 1 檔]\nhello") ||
		!strings.Contains(joined, "answer") {
		t.Fatalf("indicator/question missing:\n%s", joined)
	}
}
