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
	m.composer.SetValue("line 1\nline 2")
	m.slash("/restart")

	cmd := m.slash("/restart")
	if cmd == nil {
		t.Fatal("/restart must return tea.Quit cmd")
	}
	if !m.restartRequested {
		t.Fatal("expected m.restartRequested = true")
	}

	m2 := initialTUIModel(&session.GatewaySender{})
	if got := m2.expandedDraft(); got != "line 1\nline 2\n" && got != "line 1\nline 2" {
		t.Fatalf("draft not restored: %q", got)
	}
	if m2.restoreSession == nil || m2.restoreSession.ID != "sub-1" || m2.restoreSession.Title != "reviewer" {
		t.Fatalf("session not restored: %+v", m2.restoreSession)
	}
	if !strings.Contains(m2.notice, "草稿已還原") {
		t.Fatalf("expected draft restore notice, got %q", m2.notice)
	}
}
