package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	cfgVal.Projects = []project{
		{Name: "proj-a", Path: projA},
		{Name: "proj-b", Path: projB},
	}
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

func TestResolveProjectRootGitWorktreeTwoWayCheck(t *testing.T) {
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
	// Legitimate two-way git worktree link:
	//   repo-wt/.git -> repo/.git/worktrees/feat
	//   repo/.git/worktrees/feat/gitdir -> repo-wt/.git
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "gitdir"), []byte(filepath.Join(wtDir, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "wt.txt"), []byte("worktree-ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Forged directory pointing at the same worktree gitdir (one-way only).
	if err := os.WriteFile(filepath.Join(forgedDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	withTempConfig(t, mainRepo)
	cfgVal.Projects = []project{{Name: "repo", Path: mainRepo}}
	prevRoot := getServeRoot()
	setServeRoot(mainRepo)
	defer setServeRoot(prevRoot)

	// Legitimate worktree is allowed.
	got, err := callTool("muse.read", map[string]any{"path": "wt.txt", "project": wtDir})
	if err != nil || got != "worktree-ok" {
		t.Fatalf("legitimate git worktree should be allowed: got %q, err %v", got, err)
	}

	// Forged worktree must be rejected.
	if _, err := callTool("muse.read", map[string]any{"path": "wt.txt", "project": forgedDir}); err == nil {
		t.Fatal("forged worktree without reverse gitdir link must be rejected")
	}
}

func TestResolveOrRegisterProjectDoesNotClobberCurrent(t *testing.T) {
	base := t.TempDir()
	projA := filepath.Join(base, "proj-a")
	projB := filepath.Join(base, "proj-b")
	for _, d := range []string{projA, projB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	withTempConfig(t, projA)
	cfgVal.Projects = []project{{Name: "proj-a", Path: projA}}

	got, err := resolveOrRegisterProject(projB)
	if err != nil {
		t.Fatalf("resolveOrRegisterProject: %v", err)
	}
	if !samePath(got, projB) {
		t.Fatalf("got %q, want %q", got, projB)
	}
	if !samePath(currentProject(), projA) {
		t.Fatalf("currentProject was clobbered: got %q, want %q", currentProject(), projA)
	}
	// Now proj-b should be resolvable by name too.
	byName, err := resolveOrRegisterProject("proj-b")
	if err != nil || !samePath(byName, projB) {
		t.Fatalf("resolve by name: got %q, err %v", byName, err)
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
	// proj-a binding and currentProject must be untouched.
	if id, _, _ := projectSession(projA); id != "sess-a" {
		t.Fatalf("proj-a session changed: %q", id)
	}
	if !samePath(currentProject(), projA) {
		t.Fatalf("currentProject changed: %q", currentProject())
	}
}
