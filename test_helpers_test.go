package main

import (
	"path/filepath"
	"testing"
	"time"

	cfg "muse/internal/config"
)

// withTempConfig isolates both the in-memory config cache and the on-disk
// config file path in a per-test temporary directory, restoring all globals
// on t.Cleanup.
func withTempConfig(t *testing.T, dir string) {
	t.Helper()
	museHome := t.TempDir()
	t.Setenv("MUSE_HOME", museHome)
	prevPath := setConfigPathOverride(filepath.Join(museHome, "muse-config.json"))
	restore := cfg.SwapStateForTest(&cfg.Config{NodeID: "test", Current: dir}, time.Time{})
	t.Cleanup(func() {
		restore()
		setConfigPathOverride(prevPath)
	})
}

// withServeToken sets the file MCP bearer token in a race-free manner and
// restores the previous token on t.Cleanup.
func withServeToken(t *testing.T, tok string) {
	t.Helper()
	prev := getServeToken()
	setServeToken(tok)
	t.Cleanup(func() { setServeToken(prev) })
}

// withServeRoot sets the file MCP root directory and restores the previous
// root on t.Cleanup.
func withServeRoot(t *testing.T, root string) {
	t.Helper()
	prev := getServeRoot()
	setServeRoot(root)
	t.Cleanup(func() { setServeRoot(prev) })
}

// withFileMCPState snapshots and restores the process-level file MCP state
// on t.Cleanup.
func withFileMCPState(t *testing.T, st fileMCPState) {
	t.Helper()
	prev := getFileMCPState()
	setFileMCPState(st)
	t.Cleanup(func() { setFileMCPState(prev) })
}

// mockRecoverySender returns a gatewaySender stub whose EnsureNamedFn and
// StartFn succeed deterministically without a live gateway.
func mockRecoverySender() *gatewaySender {
	s := &gatewaySender{}
	s.EnsureNamedFn = func(title string) (session, error) {
		return session{ID: "live-id", Title: title, IsThread: true}, nil
	}
	s.StartFn = func(title string) (session, error) {
		return session{ID: "fresh-id", Title: title, IsThread: true}, nil
	}
	return s
}
