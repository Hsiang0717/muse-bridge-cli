package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRestartStateSaveAndConsumeOnce(t *testing.T) {
	dir := t.TempDir()
	in := restartState{
		Input:        "未送出的草稿",
		MultiLines:   []string{"第一行", "第二行"},
		Project:      `C:\proj\muse`,
		SessionID:    "sess-42",
		SessionTitle: "reviewer",
		HasSession:   true,
	}
	if err := saveRestartState(dir, in); err != nil {
		t.Fatalf("saveRestartState: %v", err)
	}

	got, ok := consumeRestartState(dir, 5*time.Minute)
	if !ok {
		t.Fatal("expected consumeRestartState to succeed")
	}
	if got.Input != in.Input || len(got.MultiLines) != 2 || got.MultiLines[0] != "第一行" ||
		got.SessionID != "sess-42" || got.SessionTitle != "reviewer" || !got.HasSession {
		t.Fatalf("unexpected restored state: %+v", got)
	}

	// Consume-once: second call must return false and file must be gone.
	if _, ok := consumeRestartState(dir, 5*time.Minute); ok {
		t.Fatal("second consumeRestartState should return false")
	}
	if _, err := os.Stat(filepath.Join(dir, restartStateFileName)); !os.IsNotExist(err) {
		t.Fatal("restart state file should have been removed")
	}
}

func TestRestartStateExpiredIgnored(t *testing.T) {
	dir := t.TempDir()
	old := restartState{
		Input:   "old draft",
		SavedAt: time.Now().Add(-10 * time.Minute).Unix(),
	}
	if err := saveRestartState(dir, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := consumeRestartState(dir, 5*time.Minute); ok {
		t.Fatal("expired restart state should be ignored")
	}
}

func TestTUISlashRestartSavesDraftAndRequestsQuit(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	// Clean up any leftover state in museHomeDir.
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

	// Now initialize a fresh TUI model and verify draft + session restore.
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
