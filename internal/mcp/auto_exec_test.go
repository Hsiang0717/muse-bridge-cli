package mcp

import (
	"crypto/sha256"
	"encoding/hex"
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

func TestAutoExecJobStartDeepCopyNoSerializeAndSingleRun(t *testing.T) {
	dir, jm, events := setupAutoExecTestEnv(t)

	secret := "SUPER_SECRET_STDIN_VALUE_12345"
	marker := filepath.Join(dir, "ran.txt")
	args := testExecDecl(map[string]any{
		"argv":           []any{"sh", "-c", "cat > " + marker},
		"stdin":          secret,
		"notify_session": "sess-auto-1",
	})
	_, err := CallTool("muse.job_start", args)
	ae := parseApprovalErr(t, err)
	if !strings.Contains(ae.Guidance, "automatically start") || !strings.Contains(ae.Guidance, "Do NOT re-call") {
		t.Fatalf("unexpected auto-exec guidance: %q", ae.Guidance)
	}

	// Mutate caller's args/slice after approval_required to verify deep-copy isolation.
	args["stdin"] = "MUTATED_CALLER_VALUE"
	args["argv"].([]any)[2] = "echo WRONG > " + marker

	// Admin serialization MUST NOT leak savedArgs, autoExec, or secret stdin.
	pend := DefaultApprovalGate.ListPending()
	if len(pend) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(pend))
	}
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
		"notify_session": "sess-auto-1",
		"approval_id":    ae.ApprovalID,
	})
	var succeeded atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := DefaultApprovalGate.EvaluateAndGate("muse.job_start", dir, recallArgs); err == nil {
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
		_, err := CallTool("muse.job_start", testExecDecl(map[string]any{
			"argv": []any{"sh", "-c", "echo should-not-run"},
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
		_, err := CallTool("muse.job_start", testExecDecl(map[string]any{
			"argv": []any{"sh", "-c", "echo should-not-run"},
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

	t.Run("closed_jobs_enabled_during_wait_denies_raw_job_start", func(t *testing.T) {
		dir, jm, events := setupAutoExecTestEnv(t)
		_, err := CallTool("muse.job_start", testExecDecl(map[string]any{
			"argv": []any{"sh", "-c", "echo should-not-run"},
		}))
		ae := parseApprovalErr(t, err)
		pend := DefaultApprovalGate.ListPending()

		DefaultApprovalGate.mu.Lock()
		DefaultApprovalGate.policy.ClosedJobs = &ClosedJobsPolicy{Enabled: true}
		DefaultApprovalGate.mu.Unlock()

		res := DefaultApprovalGate.Decide(DecideRequest{ID: ae.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveOnce})
		if !res.OK || res.AutoExecuted || !strings.Contains(res.ExecError, "closed jobs") {
			t.Fatalf("expected closed jobs denial fail-closed, got %+v", res)
		}
		if len(jm.List(dir, "")) != 0 {
			t.Fatal("no raw job should start after closed_jobs enabled")
		}
		waitForEvent(t, events, "state=exec_failed")
	})

	t.Run("closed_job_script_sha256_tampered_and_grant_revoked", func(t *testing.T) {
		dir, jm, events := setupAutoExecTestEnv(t)
		script := filepath.Join(dir, "run.txt")
		orig := []byte("original-payload\n")
		if err := os.WriteFile(script, orig, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(orig)
		goodHash := hex.EncodeToString(sum[:])

		pol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
		pol.ClosedJobs = &ClosedJobsPolicy{
			Enabled:       true,
			DisableGrants: boolP(false),
			Jobs: map[string]ClosedJobTemplate{
				"pinned-ro": {
					Argv:               []string{"cat", "run.txt"},
					Effect:             ClosedJobEffectReadOnly,
					Approval:           ModeAsk,
					AllowGrant:         boolP(true),
					VerifyScriptSHA256: map[string]string{"run.txt": goodHash},
				},
			},
		}
		DefaultApprovalGate.SetPolicyForTest(pol)

		_, err := CallTool("muse.job_run", map[string]any{"name": "pinned-ro"})
		ae := parseApprovalErr(t, err)
		pend := DefaultApprovalGate.ListPending()

		// Tamper pinned file during pending window.
		if err := os.WriteFile(script, []byte("tampered-payload\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := DefaultApprovalGate.Decide(DecideRequest{
			ID:       ae.ApprovalID,
			Nonce:    pend[0].Nonce,
			Decision: DecisionApproveGrant,
			TTL:      "1h",
		})
		if !res.OK || res.AutoExecuted || !strings.Contains(res.ExecError, "sha256 mismatch") {
			t.Fatalf("expected sha256 mismatch fail-closed, got %+v", res)
		}
		if res.GrantID != "" || len(DefaultApprovalGate.ListGrants()) != 0 {
			t.Fatalf("minted grant must be revoked when auto-exec fails, got res=%+v grants=%+v", res, DefaultApprovalGate.ListGrants())
		}
		if len(jm.List(dir, "")) != 0 {
			t.Fatal("tampered closed job must not start")
		}
		waitForEvent(t, events, "state=exec_failed")
	})

	t.Run("restart_clears_saved_args", func(t *testing.T) {
		dir, _, _ := setupAutoExecTestEnv(t)
		_, err := CallTool("muse.job_start", testExecDecl(map[string]any{
			"argv": []any{"sh", "-c", "echo hi"},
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

func TestAutoExecClosedJobRunSuccess(t *testing.T) {
	dir, jm, events := setupAutoExecTestEnv(t)
	script := filepath.Join(dir, "cj.txt")
	content := []byte("cj-ok\n")
	if err := os.WriteFile(script, content, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)

	pol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"mutate-ok": {
				Argv:               []string{"cat", "cj.txt"},
				Effect:             ClosedJobEffectMutating,
				Approval:           ModeAsk,
				VerifyScriptSHA256: map[string]string{"cj.txt": hex.EncodeToString(sum[:])},
			},
		},
	}
	DefaultApprovalGate.SetPolicyForTest(pol)

	_, err := CallTool("muse.job_run", map[string]any{"name": "mutate-ok", "notify_session": "sess-cj-1"})
	ae := parseApprovalErr(t, err)
	pend := DefaultApprovalGate.ListPending()

	res := DefaultApprovalGate.Decide(DecideRequest{
		ID:       ae.ApprovalID,
		Nonce:    pend[0].Nonce,
		Decision: DecisionApproveOnce,
	})
	if !res.OK || !res.AutoExecuted || res.JobID == "" {
		t.Fatalf("expected closed job auto-exec success, got %+v", res)
	}
	waitForEvent(t, events, "state=executing")
	jobEv := waitForEvent(t, events, "[MUSE-JOB-EVENT]")
	if !strings.Contains(jobEv, "status=done") {
		t.Fatalf("unexpected closed job completion event: %q", jobEv)
	}

	if _, ok := jm.Get(res.JobID); !ok {
		t.Fatalf("closed job %s missing from JobManager", res.JobID)
	}
	logRes, lerr := jm.ReadLog(res.JobID, -1, 0, 10)
	if lerr != nil || !strings.Contains(logRes.Content, "cj-ok") {
		t.Fatalf("expected job log to contain cj-ok, got %q err=%v", logRes.Content, lerr)
	}
}
