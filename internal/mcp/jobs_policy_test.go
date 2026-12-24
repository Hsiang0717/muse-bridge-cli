package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func seedTestJob(t *testing.T, jm *JobManager, dir, id, mode, status string, finishedAt time.Time, stalled bool) string {
	t.Helper()
	logPath := filepath.Join(jm.stateDir(), id+".log")
	if err := os.MkdirAll(jm.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("log-"+id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	doneCh := make(chan struct{})
	if status != "running" {
		close(doneCh)
	}
	jm.mu.Lock()
	jm.jobs[id] = &managedJob{
		id:          id,
		mode:        mode,
		projectRoot: dir,
		status:      status,
		stalled:     stalled,
		startedAt:   finishedAt.Add(-time.Minute),
		finishedAt:  finishedAt,
		logPath:     logPath,
		doneCh:      doneCh,
		doneClosed:  status != "running",
	}
	jm.mu.Unlock()
	return logPath
}

func TestPruneSplitRetentionAndOutboxDoesNotPin(t *testing.T) {
	dir := t.TempDir()
	storeDir := t.TempDir()
	jm := NewJobManager(storeDir)
	defer jm.StopAll()
	jm.outbox = NewOutboxStore(storeDir)

	now := time.Now()
	// 1. Old background job with an unacked/sent outbox event MUST still be pruned (>7d).
	oldBGLog := seedTestJob(t, jm, dir, "job-00000001", JobModeBackground, "done", now.Add(-8*24*time.Hour), false)
	jm.outbox.Enqueue(OutboxEvent{
		JobID:         "job-00000001",
		Status:        "done",
		DeliveryState: OutboxStateSent,
		FinishedAt:    now.Add(-8 * 24 * time.Hour).Format(time.RFC3339),
	})

	// 2. Old sync job (>2h) must be pruned; 3h-old background/auto_detached/legacy jobs must remain.
	oldSyncLog := seedTestJob(t, jm, dir, "job-00000002", JobModeSync, "done", now.Add(-3*time.Hour), false)
	seedTestJob(t, jm, dir, "job-00000003", JobModeBackground, "done", now.Add(-3*time.Hour), false)
	seedTestJob(t, jm, dir, "job-00000004", JobModeAutoDetached, "done", now.Add(-3*time.Hour), false)
	seedTestJob(t, jm, dir, "job-00000005", "", "done", now.Add(-3*time.Hour), false)

	// 3. Running job older than 7d must NEVER be pruned.
	seedTestJob(t, jm, dir, "job-00000006", JobModeBackground, "running", time.Time{}, false)

	// 4. 50 recent sync jobs: only newest 40 survive, without touching bg/auto_detached/legacy.
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("job-1000%04x", i)
		seedTestJob(t, jm, dir, id, JobModeSync, "done", now.Add(-time.Duration(50-i)*time.Second), false)
	}

	jm.mu.Lock()
	pruned := jm.pruneLocked(now)
	jm.mu.Unlock()
	if !pruned {
		t.Fatal("expected pruneLocked to report pruned=true")
	}

	if _, ok := jm.Get("job-00000001"); ok {
		t.Fatal("old background job with sent outbox event should have been pruned")
	}
	if _, err := os.Stat(oldBGLog); !os.IsNotExist(err) {
		t.Fatalf("expected pruned old bg log removed, stat err=%v", err)
	}
	if _, ok := jm.Get("job-00000002"); ok {
		t.Fatal("3h-old sync job should have been pruned")
	}
	if _, err := os.Stat(oldSyncLog); !os.IsNotExist(err) {
		t.Fatalf("expected pruned old sync log removed, stat err=%v", err)
	}
	for _, keep := range []string{"job-00000003", "job-00000004", "job-00000005", "job-00000006"} {
		if _, ok := jm.Get(keep); !ok {
			t.Fatalf("expected job %s to be retained", keep)
		}
	}
	syncCount := len(jm.ListFiltered(dir, "done", JobModeSync))
	if syncCount != syncJobMaxRetained {
		t.Fatalf("syncCount = %d, want %d", syncCount, syncJobMaxRetained)
	}
	if _, ok := jm.Get("job-10000000"); ok {
		t.Fatal("oldest sync job should have been pruned")
	}
	if _, ok := jm.Get("job-10000031"); !ok {
		t.Fatal("newest sync job should have been retained")
	}
}

func TestToolExecRecordsModeAndRedactedContext(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error { return nil }

	secret := "ghp_1234567890abcdefghijklmnop"

	// 1. Short sync command stores mode="sync", cwd, and redacted context.
	if _, err := CallTool("muse.exec", map[string]any{
		"command":  "echo " + secret,
		"reason":   "check token " + secret,
		"scope":    "repo " + secret,
		"risk":     "low",
		"expected": "printed line",
	}); err != nil {
		t.Fatalf("sync exec failed: %v", err)
	}
	syncJobs := jm.ListFiltered(dir, "", JobModeSync)
	if len(syncJobs) != 1 {
		t.Fatalf("expected 1 sync job, got %d", len(syncJobs))
	}
	sj := syncJobs[0]
	if sj.Mode != JobModeSync || !cfg.SamePath(sj.Cwd, dir) || sj.Risk != "low" || sj.Expected != "printed line" {
		t.Fatalf("unexpected sync metadata: %+v", sj)
	}
	for _, field := range []string{sj.Command, sj.Reason, sj.Scope} {
		if strings.Contains(field, secret) || field == "" {
			t.Fatalf("expected non-empty redacted field, got %q", field)
		}
	}

	// 2. background=true stores mode="background".
	sleepCmd := "sleep 5"
	if runtime.GOOS == "windows" {
		sleepCmd = "ping -n 6 127.0.0.1 >nul"
	}
	if _, err := toolExec(dir, map[string]any{
		"command":  sleepCmd,
		"background": true,
		"reason":   "bg sleep",
		"scope":    "local",
		"risk":     "low",
		"expected": "sleeps",
	}); err != nil {
		t.Fatalf("background exec failed: %v", err)
	}
	bgJobs := jm.ListFiltered(dir, "", JobModeBackground)
	if len(bgJobs) != 1 || bgJobs[0].Mode != JobModeBackground || bgJobs[0].Reason != "bg sleep" {
		t.Fatalf("unexpected background jobs: %+v", bgJobs)
	}
	_, _ = jm.Kill(bgJobs[0].JobID)

	// 3. Auto-detach flips mode atomically from "sync" to "auto_detached".
	out, err := toolExec(dir, map[string]any{
		"command":              sleepCmd,
		"detach_after_seconds": float64(0.1),
		"timeout_seconds":      float64(10),
		"reason":               "detach test",
		"scope":                "local",
		"risk":                 "low",
		"expected":             "auto detach",
	})
	if err != nil || !strings.HasPrefix(out, "[AUTO-DETACHED]") {
		t.Fatalf("expected auto-detach, out=%q err=%v", out, err)
	}
	adJobs := jm.ListFiltered(dir, "", JobModeAutoDetached)
	if len(adJobs) != 1 || adJobs[0].Mode != JobModeAutoDetached || adJobs[0].Reason != "detach test" {
		t.Fatalf("unexpected auto_detached jobs: %+v", adJobs)
	}
	_, _ = jm.Kill(adJobs[0].JobID)
}

func TestToolJobListModeFilter(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})

	now := time.Now()
	seedTestJob(t, jm, dir, "job-aaaa0001", JobModeSync, "done", now, false)
	seedTestJob(t, jm, dir, "job-aaaa0002", JobModeAutoDetached, "done", now, false)
	seedTestJob(t, jm, dir, "job-aaaa0003", JobModeBackground, "done", now, false)
	seedTestJob(t, jm, dir, "job-aaaa0004", "", "done", now, false) // legacy

	callList := func(mode string) map[string]bool {
		args := map[string]any{"action": "list"}
		if mode != "" {
			args["mode"] = mode
		}
		raw, err := CallTool("muse.job", args)
		if err != nil {
			t.Fatalf("muse.job list mode=%q failed: %v", mode, err)
		}
		var resp struct {
			Jobs []JobSnapshot `json:"jobs"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, j := range resp.Jobs {
			out[j.JobID] = true
		}
		return out
	}

	if got := callList(""); len(got) != 4 {
		t.Fatalf("all list = %v, want 4", got)
	}
	if got := callList(JobModeSync); len(got) != 1 || !got["job-aaaa0001"] {
		t.Fatalf("sync list = %v", got)
	}
	if got := callList(JobModeAutoDetached); len(got) != 1 || !got["job-aaaa0002"] {
		t.Fatalf("auto_detached list = %v", got)
	}
	if got := callList(JobModeBackground); len(got) != 2 || !got["job-aaaa0003"] || !got["job-aaaa0004"] {
		t.Fatalf("background list (incl legacy) = %v", got)
	}
}

func TestAdminJobsClearEndpoint(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)
	withAdminToken(t, "admin-clear-secret-token-123456")

	jm := NewJobManager(t.TempDir())
	oldJM := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() {
		jm.StopAll()
		DefaultJobManager = oldJM
	})

	now := time.Now()
	seedTestJob(t, jm, dir, "job-bbbb0001", JobModeSync, "done", now, false)
	failedSyncLog := seedTestJob(t, jm, dir, "job-bbbb0002", JobModeSync, "failed", now, false)
	bgDoneLog := seedTestJob(t, jm, dir, "job-bbbb0003", JobModeBackground, "done", now, false)
	seedTestJob(t, jm, dir, "job-bbbb0004", JobModeBackground, "running", time.Time{}, false)

	postClear := func(body string, authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/admin/jobs/clear", bytes.NewBufferString(body))
		if authed {
			req.Header.Set("Authorization", "Bearer admin-clear-secret-token-123456")
		}
		rec := httptest.NewRecorder()
		HandleAdminJobsClear(rec, req)
		return rec
	}

	if rec := postClear(`{"filter":"bg"}`, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if rec := postClear(`{"filter":"bogus"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid filter, got %d", rec.Code)
	}
	// running filter clears 0.
	if rec := postClear(`{"filter":"running"}`, true); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cleared":0`) {
		t.Fatalf("running clear = %d %s", rec.Code, rec.Body.String())
	}
	// bg filter clears failed sync + done bg, leaves done sync + running bg.
	rec := postClear(`{"filter":"bg"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("bg clear = %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK      bool `json:"ok"`
		Cleared int  `json:"cleared"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Cleared != 2 {
		t.Fatalf("unexpected clear resp: %+v", resp)
	}
	for _, removed := range []string{failedSyncLog, bgDoneLog} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected cleared log %s deleted, err=%v", removed, err)
		}
	}
	if _, ok := jm.Get("job-bbbb0001"); !ok {
		t.Fatal("successful sync job should remain after bg clear")
	}
	if _, ok := jm.Get("job-bbbb0004"); !ok {
		t.Fatal("running job should NEVER be cleared")
	}
}
