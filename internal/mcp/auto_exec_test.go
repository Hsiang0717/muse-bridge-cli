package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func setupAutoExecTestEnv(t *testing.T) (string, *JobManager, chan string) {
	t.Helper()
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

	events := make(chan string, 16)
	jm.notifyFn = func(projectRoot, sessionTarget, text string) error {
		events <- text
		return nil
	}
	DefaultApprovalGate.SetNotifyForTest(func(projectRoot, sessionTarget, text string) error {
		events <- text
		return nil
	})
	t.Cleanup(func() { DefaultApprovalGate.SetNotifyForTest(nil) })

	return dir, jm, events
}

func waitForEvent(t *testing.T, ch <-chan string, wantSub string) string {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if strings.Contains(ev, wantSub) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event containing %q", wantSub)
			return ""
		}
	}
}

func parseApprovalErr(t *testing.T, err error) ApprovalError {
	t.Helper()
	if err == nil {
		t.Fatal("expected approval_required error, got nil")
	}
	var ae ApprovalError
	if jerr := json.Unmarshal([]byte(err.Error()), &ae); jerr != nil {
		t.Fatalf("expected JSON ApprovalError, got %q", err.Error())
	}
	if ae.Code != "approval_required" || ae.ApprovalID == "" {
		t.Fatalf("unexpected ApprovalError: %+v", ae)
	}
	return ae
}

func TestAutoExecBackgroundExecDeepCopyNoSerializeAndSingleRun(t *testing.T) {
	dir, jm, events := setupAutoExecTestEnv(t)

	secret := "SUPER_SECRET_STDIN_VALUE_12345"
	marker := filepath.Join(dir, "ran.txt")
	args := testExecDecl(map[string]any{
		"argv":           []any{"sh", "-c", "cat > " + marker},
		"stdin":          secret,
		"background":     true,
		"notify_session": "sess-auto-1",
	})
	_, err := CallTool("muse.exec", args)
	ae := parseApprovalErr(t, err)
	if !strings.Contains(ae.Guidance, "automatically start") || !strings.Contains(ae.Guidance, "Do NOT re-call") {
		t.Fatalf("unexpected auto-exec guidance: %q", ae.Guidance)
	}

	// Mutate caller's args/slice after approval_required to verify deep-copy isolation.
	args["stdin"] = "MUTATED_CALLER_VALUE"
	args["argv"].([]any)[2] = "echo WRONG > " + marker

	// background=true must refuse timed grants.
	pend := DefaultApprovalGate.ListPending()
	if len(pend) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(pend))
	}
	if pend[0].AllowGrant || pend[0].AllowPersistent {
		t.Fatalf("background exec must disallow grants, got %+v", pend[0])
	}
	if grantRes := DefaultApprovalGate.Decide(DecideRequest{
		ID: ae.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveGrant, TTL: "1h",
	}); grantRes.OK {
		t.Fatal("background exec must reject DecisionApproveGrant")
	}

	// Admin serialization MUST NOT leak savedArgs, autoExec, or secret stdin.
	rawJSON, jerr := json.Marshal(pend)
	if jerr != nil {
		t.Fatal(jerr)
	}
	adminJSON, aerr := json.Marshal(DefaultApprovalGate.AdminState())
	if aerr != nil {
		t.Fatal(aerr)
	}
	for _, blob := range []string{string(rawJSON), string(adminJSON)} {
		if strings.Contains(blob, secret) || strings.Contains(blob, "savedArgs") || strings.Contains(blob, "autoExec") {
			t.Fatalf("secret or internal field leaked in admin JSON: %s", blob)
		}
	}

	// Approve -> atomically StateConsumed + auto-executes via DefaultJobManager.Start.
	res := DefaultApprovalGate.Decide(DecideRequest{
		ID:       ae.ApprovalID,
		Nonce:    pend[0].Nonce,
		Decision: DecisionApproveOnce,
	})
	if !res.OK || !res.AutoExecuted || res.JobID == "" || res.ExecError != "" {
		t.Fatalf("expected successful auto-exec decide result, got %+v", res)
	}
	if res.ExecExpiresAt != "" {
		t.Fatalf("auto-exec decision should not set exec_expires_at, got %q", res.ExecExpiresAt)
	}

	// Duplicate Decide rejected.
	dup := DefaultApprovalGate.Decide(DecideRequest{
		ID:       ae.ApprovalID,
		Nonce:    pend[0].Nonce,
		Decision: DecisionApproveOnce,
	})
	if dup.OK || dup.Code != "already_decided" {
		t.Fatalf("expected already_decided, got %+v", dup)
	}

	// Concurrent re-calls with approval_id MUST ALL fail (already consumed).
	recallArgs := testExecDecl(map[string]any{
		"argv":           []any{"sh", "-c", "cat > " + marker},
		"stdin":          secret,
		"background":     true,
		"notify_session": "sess-auto-1",
		"approval_id":    ae.ApprovalID,
	})
	var succeeded atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := DefaultApprovalGate.EvaluateAndGate("muse.exec", dir, recallArgs); err == nil {
				succeeded.Add(1)
			}
		}()
	}
	wg.Wait()
	if succeeded.Load() != 0 {
		t.Fatalf("expected 0 re-call successes after auto-exec, got %d", succeeded.Load())
	}

	// Wait for state=executing approval event and terminal [MUSE-JOB-EVENT].
	execEv := waitForEvent(t, events, "state=executing")
	if !strings.Contains(execEv, "job_id="+res.JobID) || strings.Contains(execEv, pend[0].Nonce) {
		t.Fatalf("unexpected executing event: %q", execEv)
	}
	jobEv := waitForEvent(t, events, "[MUSE-JOB-EVENT]")
	if !strings.Contains(jobEv, "job="+res.JobID) || !strings.Contains(jobEv, "status=done") {
		t.Fatalf("unexpected job completion event: %q", jobEv)
	}

	// Verify the original deep-copied stdin was used (not caller mutation).
	data, rerr := os.ReadFile(marker)
	if rerr != nil {
		t.Fatalf("expected marker file written by auto-exec job: %v", rerr)
	}
	if string(data) != secret {
		t.Fatalf("marker content = %q, want %q", string(data), secret)
	}
	if _, ok := jm.Get(res.JobID); !ok {
		t.Fatalf("job %s missing from JobManager", res.JobID)
	}
}

func TestAutoExecExecRoutesToJobManagerAndRedactsLabel(t *testing.T) {
	dir, jm, events := setupAutoExecTestEnv(t)

	// Force routine_change or destructive ask on muse.exec.
	marker := filepath.Join(dir, "exec_ran.txt")
	args := testExecDecl(map[string]any{
		"command":        "echo ghp_1234567890abcdefghijklmnop > " + marker,
		"notify_session": "sess-exec-1",
	})
	pol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	pol.Categories.Exec.Normal = ModeAsk
	DefaultApprovalGate.SetPolicyForTest(pol)

	_, err := CallTool("muse.exec", args)
	ae := parseApprovalErr(t, err)
	pend := DefaultApprovalGate.ListPending()
	if len(pend) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(pend))
	}

	res := DefaultApprovalGate.Decide(DecideRequest{
		ID:       ae.ApprovalID,
		Nonce:    pend[0].Nonce,
		Decision: DecisionApproveOnce,
	})
	if !res.OK || !res.AutoExecuted || res.JobID == "" {
		t.Fatalf("expected muse.exec auto-execute, got %+v", res)
	}

	execEv := waitForEvent(t, events, "state=executing")
	if !strings.Contains(execEv, "job_id="+res.JobID) || !strings.Contains(execEv, "tool=muse.exec") {
		t.Fatalf("unexpected muse.exec executing event: %q", execEv)
	}
	jobEv := waitForEvent(t, events, "[MUSE-JOB-EVENT]")
	if !strings.Contains(jobEv, "job="+res.JobID) {
		t.Fatalf("unexpected muse.exec job event: %q", jobEv)
	}

	snap, ok := jm.Get(res.JobID)
	if !ok {
		t.Fatalf("exec job %s not tracked in JobManager", res.JobID)
	}
	if strings.Contains(snap.Label, "ghp_1234567890abcdefghijklmnop") {
		t.Fatalf("secret leaked in derived job label: %q", snap.Label)
	}
	if _, serr := os.Stat(marker); serr != nil {
		t.Fatalf("expected exec marker file created: %v", serr)
	}
}

func TestAutoExecHardBoundaryReChecksFailClosed(t *testing.T) {
	t.Run("policy_locked_during_wait", func(t *testing.T) {
		dir, jm, events := setupAutoExecTestEnv(t)
		_, err := CallTool("muse.exec", testExecDecl(map[string]any{
			"argv":       []any{"sh", "-c", "echo should-not-run"},
			"background": true,
		}))
		ae := parseApprovalErr(t, err)
		pend := DefaultApprovalGate.ListPending()

		locked := true
		if serr := DefaultApprovalGate.SetMode("", 0, &locked); serr != nil {
			t.Fatal(serr)
		}

		res := DefaultApprovalGate.Decide(DecideRequest{ID: ae.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveOnce})
		if !res.OK || res.AutoExecuted || res.JobID != "" || res.ExecError == "" {
			t.Fatalf("expected fail-closed exec error when locked, got %+v", res)
		}
		if len(jm.List(dir, "")) != 0 {
			t.Fatal("no job should start while gate is locked")
		}
		waitForEvent(t, events, "state=exec_failed")
	})

	t.Run("hash_mismatch_during_wait", func(t *testing.T) {
		dir, jm, events := setupAutoExecTestEnv(t)
		_, err := CallTool("muse.exec", testExecDecl(map[string]any{
			"argv":       []any{"sh", "-c", "echo should-not-run"},
			"background": true,
		}))
		ae := parseApprovalErr(t, err)
		pend := DefaultApprovalGate.ListPending()

		DefaultApprovalGate.mu.Lock()
		DefaultApprovalGate.policyStatus = "hash_mismatch"
		DefaultApprovalGate.mu.Unlock()

		res := DefaultApprovalGate.Decide(DecideRequest{ID: ae.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveOnce})
		if !res.OK || res.AutoExecuted || !strings.Contains(res.ExecError, "hash_mismatch") {
			t.Fatalf("expected hash_mismatch fail-closed, got %+v", res)
		}
		if len(jm.List(dir, "")) != 0 {
			t.Fatal("no job should start on hash_mismatch")
		}
		waitForEvent(t, events, "state=exec_failed")
	})

	t.Run("restart_clears_saved_args", func(t *testing.T) {
		dir, _, _ := setupAutoExecTestEnv(t)
		_, err := CallTool("muse.exec", testExecDecl(map[string]any{
			"argv":       []any{"sh", "-c", "echo hi"},
			"background": true,
		}))
		_ = parseApprovalErr(t, err)
		if len(DefaultApprovalGate.ListPending()) != 1 {
			t.Fatal("expected 1 pending before restart")
		}
		DefaultApprovalGate.InitFromDisk()
		if len(DefaultApprovalGate.ListPending()) != 0 {
			t.Fatal("expected pending approvals cleared after InitFromDisk restart")
		}
		_ = dir
	})
}
