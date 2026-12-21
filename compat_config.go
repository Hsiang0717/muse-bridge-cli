package main

import (
	"os"
	"os/exec"
	"time"

	cfg "muse/internal/config"
)

// Temporary strangler bridge wiring root package callbacks and thin aliases
// to muse/internal/config until all callers migrate.

func init() {
	cfg.OnProjectChanged = syncServeRoot
	cfg.ServeRootFunc = getServeRoot
	cfg.ServeTokenFunc = getServeToken
}

type (
	project      = cfg.Project
	config       = cfg.Config
	restartState = cfg.RestartState
)

const restartStateFileName = cfg.RestartStateFileName

// Paths & helpers
func exeDir() string                            { return cfg.ExeDir() }
func museHomeDir() string                       { return cfg.MuseHomeDir() }
func ensureMuseHomeDir() string                 { return cfg.EnsureMuseHomeDir() }
func cookiesPath() string                       { return cfg.CookiesPath() }
func samePath(a, b string) bool                 { return cfg.SamePath(a, b) }
func isWithinRoot(root, target string) bool     { return cfg.IsWithinRoot(root, target) }
func isTerminal(f *os.File) bool                { return cfg.IsTerminal(f) }
func truncateUTF8(s string, maxBytes int) string { return cfg.TruncateUTF8(s, maxBytes) }
func hideCmdWindow(cmd *exec.Cmd)                { cfg.HideCmdWindow(cmd) }

// Config
func saveLangConfig(lang string)                         { cfg.SaveLangConfig(lang) }
func messagePrefix() bool                                { return cfg.MessagePrefix() }
func copyOnRelease() bool                                { return cfg.CopyOnRelease() }
func configPath() string                                 { return cfg.ConfigPath() }
func setConfigPathOverride(path string) (prev string)    { return cfg.SetConfigPathOverride(path) }
func loadConfig() config                                 { return cfg.LoadConfig() }
func currentProject() string                             { return cfg.CurrentProject() }
func setProject(pathOrName string) (string, error)       { return cfg.SetProject(pathOrName) }
func listProjects() ([]project, string)                  { return cfg.ListProjects() }
func freshProjects() ([]project, string)                 { return cfg.FreshProjects() }
func resolveOrRegisterProject(p string) (string, error)  { return cfg.ResolveOrRegisterProject(p) }
func projectSession(path string) (string, string, bool)  { return cfg.ProjectSession(path) }
func freshProjectSession(p string) (string, string, bool) { return cfg.FreshProjectSession(p) }
func herdrSession() (string, string, bool)               { return cfg.HerdrSession() }
func unifyLegacyHerdrSession(c *config)                  { cfg.UnifyLegacyHerdrSession(c) }
func clearSessionConfigBinding(id string)                { cfg.ClearSessionConfigBinding(id) }
func defaultProjectSessionTitle(path string) string      { return cfg.DefaultProjectSessionTitle(path) }

func setProjectSession(path string, s session) {
	cfg.SetProjectSession(path, cfg.SessionBinding{ID: s.ID, Title: s.Title, IsThread: s.IsThread})
}

func setHerdrSession(s session) {
	cfg.SetHerdrSession(cfg.SessionBinding{ID: s.ID, Title: s.Title, IsThread: s.IsThread})
}

func sessionConfigBinding(id string) (title string, persist func(session), found bool) {
	title, rawPersist, found := cfg.SessionConfigBinding(id)
	if !found {
		return "", nil, false
	}
	return title, func(s session) {
		rawPersist(cfg.SessionBinding{ID: s.ID, Title: s.Title, IsThread: s.IsThread})
	}, true
}

// Security
func isSensitivePath(path string) bool { return cfg.IsSensitivePath(path) }
func checkSensitiveFileAccess(root, userPath, resolvedPath string) error {
	return cfg.CheckSensitiveFileAccess(root, userPath, resolvedPath)
}
func redactSensitiveOutput(s string) string { return cfg.RedactSensitiveOutput(s) }

// Project isolation
func resolveProjectRoot(projectArg string) (string, error) {
	return cfg.ResolveProjectRoot(projectArg)
}
func resolveProjectRootFrom(projectArg string, projects []project, current, defaultRoot string) (string, error) {
	return cfg.ResolveProjectRootFrom(projectArg, projects, current, defaultRoot)
}

// Restart
func restartStatePath(dir string) string { return cfg.RestartStatePath(dir) }
func saveRestartState(dir string, st restartState) error {
	return cfg.SaveRestartState(dir, st)
}
func consumeRestartState(dir string, maxAge time.Duration) (restartState, bool) {
	return cfg.ConsumeRestartState(dir, maxAge)
}
func reexecMuse(exePath string, args []string) int { return cfg.ReexecMuse(exePath, args) }
func restartDraftInput(val string) string          { return cfg.RestartDraftInput(val) }
