package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"muse/internal/config"

	"muse/internal/session"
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

	files := session.DiscoverAgentsFiles(proj, home, []string{"sub/main.go"})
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
	files = session.DiscoverAgentsFiles(proj, home, nil)
	for _, f := range files {
		if f.Content == "nested agents" {
			t.Fatal("nested loaded without mention")
		}
	}
}

func TestDiscoverAgentsClaudeDirFallback(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, ".claude", "CLAUDE.md"), "dotclaude")
	files := session.DiscoverAgentsFiles(proj, "", nil)
	if len(files) != 1 || files[0].Content != "dotclaude" {
		t.Fatalf("files = %+v", files)
	}
}

func TestAgentsCapAndTruncationNotice(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"),
		strings.Repeat("a", session.AgentsCapBytes+5000))
	files := session.DiscoverAgentsFiles(proj, "", nil)
	if len(files) != 1 || !files[0].Truncated || files[0].Size > session.AgentsCapBytes {
		t.Fatalf("files = %+v", files)
	}
	if !strings.Contains(session.AgentsBlock(files), "已截斷") {
		t.Fatal("block missing truncation notice")
	}
}

func TestAgentsImports(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "docs", "rules.md"), "imported rules\n@../loop.md")
	writeAgentsFile(t, filepath.Join(proj, "loop.md"), "loop\n@docs/rules.md")
	writeAgentsFile(t, filepath.Join(proj, "CLAUDE.md"), "main\n@docs/rules.md\n@missing.md")
	files := session.DiscoverAgentsFiles(proj, "", nil)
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
	session.ClearAgentsInjected(sess)
	defer session.ClearAgentsInjected(sess)

	block, fp := session.AgentsInjection(sess, proj, "", "hello")
	if block == "" || fp == "" || !strings.Contains(block, "be terse") {
		t.Fatalf("first injection block=%q fp=%q", block, fp)
	}
	session.MarkAgentsInjected(sess, fp)
	if block, _ := session.AgentsInjection(sess, proj, "", "again"); block != "" {
		t.Fatal("second message re-injected")
	}
	// Editing the file changes the fingerprint: re-inject.
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "be verbose")
	if block, _ := session.AgentsInjection(sess, proj, "", "again"); !strings.Contains(block, "be verbose") {
		t.Fatal("edited file not re-injected")
	}
	// /agents reload clears state.
	session.ClearAgentsInjected(sess)
	if block, _ := session.AgentsInjection(sess, proj, "", "again"); block == "" {
		t.Fatal("reload did not re-inject")
	}
	// Other sessions are independent.
	if block, _ := session.AgentsInjection(sess+"-2", proj, "", "hi"); block == "" {
		t.Fatal("other session should inject")
	}
	session.ClearAgentsInjected(sess + "-2")
}

func TestSendStreamInInjectsAgentsOnce(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "standing rule")
	sess := "test-send-" + filepath.Base(proj)
	session.ClearAgentsInjected(sess)
	defer session.ClearAgentsInjected(sess)
	var sent []string
	s := &session.GatewaySender{
		AgentsProject: proj,
		AgentsHome:    t.TempDir(),
		SendFn: func(sessionID, text string, _, _ func(string)) (string, error) {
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

// Multi-process interleaving: TUI, hc terminal and the file MCP
// daemon each cache muse-config.json in memory. When one process
// marks a session injected, another long-running process holding a
// stale AgentsInjected value must not clobber that record on its
// next unrelated config save, or the next message re-injects the
// whole AGENTS.md block. The disk record is the shared truth.
func TestAgentsInjectionSurvivesStaleProcessSave(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "standing rule")
	sess := "test-multiproc-" + filepath.Base(proj)

	diskPath := config.ConfigPath()
	oldDisk, oldDiskErr := os.ReadFile(diskPath)
	restoreCfg := config.SwapStateForTest(&config.Config{NodeID: "test", Current: proj}, time.Time{})
	t.Cleanup(func() {
		restoreCfg()
		if oldDiskErr == nil {
			_ = os.WriteFile(diskPath, oldDisk, 0o600)
		} else {
			_ = os.Remove(diskPath)
		}
	})

	// Fingerprint of the current instruction set.
	_ = os.Remove(diskPath)
	_, fp := session.AgentsInjection(sess, proj, "", "hello")
	if fp == "" {
		t.Fatal("expected fingerprint for first injection")
	}

	writeDisk := func(m map[string]string) {
		t.Helper()
		b, err := json.Marshal(config.Config{NodeID: "test", Current: proj, AgentsInjected: m})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(diskPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// staleSave simulates another process whose in-memory config
	// predates the disk record, doing an unrelated save.
	staleSave := func(mem map[string]string, mod time.Time) {
		t.Helper()
		_ = config.SwapStateForTest(&config.Config{NodeID: "test", Current: proj, AgentsInjected: mem}, mod)
		config.SaveForTest()
	}

	// Process A marked the session injected; process B still holds
	// the "" tombstone from before and saves for another reason.
	writeDisk(map[string]string{sess: fp})
	staleSave(map[string]string{sess: ""}, time.Time{})
	if got := session.AgentsInjectedFingerprint(sess); got != fp {
		t.Fatalf("stale tombstone save clobbered fingerprint: got %q want %q", got, fp)
	}
	if block, _ := session.AgentsInjection(sess, proj, "", "again"); block != "" {
		t.Fatal("second message re-injected after stale process save")
	}

	// Same, but B's last-seen mtime is not older than the disk
	// write (same-tick timestamp): the merge must not be skipped.
	writeDisk(map[string]string{sess: fp})
	staleSave(map[string]string{sess: "stale-fp"}, time.Now().Add(time.Hour))
	if got := session.AgentsInjectedFingerprint(sess); got != fp {
		t.Fatalf("stale save with fresh mtime clobbered fingerprint: got %q want %q", got, fp)
	}

	// /agents reload in process B writes the "" tombstone; process
	// A holding the old fingerprint must not resurrect it.
	writeDisk(map[string]string{sess: ""})
	staleSave(map[string]string{sess: fp}, time.Time{})
	if got := session.AgentsInjectedFingerprint(sess); got != "" {
		t.Fatalf("stale save resurrected cleared fingerprint: got %q want \"\"", got)
	}
	if block, _ := session.AgentsInjection(sess, proj, "", "again"); block == "" {
		t.Fatal("reload clear lost: next message should re-inject")
	}

	// Marking after a clear still persists (the mark itself is the
	// one intentional override of the disk record).
	session.MarkAgentsInjected(sess, fp)
	if got := session.AgentsInjectedFingerprint(sess); got != fp {
		t.Fatalf("mark after clear did not persist: got %q want %q", got, fp)
	}
	if block, _ := session.AgentsInjection(sess, proj, "", "again"); block != "" {
		t.Fatal("message after mark re-injected")
	}
}

func TestStripAgentsBlock(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "rule")
	writeAgentsFile(t, filepath.Join(proj, ".agents", "AGENTS.md"), "base rule")
	block := session.AgentsBlock(session.DiscoverAgentsFiles(proj, "", nil))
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
		clean, _, n := session.StripMessageMarkersInfo(in)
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
	if _, via, _ := session.StripMessageMarkersInfo(block + "[via hc]\nq"); !via {
		t.Fatal("via hc not detected after block")
	}
	if got := session.AgentsLoadedIndicator(3); got != "[AGENTS.md 已載入: 3 檔]" {
		t.Fatalf("indicator = %q", got)
	}
}

func TestDiscoverMuseMDPrecedenceAndMuseHome(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(home, ".muse", "MUSE.md"), "global muse rule")
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "project generic rule")
	writeAgentsFile(t, filepath.Join(proj, "MUSE.md"), "project muse override")

	files := session.DiscoverAgentsFiles(proj, home, nil)
	if len(files) != 3 {
		t.Fatalf("got %d files, want 3: %+v", len(files), files)
	}
	if !strings.HasSuffix(files[0].Path, filepath.Join(".muse", "MUSE.md")) {
		t.Fatalf("files[0] = %s, want ~/.muse/MUSE.md", files[0].Path)
	}
	if !strings.HasSuffix(files[1].Path, "AGENTS.md") {
		t.Fatalf("files[1] = %s, want project AGENTS.md", files[1].Path)
	}
	if !strings.HasSuffix(files[2].Path, "MUSE.md") || files[2].Source != "專案" {
		t.Fatalf("files[2] = %+v, want project MUSE.md last", files[2])
	}

	customHome := t.TempDir()
	t.Setenv("MUSE_HOME", customHome)
	if got := config.MuseHomeDir(); got != customHome {
		t.Fatalf("museHomeDir() = %q, want %q", got, customHome)
	}
}

func TestRenderSyncAgentsIndicator(t *testing.T) {
	proj := t.TempDir()
	writeAgentsFile(t, filepath.Join(proj, "AGENTS.md"), "secret rule")
	block := session.AgentsBlock(session.DiscoverAgentsFiles(proj, "", nil))
	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]session.SyncMessage{
		{Seq: 1, ID: "u1", Role: "user", Text: "[project: C:\\proj]\n" + block + "\nhello"},
		{Seq: 2, ID: "a1", Role: "assistant", Text: block + "\nanswer"},
	})
	joined := strings.Join(m.lines, "\n")
	if strings.Contains(joined, "<agents-md") || strings.Contains(joined, "secret rule") ||
		strings.Contains(joined, "以下是本機的常駐指令") {
		t.Fatalf("block rendered:\n%s", joined)
	}
	if !strings.Contains(joined, "  [AGENTS.md 已載入: 1 檔]\n  hello") ||
		!strings.Contains(joined, "answer") {
		t.Fatalf("indicator/question missing:\n%s", joined)
	}
}
