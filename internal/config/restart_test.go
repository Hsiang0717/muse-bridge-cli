package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRestartStateSaveAndConsumeOnce(t *testing.T) {
	dir := t.TempDir()
	in := RestartState{
		Input:        "未送出的草稿",
		MultiLines:   []string{"第一行", "第二行"},
		Project:      `C:\proj\muse`,
		SessionID:    "sess-42",
		SessionTitle: "reviewer",
		HasSession:   true,
	}
	if err := SaveRestartState(dir, in); err != nil {
		t.Fatalf("SaveRestartState: %v", err)
	}

	got, ok := ConsumeRestartState(dir, 5*time.Minute)
	if !ok {
		t.Fatal("expected ConsumeRestartState to succeed")
	}
	if got.Input != in.Input || len(got.MultiLines) != 2 || got.MultiLines[0] != "第一行" ||
		got.SessionID != "sess-42" || got.SessionTitle != "reviewer" || !got.HasSession {
		t.Fatalf("unexpected restored state: %+v", got)
	}

	// Consume-once: second call must return false and file must be gone.
	if _, ok := ConsumeRestartState(dir, 5*time.Minute); ok {
		t.Fatal("second ConsumeRestartState should return false")
	}
	if _, err := os.Stat(filepath.Join(dir, RestartStateFileName)); !os.IsNotExist(err) {
		t.Fatal("restart state file should have been removed")
	}
}

func TestRestartStateExpiredIgnored(t *testing.T) {
	dir := t.TempDir()
	old := RestartState{
		Input:   "old draft",
		SavedAt: time.Now().Add(-10 * time.Minute).Unix(),
	}
	if err := SaveRestartState(dir, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := ConsumeRestartState(dir, 5*time.Minute); ok {
		t.Fatal("expired restart state should be ignored")
	}
}
