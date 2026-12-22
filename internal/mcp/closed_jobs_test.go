package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func boolP(b bool) *bool { return &b }

func TestValidateClosedJobsPolicy(t *testing.T) {
	pol := DefaultApprovalPolicy(nil, "")
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"bad-shell": {
				Argv:   []string{"pwsh", "-Command", "ls"},
				Effect: ClosedJobEffectReadOnly,
			},
			"bad-bat": {
				Argv:   []string{"scripts/run.bat"},
				Effect: ClosedJobEffectReadOnly,
			},
			"bad-flag": {
				Argv:   []string{"rg", "--{{flag}}", "foo"},
				Effect: ClosedJobEffectReadOnly,
				Params: map[string]ClosedJobParam{
					"flag": {Type: "string"},
				},
			},
			"bad-mutating-allow": {
				Argv:     []string{"gofmt", "-w", "."},
				Effect:   ClosedJobEffectMutating,
				Approval: ModeAllow,
			},
		},
	}
	raw, _ := json.Marshal(pol)
	res := ValidatePolicy(raw, ValidatePolicyOpts{})
	if !res.HasErrors() {
		t.Fatal("expected validation errors for invalid closed jobs")
	}
	codes := map[string]bool{}
	for _, it := range res.Issues {
		codes[it.Code] = true
	}
	for _, want := range []string{"forbidden_shell_binary", "placeholder_in_flag", "mutating_job_allow_forbidden"} {
		if !codes[want] {
			t.Errorf("missing expected error code %q; got %+v", want, res.Issues)
		}
	}
}

func TestResolveClosedJobValidationAndSHA256(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "internal")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(sub, "a.go")
	if err := os.WriteFile(goFile, []byte("package internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(root, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scriptContent := []byte("print('ok')\n")
	scriptFile := filepath.Join(root, "tool.py")
	if err := os.WriteFile(scriptFile, scriptContent, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(scriptContent)
	goodHash := hex.EncodeToString(sum[:])

	pol := DefaultApprovalPolicy(nil, "")
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"fmt": {
				Argv:   []string{"gofmt", "-w", "--", "{{target}}"},
				Effect: ClosedJobEffectMutating,
				Params: map[string]ClosedJobParam{
					"target": {
						Type:            "file",
						Required:        true,
						AllowedRoots:    []string{"${PROJECT_ROOT}/internal"},
						AllowedExts:     []string{".go"},
						MustExist:       true,
						RejectSymlinks:  true,
						RejectSensitive: boolP(true),
					},
				},
			},
			"pinned": {
				Argv:               []string{"python3", "tool.py"},
				Effect:             ClosedJobEffectReadOnly,
				Approval:           ModeAllow,
				VerifyScriptSHA256: map[string]string{"tool.py": goodHash},
			},
		},
	}

	// Valid resolution
	res, err := ResolveClosedJob(pol, root, "fmt", map[string]any{"target": "internal/a.go"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Approval != ModeAsk {
		t.Fatalf("mutating job approval = %q, want ask", res.Approval)
	}
	if res.AllowGrant {
		t.Fatal("mutating job in closed mode must not allow grant")
	}

	// Reject argument injection
	if _, err := ResolveClosedJob(pol, root, "fmt", map[string]any{"target": "--exec=evil"}); err == nil {
		t.Fatal("expected rejection for leading '-' flag injection")
	}
	// Reject path traversal
	if _, err := ResolveClosedJob(pol, root, "fmt", map[string]any{"target": "../outside.go"}); err == nil {
		t.Fatal("expected rejection for path traversal")
	}
	// Reject outside allowed_roots / sensitive file
	if _, err := ResolveClosedJob(pol, root, "fmt", map[string]any{"target": ".env"}); err == nil {
		t.Fatal("expected rejection for sensitive .env outside allowed_roots")
	}
	// Reject unknown param
	if _, err := ResolveClosedJob(pol, root, "fmt", map[string]any{"target": "internal/a.go", "extra": "x"}); err == nil {
		t.Fatal("expected rejection for unknown parameter")
	}

	// Verify pinned script SHA-256 passes, then fails after modification
	if _, err := ResolveClosedJob(pol, root, "pinned", nil); err != nil {
		t.Fatalf("pinned job failed unexpectedly: %v", err)
	}
	_ = os.WriteFile(scriptFile, []byte("print('tampered')\n"), 0o644)
	if _, err := ResolveClosedJob(pol, root, "pinned", nil); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch after tampering, got %v", err)
	}
}

func TestClosedJobsGateDeniesRawExecGrantsAndPause(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	SetServeRoot(root)

	pol := DefaultApprovalPolicy(nil, root)
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"check": {
				Argv:     []string{"go", "version"},
				Effect:   ClosedJobEffectReadOnly,
				Approval: ModeAllow,
			},
		},
	}
	DefaultApprovalGate.SetPolicyForTest(pol)
	DefaultApprovalGate.SetTUIOnlineForTest(true)
	t.Cleanup(func() { DefaultApprovalGate.ClearTUIOnlineOverride() })

	// Raw exec and job_start must be hidden AND hard-denied.
	if DefaultApprovalGate.IsToolExposed("muse.exec") || DefaultApprovalGate.IsToolExposed("muse.job_start") {
		t.Fatal("muse.exec / muse.job_start must be hidden in closed jobs mode")
	}
	out := func() EvalOutcome {
		DefaultApprovalGate.mu.Lock()
		defer DefaultApprovalGate.mu.Unlock()
		return DefaultApprovalGate.evaluateLocked("muse.exec", root, map[string]any{
			"command": "echo hi", "reason": "test", "scope": "test", "risk": "low", "expected": "hi",
		})
	}()
	if out.Mode != ModeDeny || out.RuleID != "closed_jobs.raw_exec_denied" {
		t.Fatalf("raw exec outcome = %+v, want deny/closed_jobs.raw_exec_denied", out)
	}

	// Non-read-only herdr.hc defaults to deny.
	hcOut := func() EvalOutcome {
		DefaultApprovalGate.mu.Lock()
		defer DefaultApprovalGate.mu.Unlock()
		return DefaultApprovalGate.evaluateLocked("herdr.hc", root, map[string]any{"args": []any{"send", "t1", "hi"}})
	}()
	if hcOut.Mode != ModeDeny {
		t.Fatalf("herdr.hc send outcome = %+v, want deny", hcOut)
	}

	// Write requires single-use approval even with pause enabled.
	if err := DefaultApprovalGate.SetMode("", 30, nil); err != nil {
		t.Fatal(err)
	}
	err := DefaultApprovalGate.EvaluateAndGate("muse.write", root, map[string]any{"path": "a.txt", "content": "hi"})
	if err == nil || !strings.Contains(err.Error(), "approval_required") {
		t.Fatalf("expected approval_required for write even when paused, got %v", err)
	}
	var ae ApprovalError
	if json.Unmarshal([]byte(err.Error()), &ae) != nil {
		t.Fatalf("bad approval error: %v", err)
	}
	pend := DefaultApprovalGate.ListPending()
	if len(pend) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(pend))
	}
	// Timed grant decision MUST be rejected in closed jobs mode.
	dr := DefaultApprovalGate.Decide(DecideRequest{
		ID: pend[0].ID, Nonce: pend[0].Nonce, Decision: DecisionApproveGrant, TTL: "1h",
	})
	if dr.OK || dr.Code != "invalid" {
		t.Fatalf("expected DecisionApproveGrant to be rejected, got %+v", dr)
	}
}

func TestHashMismatchDeniesExecAndJobRun(t *testing.T) {
	root := t.TempDir()
	pol := DefaultApprovalPolicy(nil, root)
	DefaultApprovalGate.SetPolicyForTest(pol)
	DefaultApprovalGate.mu.Lock()
	DefaultApprovalGate.policyStatus = "hash_mismatch"
	out := DefaultApprovalGate.evaluateLocked("muse.exec", root, map[string]any{
		"command": "go version", "reason": "test", "scope": "test", "risk": "low", "expected": "ok",
	})
	runOut := DefaultApprovalGate.evaluateLocked("muse.job_run", root, map[string]any{"name": "x"})
	DefaultApprovalGate.mu.Unlock()
	if out.Mode != ModeDeny || out.RuleID != "gate.locked_exec_deny" {
		t.Fatalf("exec on hash_mismatch = %+v, want deny", out)
	}
	if runOut.Mode != ModeDeny || runOut.RuleID != "gate.locked_exec_deny" {
		t.Fatalf("job_run on hash_mismatch = %+v, want deny", runOut)
	}
}

func TestToolJobListScopedToProject(t *testing.T) {
	dir := t.TempDir()
	jm := NewJobManager(dir)
	old := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() { DefaultJobManager = old })

	now := time.Now()
	done := make(chan struct{})
	close(done)
	jm.mu.Lock()
	jm.jobs["job-aaaa"] = &managedJob{id: "job-aaaa", projectRoot: filepath.Join(dir, "p1"), status: "done", startedAt: now, finishedAt: now, doneCh: done}
	jm.jobs["job-bbbb"] = &managedJob{id: "job-bbbb", projectRoot: filepath.Join(dir, "p2"), status: "done", startedAt: now, finishedAt: now, doneCh: done}
	jm.mu.Unlock()

	raw, err := toolJobList(filepath.Join(dir, "p1"), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Jobs []JobSnapshot `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Jobs) != 1 || resp.Jobs[0].JobID != "job-aaaa" {
		t.Fatalf("expected only p1 job, got %+v", resp.Jobs)
	}
}

func TestHandleAdminJobKillAndMetadataPersistence(t *testing.T) {
	dir := t.TempDir()
	jm := NewJobManager(dir)
	old := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() { DefaultJobManager = old })

	SetAdminToken("0123456789abcdef0123456789abcdef")
	t.Cleanup(func() { SetAdminToken("") })

	now := time.Now()
	done := make(chan struct{})
	close(done)
	jm.mu.Lock()
	jm.jobs["job-abcd1234"] = &managedJob{
		id:          "job-abcd1234",
		label:       "closed-test",
		jobName:     "go-test",
		params:      map[string]string{"pkg": "internal/mcp"},
		cwd:         dir,
		policyHash:  "deadbeef",
		approvalID:  "apr-123",
		opHash:      "cafebabe",
		projectRoot: dir,
		status:      "done",
		startedAt:   now,
		finishedAt:  now,
		logPath:     filepath.Join(dir, "job-abcd1234.log"),
		doneCh:      done,
	}
	jm.mu.Unlock()
	jm.save()

	// Verify persistence across reload preserves closed-job metadata.
	jm2 := NewJobManager(dir)
	snap, ok := jm2.Get("job-abcd1234")
	if !ok || snap.JobName != "go-test" || snap.Params["pkg"] != "internal/mcp" || snap.ApprovalID != "apr-123" || snap.PolicyHash != "deadbeef" {
		t.Fatalf("reloaded job metadata mismatch: ok=%v snap=%+v", ok, snap)
	}

	// Verify POST /admin/jobs/{id}/kill returns already_finished on completed job.
	req := httptest.NewRequest(http.MethodPost, "/admin/jobs/job-abcd1234/kill", nil)
	req.Host = "127.0.0.1:8766"
	req.Header.Set("Authorization", "Bearer 0123456789abcdef0123456789abcdef")
	rec := httptest.NewRecorder()
	HandleAdminJobKill(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK      bool   `json:"ok"`
		Outcome string `json:"outcome"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK || resp.Outcome != "already_finished" {
		t.Fatalf("unexpected kill response: %+v err=%v", resp, err)
	}

	// Verify jobs.json is hard-blocked in config.security.
	if !cfg.IsHardBlockedControlOrTokenPath(filepath.Join(dir, "jobs.json")) {
		t.Fatal("jobs.json must be hard-blocked")
	}
}
