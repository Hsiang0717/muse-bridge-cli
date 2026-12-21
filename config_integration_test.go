package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func TestSensitiveFileGuardOnMCPTools(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	for name, content := range map[string]string{
		".env":          "API_KEY=supersecret",
		"cookies.txt":   "session=abc",
		"secrets.json":  `{"key":"val"}`,
		".ssh/id_rsa":   "fake-key",
		".env.example":  "API_KEY=changeme",
		"auth_token.go": "package auth\n",
	} {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, sensitive := range []string{".env", "cookies.txt", "secrets.json", ".ssh/id_rsa", ".ssh"} {
		if _, err := callTool("muse.read", map[string]any{"path": sensitive}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.read(%q) should be denied, got err=%v", sensitive, err)
		}
		if _, err := callTool("muse.write", map[string]any{"path": sensitive, "content": "x"}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.write(%q) should be denied, got err=%v", sensitive, err)
		}
		if _, err := callTool("muse.edit", map[string]any{"path": sensitive, "old_text": "a", "new_text": "b"}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.edit(%q) should be denied, got err=%v", sensitive, err)
		}
	}

	// Symlink inside root pointing to a sensitive file must also be blocked.
	linkPath := filepath.Join(dir, "harmless.txt")
	if err := os.Symlink(filepath.Join(dir, ".env"), linkPath); err == nil {
		if _, err := callTool("muse.read", map[string]any{"path": "harmless.txt"}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.read on symlink to .env should be denied, got err=%v", err)
		}
	}

	// Safe template and source code files remain accessible.
	if out, err := callTool("muse.read", map[string]any{"path": ".env.example"}); err != nil || !strings.Contains(out, "changeme") {
		t.Fatalf("muse.read(.env.example) failed: out=%q err=%v", out, err)
	}
	if out, err := callTool("muse.read", map[string]any{"path": "auth_token.go"}); err != nil || !strings.Contains(out, "package auth") {
		t.Fatalf("muse.read(auth_token.go) failed: out=%q err=%v", out, err)
	}
}

func TestRedactSensitiveOutputJobRead(t *testing.T) {
	const fakeMuseTok = "deadbeef0123456789abcdef01234567"
	withServeToken(t, fakeMuseTok)

	fakeAWS := "AKIA" + "1234567890ABCDEF"

	// Verify jobManager.ReadLog redacts secrets in both tail and offset modes.
	dir := t.TempDir()
	logDir := t.TempDir()
	jm := newJobManager(logDir)
	defer jm.stopAll()

	logPath := filepath.Join(logDir, "job-aabbccdd.log")
	if err := os.WriteFile(logPath, []byte("header\ntok="+fakeMuseTok+"\n"+fakeAWS+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	jm.jobs["job-aabbccdd"] = &managedJob{
		id:          "job-aabbccdd",
		projectRoot: dir,
		status:      "done",
		startedAt:   time.Now(),
		finishedAt:  time.Now(),
		logPath:     logPath,
		doneCh:      make(chan struct{}),
	}

	resTail, err := jm.ReadLog("job-aabbccdd", -1, 4096, 10)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resTail.Content, fakeMuseTok) || strings.Contains(resTail.Content, fakeAWS) {
		t.Fatalf("tail ReadLog leaked secret: %q", resTail.Content)
	}
	resOff, err := jm.ReadLog("job-aabbccdd", 0, 4096, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resOff.Content, fakeMuseTok) || strings.Contains(resOff.Content, fakeAWS) {
		t.Fatalf("offset ReadLog leaked secret: %q", resOff.Content)
	}
}

func TestResolveProjectRootWhitelistAndBackwardCompat(t *testing.T) {
	base := t.TempDir()
	projA := filepath.Join(base, "proj-a")
	projB := filepath.Join(base, "proj-b")
	unlisted := filepath.Join(base, "unlisted")
	for _, d := range []string{projA, projB, unlisted} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(projA, "hello.txt"), []byte("from-a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projB, "hello.txt"), []byte("from-b"), 0o644); err != nil {
		t.Fatal(err)
	}

	withTempConfig(t, projA)
	cfg.MutateForTest(func(c *cfg.Config) {
		c.Projects = []project{
			{Name: "proj-a", Path: projA},
			{Name: "proj-b", Path: projB},
		}
	})
	prevRoot := getServeRoot()
	setServeRoot(projA)
	defer setServeRoot(prevRoot)

	// 1. Omitted project falls back to serveRoot (100% backward compatible).
	got, err := callTool("muse.read", map[string]any{"path": "hello.txt"})
	if err != nil || got != "from-a" {
		t.Fatalf("default root read: got %q, err %v", got, err)
	}

	// 2. Project by registered name resolves to proj-b.
	got, err = callTool("muse.read", map[string]any{"path": "hello.txt", "project": "proj-b"})
	if err != nil || got != "from-b" {
		t.Fatalf("named project read: got %q, err %v", got, err)
	}

	// 3. Project by registered absolute path resolves to proj-b.
	got, err = callTool("muse.read", map[string]any{"path": "hello.txt", "project": projB})
	if err != nil || got != "from-b" {
		t.Fatalf("path project read: got %q, err %v", got, err)
	}

	// 4. Unlisted project must be rejected.
	if _, err := callTool("muse.read", map[string]any{"path": "hello.txt", "project": unlisted}); err == nil {
		t.Fatal("unlisted project path must be rejected")
	}

	// 5. Path traversal inside a whitelisted project must still be blocked.
	if _, err := callTool("muse.read", map[string]any{"path": "../proj-a/hello.txt", "project": "proj-b"}); err == nil {
		t.Fatal("path escape from project root must be rejected")
	}

	// 6. Symlink escape inside a whitelisted project must be blocked.
	secret := filepath.Join(unlisted, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(projB, "escape.txt")
	if err := os.Symlink(secret, link); err == nil {
		if _, err := callTool("muse.read", map[string]any{"path": "escape.txt", "project": "proj-b"}); err == nil {
			t.Fatal("symlink escape inside whitelisted project must be rejected")
		}
	}

	// 7. muse.write + muse.edit work in isolated project without mutating serveRoot.
	if _, err := callTool("muse.write", map[string]any{"path": "sub/note.txt", "content": "v1", "project": "proj-b"}); err != nil {
		t.Fatalf("muse.write in proj-b: %v", err)
	}
	if _, err := callTool("muse.edit", map[string]any{"path": "sub/note.txt", "old_text": "v1", "new_text": "v2", "project": "proj-b"}); err != nil {
		t.Fatalf("muse.edit in proj-b: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(projB, "sub", "note.txt")); err != nil || string(b) != "v2" {
		t.Fatalf("expected v2 in proj-b, got %q (%v)", string(b), err)
	}
	if getServeRoot() != projA {
		t.Fatalf("global serveRoot must remain %s, got %s", projA, getServeRoot())
	}
}

func TestResolveProjectRootGitWorktreeMCPRead(t *testing.T) {
	base := t.TempDir()
	mainRepo := filepath.Join(base, "repo")
	wtDir := filepath.Join(base, "repo-wt")
	forgedDir := filepath.Join(base, "forged-wt")
	wtGitDir := filepath.Join(mainRepo, ".git", "worktrees", "feat")

	for _, d := range []string{wtGitDir, wtDir, forgedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "gitdir"), []byte(filepath.Join(wtDir, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "wt.txt"), []byte("worktree-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(forgedDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	withTempConfig(t, mainRepo)
	cfg.MutateForTest(func(c *cfg.Config) {
		c.Projects = []project{{Name: "repo", Path: mainRepo}}
	})
	prevRoot := getServeRoot()
	setServeRoot(mainRepo)
	defer setServeRoot(prevRoot)

	got, err := callTool("muse.read", map[string]any{"path": "wt.txt", "project": wtDir})
	if err != nil || got != "worktree-ok" {
		t.Fatalf("legitimate git worktree should be allowed: got %q, err %v", got, err)
	}
	if _, err := callTool("muse.read", map[string]any{"path": "wt.txt", "project": forgedDir}); err == nil {
		t.Fatal("forged worktree without reverse gitdir link must be rejected")
	}
}

func TestResolveProjectSessionForIsolatedProject(t *testing.T) {
	base := t.TempDir()
	projA := filepath.Join(base, "proj-a")
	projB := filepath.Join(base, "proj-b")
	for _, d := range []string{projA, projB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	withTempConfig(t, projA)
	setProjectSession(projA, session{ID: "sess-a", Title: "muse: proj-a", IsThread: true})

	s := mockRecoverySender()
	s.historyFn = func(sessionID string, limit int) ([]map[string]any, error) { return nil, nil }
	sessB, err := s.resolveProjectSessionFor(projB)
	if err != nil {
		t.Fatal(err)
	}
	if sessB.ID == "" || sessB.ID == "sess-a" || !strings.Contains(sessB.Title, "proj-b") {
		t.Fatalf("unexpected isolated session: %+v", sessB)
	}
	if id, _, _ := projectSession(projA); id != "sess-a" {
		t.Fatalf("proj-a session changed: %q", id)
	}
	if !samePath(currentProject(), projA) {
		t.Fatalf("currentProject changed: %q", currentProject())
	}
}

func TestTUISlashRestartSavesDraftAndRequestsQuit(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	t.Cleanup(func() { _ = os.Remove(restartStatePath(museHomeDir())) })

	m := initialTUIModel(&gatewaySender{})
	m.sess = session{ID: "sub-1", Title: "reviewer", IsThread: true}
	m.sessReady = true
	m.multiLines = []string{"line 1", "line 2"}
	m.input.SetValue("/restart")

	cmd := m.slash("/restart")
	if cmd == nil {
		t.Fatal("/restart must return tea.Quit cmd")
	}
	if !m.restartRequested {
		t.Fatal("expected m.restartRequested = true")
	}

	m2 := initialTUIModel(&gatewaySender{})
	if len(m2.multiLines) != 2 || m2.multiLines[0] != "line 1" || m2.multiLines[1] != "line 2" {
		t.Fatalf("multiLines not restored: %+v", m2.multiLines)
	}
	if m2.input.Value() != "" {
		t.Fatalf("/restart command itself should not be restored into input, got %q", m2.input.Value())
	}
	if m2.restoreSession == nil || m2.restoreSession.ID != "sub-1" || m2.restoreSession.Title != "reviewer" {
		t.Fatalf("session not restored: %+v", m2.restoreSession)
	}
	if !strings.Contains(m2.notice, "草稿已還原") {
		t.Fatalf("expected draft restore notice, got %q", m2.notice)
	}
}
