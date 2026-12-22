package config

// Multi-project / multi-session file MCP isolation:
// Tool calls may pass an optional "project" parameter (registered name,
// registered path, or a verified git worktree belonging to a registered
// project). When omitted, calls fall back to the current serveRoot
// (100% backward compatible).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ServeRootFunc returns the active file MCP root directory.
var ServeRootFunc func() string

func currentServeRoot() string {
	if ServeRootFunc != nil {
		return ServeRootFunc()
	}
	return CurrentProject()
}

// ResolveProjectRoot resolves an optional tool-level "project" argument
// to an allowed root directory. Empty projectArg returns ServeRootFunc().
func ResolveProjectRoot(projectArg string) (string, error) {
	projectArg = strings.TrimSpace(projectArg)
	defaultRoot := currentServeRoot()
	if projectArg == "" {
		return defaultRoot, nil
	}
	projects, current := FreshProjects()
	return ResolveProjectRootFrom(projectArg, projects, current, defaultRoot)
}

func ResolveProjectRootFrom(projectArg string, projects []Project, current, defaultRoot string) (string, error) {
	// 1. Registered project name (case-insensitive).
	for _, p := range projects {
		if p.Name != "" && strings.EqualFold(p.Name, projectArg) {
			info, err := os.Stat(p.Path)
			if err != nil || !info.IsDir() {
				return "", fmt.Errorf("project directory missing: %s", p.Path)
			}
			if realP, err := filepath.EvalSymlinks(p.Path); err == nil {
				return filepath.Clean(realP), nil
			}
			return filepath.Clean(p.Path), nil
		}
	}

	// Build list of allowed roots (registered projects + current + defaultRoot).
	var allowed []string
	addAllowed := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			allowed = append(allowed, filepath.Clean(abs))
		}
	}
	for _, p := range projects {
		addAllowed(p.Path)
	}
	addAllowed(current)
	addAllowed(defaultRoot)

	// 2. Direct path match against allowed roots.
	abs, err := filepath.Abs(projectArg)
	if err != nil {
		return "", fmt.Errorf("invalid project path: %s", projectArg)
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("project not in whitelist: %s", projectArg)
	}
	realAbs, err := filepath.EvalSymlinks(abs)
	if err != nil {
		realAbs = filepath.Clean(abs)
	}

	var allowedReal []string
	for _, r := range allowed {
		realR, err := filepath.EvalSymlinks(r)
		if err != nil {
			realR = r
		}
		allowedReal = append(allowedReal, realR)
		if SamePath(abs, r) || SamePath(realAbs, realR) {
			return realAbs, nil
		}
	}

	// 3. Verified git worktree belonging to any allowed project root.
	if IsGitWorktreeOfAny(realAbs, allowedReal) {
		return realAbs, nil
	}

	return "", fmt.Errorf("project not in whitelist: %s", projectArg)
}

// IsGitWorktreeOfAny verifies that dir is a genuine git worktree of one
// of allowedRoots by checking BOTH directions of the git worktree link:
//  1. <dir>/.git is a file containing "gitdir: <wtGitDir>" where
//     <wtGitDir> lives inside <allowedRoot>/.git/worktrees/<name>.
//  2. <wtGitDir>/gitdir exists and points back to <dir>/.git.
//
// Two-way verification prevents an untrusted directory outside the
// whitelist from forging a .git pointer into a registered repository.
func IsGitWorktreeOfAny(dir string, allowedRoots []string) bool {
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Stat(dotGit)
	if err != nil || info.IsDir() {
		return false
	}
	b, err := os.ReadFile(dotGit)
	if err != nil {
		return false
	}
	gitDir := parseGitDirFile(string(b))
	if gitDir == "" {
		return false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	realGitDir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return false
	}

	// Check <realGitDir> is strictly inside <root>/.git/worktrees/.
	matched := false
	for _, root := range allowedRoots {
		wtBase := filepath.Join(root, ".git", "worktrees")
		realWtBase, err := filepath.EvalSymlinks(wtBase)
		if err != nil {
			continue
		}
		if IsWithinRoot(realWtBase, realGitDir) && !SamePath(realWtBase, realGitDir) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}

	// Verify reverse link: <realGitDir>/gitdir must point back to <dir>/.git.
	backBytes, err := os.ReadFile(filepath.Join(realGitDir, "gitdir"))
	if err != nil {
		return false
	}
	backPath := strings.TrimSpace(string(backBytes))
	if backPath == "" {
		return false
	}
	if !filepath.IsAbs(backPath) {
		backPath = filepath.Join(realGitDir, backPath)
	}
	realBack, err := filepath.EvalSymlinks(backPath)
	if err != nil {
		realBack = filepath.Clean(backPath)
	}
	realDotGit, err := filepath.EvalSymlinks(dotGit)
	if err != nil {
		realDotGit = filepath.Clean(dotGit)
	}
	return SamePath(realBack, realDotGit)
}

func parseGitDirFile(content string) string {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "gitdir:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		}
	}
	return ""
}
