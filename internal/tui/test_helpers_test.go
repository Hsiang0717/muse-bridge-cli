package tui

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"muse/internal/config"
	"muse/internal/mcp"
	"muse/internal/session"
)

func TestMain(m *testing.M) {
	mcp.WireConfigHooks()
	WireSessionHooks()
	os.Exit(m.Run())
}

// withTempConfig isolates both the in-memory config cache and the on-disk
// config file path in a per-test temporary directory, restoring all globals
// on t.Cleanup.
func withTempConfig(t *testing.T, dir string) {
	t.Helper()
	museHome := t.TempDir()
	t.Setenv("MUSE_HOME", museHome)
	prevPath := config.SetConfigPathOverride(filepath.Join(museHome, "muse-config.json"))
	restore := config.SwapStateForTest(&config.Config{NodeID: "test", Current: dir}, time.Time{})
	t.Cleanup(func() {
		restore()
		config.SetConfigPathOverride(prevPath)
	})
}

// withServeToken sets the file MCP bearer token in a race-free manner and
// restores the previous token on t.Cleanup.
func withServeToken(t *testing.T, tok string) {
	t.Helper()
	prev := mcp.GetServeToken()
	mcp.SetServeToken(tok)
	t.Cleanup(func() { mcp.SetServeToken(prev) })
}

// withServeRoot sets the file MCP root directory and restores the previous
// root on t.Cleanup.
func withServeRoot(t *testing.T, root string) {
	t.Helper()
	prev := mcp.GetServeRoot()
	mcp.SetServeRoot(root)
	t.Cleanup(func() { mcp.SetServeRoot(prev) })
}

// withFileMCPState snapshots and restores the process-level file MCP state
// on t.Cleanup.
func withFileMCPState(t *testing.T, st mcp.FileMCPState) {
	t.Helper()
	prev := mcp.GetFileMCPState()
	mcp.SetFileMCPState(st)
	t.Cleanup(func() { mcp.SetFileMCPState(prev) })
}

// mockRecoverySender returns a gatewaySender stub whose EnsureNamedFn and
// StartFn succeed deterministically without a live gateway.
func mockRecoverySender() *session.GatewaySender {
	s := &session.GatewaySender{}
	s.EnsureNamedFn = func(title string) (session.Session, error) {
		return session.Session{ID: "live-id", Title: title, IsThread: true}, nil
	}
	s.StartFn = func(title string) (session.Session, error) {
		return session.Session{ID: "fresh-id", Title: title, IsThread: true}, nil
	}
	return s
}
