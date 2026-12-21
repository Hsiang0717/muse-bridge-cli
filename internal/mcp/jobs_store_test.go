package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func TestJobStoreDefaultRespectsMuseHome(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	wantDir := filepath.Join(cfg.MuseHomeDir(), "jobs")
	if got := DefaultJobManager.stateDir(); !cfg.SamePath(got, wantDir) {
		t.Fatalf("DefaultJobManager.stateDir() = %q, want %q", got, wantDir)
	}
}

func TestJobStorePersistsCompletedJobAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	storeDir := t.TempDir()

	jm1 := NewJobManager(storeDir)
	jm1.notifyFn = func(projectRoot, sessionTarget, text string) error { return nil }
	defer jm1.StopAll()

	cmd := "echo persisted-output"
	snap, err := jm1.Start(JobSpec{
		Exec:        ExecSpec{Command: cmd, Dir: dir},
		ProjectRoot: dir,
		Label:       "persist-test",
		Timeout:     10 * time.Second,
		Notify:      false,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok := jm1.Get(snap.JobID); ok && s.Status == "done" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Simulate restart with a fresh JobManager pointed at the same storeDir.
	jm2 := NewJobManager(storeDir)
	defer jm2.StopAll()

	got, ok := jm2.Get(snap.JobID)
	if !ok || got.Status != "done" || got.Label != "persist-test" {
		t.Fatalf("restored job mismatch: ok=%v snap=%+v", ok, got)
	}
	res, err := jm2.ReadLog(snap.JobID, 0, 4096, 0)
	if err != nil || !strings.Contains(res.Content, "persisted-output") {
		t.Fatalf("restored ReadLog failed: res=%+v err=%v", res, err)
	}
}

func TestJobStoreCrashRecoveryOrphansAndTamperGuard(t *testing.T) {
	dir := t.TempDir()
	storeDir := t.TempDir()
	now := time.Now()

	liveLog := filepath.Join(storeDir, "job-11111111.log")
	if err := os.WriteFile(liveLog, []byte("halfway log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	expiredLog := filepath.Join(storeDir, "job-22222222.log")
	if err := os.WriteFile(expiredLog, []byte("old log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tamperLog := filepath.Join(storeDir, "job-33333333.log")
	if err := os.WriteFile(tamperLog, []byte("safe local log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	orphanLog := filepath.Join(storeDir, "job-deadbeef.log")
	if err := os.WriteFile(orphanLog, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := PersistedJobStore{
		Version: JobStoreVersion,
		Jobs: []PersistedJob{
			{
				JobID:        "job-11111111",
				Project:      dir,
				Status:       "running",
				StartedAt:    now.Add(-10 * time.Second).Format(time.RFC3339),
				LogPath:      liveLog,
				Notify:       true,
				NotifyStatus: "pending",
			},
			{
				JobID:        "job-22222222",
				Project:      dir,
				Status:       "done",
				StartedAt:    now.Add(-2 * time.Hour).Format(time.RFC3339),
				FinishedAt:   now.Add(-90 * time.Minute).Format(time.RFC3339),
				LogPath:      expiredLog,
				Notify:       true,
				NotifyStatus: "pending",
			},
			{
				JobID:        "job-33333333",
				Project:      dir,
				Status:       "done",
				StartedAt:    now.Add(-5 * time.Minute).Format(time.RFC3339),
				FinishedAt:   now.Add(-4 * time.Minute).Format(time.RFC3339),
				LogPath:      "/etc/passwd", // tampered path outside storeDir
				Notify:       false,
				NotifyStatus: "disabled",
			},
			{
				JobID:        "../evil",
				Project:      dir,
				Status:       "done",
				StartedAt:    now.Format(time.RFC3339),
				LogPath:      "/etc/passwd",
				Notify:       false,
				NotifyStatus: "disabled",
			},
		},
	}
	b, _ := json.MarshalIndent(store, "", "  ")
	if err := os.WriteFile(filepath.Join(storeDir, JobStoreFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}

	jm := NewJobManager(storeDir)
	jm.notifyTTL = 20 * time.Minute
	jm.retryDelays = []time.Duration{20 * time.Millisecond}
	defer jm.StopAll()

	// Orphan log must be deleted.
	if _, err := os.Stat(orphanLog); !os.IsNotExist(err) {
		t.Fatalf("expected orphan log to be removed, stat err=%v", err)
	}
	// Invalid job ID must be skipped.
	if _, ok := jm.Get("../evil"); ok {
		t.Fatal("invalid job ID should have been rejected")
	}
	// Tampered log_path must be rewritten to <storeDir>/<job_id>.log.
	tampered, ok := jm.Get("job-33333333")
	if !ok || !cfg.SamePath(tampered.LogPath, tamperLog) {
		t.Fatalf("tampered log path not sanitized: ok=%v got=%q want=%q", ok, tampered.LogPath, tamperLog)
	}
	// Running job reconciled to interrupted.
	interrupted, ok := jm.Get("job-11111111")
	if !ok || interrupted.Status != "interrupted" {
		t.Fatalf("expected running job to reconcile to interrupted: ok=%v snap=%+v", ok, interrupted)
	}
	// Stale pending notification marked expired on load.
	expired, ok := jm.Get("job-22222222")
	if !ok || expired.NotifyStatus != "expired" {
		t.Fatalf("expected stale job notification to expire: ok=%v snap=%+v", ok, expired)
	}

	// ResumeNotifications should deliver ONLY job-11111111.
	notified := make(chan string, 4)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		notified <- text
		return nil
	}
	jm.ResumeNotifications()

	select {
	case msg := <-notified:
		if !strings.Contains(msg, "job=job-11111111") || !strings.Contains(msg, "status=interrupted") {
			t.Fatalf("unexpected resumed notification: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for resumed interrupted notification")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s, _ := jm.Get("job-11111111"); s.NotifyStatus == "sent" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	s, _ := jm.Get("job-11111111")
	t.Fatalf("expected resumed notify_status=sent, got %+v", s)
}

func TestJobStoreGracefulStopAllPreservesPendingNotification(t *testing.T) {
	dir := t.TempDir()
	storeDir := t.TempDir()

	jm1 := NewJobManager(storeDir)
	shutdownNotified := make(chan string, 2)
	jm1.notifyFn = func(projectRoot, sessionTarget, text string) error {
		shutdownNotified <- text
		return nil
	}

	sleepCmd := "sleep 20"
	if runtime.GOOS == "windows" {
		sleepCmd = "ping -n 25 127.0.0.1 >nul"
	}
	snap, err := jm1.Start(JobSpec{
		Exec:        ExecSpec{Command: sleepCmd, Dir: dir},
		ProjectRoot: dir,
		Label:       "stop-test",
		Timeout:     30 * time.Second,
		Notify:      true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	jm1.StopAll()

	// Must NOT have notified during shutdown.
	select {
	case msg := <-shutdownNotified:
		t.Fatalf("unexpected notification during StopAll: %q", msg)
	case <-time.After(150 * time.Millisecond):
	}

	// Next daemon instance loads the interrupted job and delivers notification once.
	jm2 := NewJobManager(storeDir)
	defer jm2.StopAll()
	resumed := make(chan string, 2)
	jm2.notifyFn = func(projectRoot, sessionTarget, text string) error {
		resumed <- text
		return nil
	}
	got, ok := jm2.Get(snap.JobID)
	if !ok || got.Status != "interrupted" || got.NotifyStatus != "pending" {
		t.Fatalf("expected interrupted+pending after StopAll, got ok=%v snap=%+v", ok, got)
	}
	jm2.ResumeNotifications()

	select {
	case msg := <-resumed:
		if !strings.Contains(msg, "job="+snap.JobID) || !strings.Contains(msg, "status=interrupted") {
			t.Fatalf("unexpected resumed notification: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for resumed notification after StopAll")
	}
}
