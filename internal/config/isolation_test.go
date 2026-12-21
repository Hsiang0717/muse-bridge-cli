package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func withIsolatedConfig(t *testing.T, dir string) {
	t.Helper()
	museHome := t.TempDir()
	t.Setenv("MUSE_HOME", museHome)
	prevPath := SetConfigPathOverride(filepath.Join(museHome, "muse-config.json"))
	restore := SwapStateForTest(&Config{NodeID: "test", Current: dir}, time.Time{})
	t.Cleanup(func() {
		restore()
		SetConfigPathOverride(prevPath)
	})
}

func TestResolveProjectRootWhitelist(t *testing.T) {
	base := t.TempDir()
	projA := filepath.Join(base, "proj-a")
	projB := filepath.Join(base, "proj-b")
	unlisted := filepath.Join(base, "unlisted")
	for _, d := range []string{projA, projB, unlisted} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	withIsolatedConfig(t, projA)
	MutateForTest(func(c *Config) {
		c.Projects = []Project{
			{Name: "proj-a", Path: projA},
			{Name: "proj-b", Path: projB},
		}
	})
	prevRootFn := ServeRootFunc
	ServeRootFunc = func() string { return projA }
	t.Cleanup(func() { ServeRootFunc = prevRootFn })

	// 1. Omitted project falls back to ServeRootFunc.
	if got, err := ResolveProjectRoot(""); err != nil || !SamePath(got, projA) {
		t.Fatalf("empty project: got %q, err %v", got, err)
	}
	// 2. Registered name resolves to proj-b.
	if got, err := ResolveProjectRoot("proj-b"); err != nil || !SamePath(got, projB) {
		t.Fatalf("named project: got %q, err %v", got, err)
	}
	// 3. Registered absolute path resolves to proj-b.
	if got, err := ResolveProjectRoot(projB); err != nil || !SamePath(got, projB) {
		t.Fatalf("path project: got %q, err %v", got, err)
	}
	// 4. Unlisted project must be rejected.
	if _, err := ResolveProjectRoot(unlisted); err == nil {
		t.Fatal("unlisted project path must be rejected")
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
	// Forged directory pointing at the same worktree gitdir (one-way only).
	if err := os.WriteFile(filepath.Join(forgedDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	withIsolatedConfig(t, mainRepo)
	MutateForTest(func(c *Config) {
		c.Projects = []Project{{Name: "repo", Path: mainRepo}}
	})
	prevRootFn := ServeRootFunc
	ServeRootFunc = func() string { return mainRepo }
	t.Cleanup(func() { ServeRootFunc = prevRootFn })

	// Legitimate worktree is allowed.
	if got, err := ResolveProjectRoot(wtDir); err != nil || !SamePath(got, wtDir) {
		t.Fatalf("legitimate git worktree should be allowed: got %q, err %v", got, err)
	}
	// Forged worktree must be rejected.
	if _, err := ResolveProjectRoot(forgedDir); err == nil {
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
	withIsolatedConfig(t, projA)
	MutateForTest(func(c *Config) {
		c.Projects = []Project{{Name: "proj-a", Path: projA}}
	})

	got, err := ResolveOrRegisterProject(projB)
	if err != nil {
		t.Fatalf("ResolveOrRegisterProject: %v", err)
	}
	if !SamePath(got, projB) {
		t.Fatalf("got %q, want %q", got, projB)
	}
	if !SamePath(CurrentProject(), projA) {
		t.Fatalf("CurrentProject was clobbered: got %q, want %q", CurrentProject(), projA)
	}
	// Now proj-b should be resolvable by name too.
	byName, err := ResolveOrRegisterProject("proj-b")
	if err != nil || !SamePath(byName, projB) {
		t.Fatalf("resolve by name: got %q, err %v", byName, err)
	}
}
