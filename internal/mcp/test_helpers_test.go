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
	// Seed an isolated balanced approval policy allowing dir so existing MCP
	// file/exec unit tests run deterministically against the gate.
	DefaultApprovalGate.SetPolicyForTest(DefaultApprovalPolicy([]cfg.Project{{Name: filepath.Base(dir), Path: dir}}, dir))
	DefaultApprovalGate.SetTUIOnlineForTest(true)
	t.Cleanup(func() {
		DefaultApprovalGate.ClearTUIOnlineOverride()
		restore()
		cfg.SetConfigPathOverride(prevPath)
	})
}

func withAdminToken(t *testing.T, tok string) {
	t.Helper()
	prev := GetAdminToken()
	SetAdminToken(tok)
	t.Cleanup(func() { SetAdminToken(prev) })
}

func testExecDecl(args map[string]any) map[string]any {
	if _, ok := args["reason"]; !ok {
		args["reason"] = "Run automated verification command"
	}
	if _, ok := args["scope"]; !ok {
		args["scope"] = "Project working directory only"
	}
	if _, ok := args["risk"]; !ok {
		args["risk"] = "Low risk, read/test output only"
	}
	if _, ok := args["expected"]; !ok {
		args["expected"] = "Command exits with expected test output"
	}
	return args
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
