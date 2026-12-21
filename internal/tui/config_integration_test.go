package tui

import (
	"os"
	"strings"
	"testing"

	"muse/internal/config"
	"muse/internal/session"
)

func TestTUISlashRestartSavesDraftAndRequestsQuit(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	t.Cleanup(func() { _ = os.Remove(config.RestartStatePath(config.MuseHomeDir())) })

	m := initialTUIModel(&session.GatewaySender{})
	m.sess = session.Session{ID: "sub-1", Title: "reviewer", IsThread: true}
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

	m2 := initialTUIModel(&session.GatewaySender{})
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
