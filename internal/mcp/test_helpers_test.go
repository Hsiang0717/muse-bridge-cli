package mcp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	cfg "muse/internal/config"
	sess "muse/internal/session"
)

func TestMain(m *testing.M) {
	WireConfigHooks()
	os.Exit(m.Run())
}

func withTempConfig(t *testing.T, dir string) {
	t.Helper()
	museHome := t.TempDir()
	t.Setenv("MUSE_HOME", museHome)
	prevPath := cfg.SetConfigPathOverride(filepath.Join(museHome, "muse-config.json"))
	restore := cfg.SwapStateForTest(&cfg.Config{NodeID: "test", Current: dir}, time.Time{})
	t.Cleanup(func() {
		restore()
		cfg.SetConfigPathOverride(prevPath)
	})
}

func withServeToken(t *testing.T, tok string) {
	t.Helper()
	prev := GetServeToken()
	SetServeToken(tok)
	t.Cleanup(func() { SetServeToken(prev) })
}

func withServeRoot(t *testing.T, root string) {
	t.Helper()
	prev := GetServeRoot()
	SetServeRoot(root)
	t.Cleanup(func() { SetServeRoot(prev) })
}

func withFileMCPState(t *testing.T, st FileMCPState) {
	t.Helper()
	prev := GetFileMCPState()
	SetFileMCPState(st)
	t.Cleanup(func() { SetFileMCPState(prev) })
}

func mockRecoverySender() *sess.GatewaySender {
	s := &sess.GatewaySender{}
	s.EnsureNamedFn = func(title string) (sess.Session, error) {
		return sess.Session{ID: "live-id", Title: title, IsThread: true}, nil
	}
	s.StartFn = func(title string) (sess.Session, error) {
		return sess.Session{ID: "fresh-id", Title: title, IsThread: true}, nil
	}
	return s
}
