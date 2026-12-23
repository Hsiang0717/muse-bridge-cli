package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

func TestBuildExecCmdReplaceEnvEnforcesAllowlist(t *testing.T) {
	t.Setenv("MUSE_SECRET_SHOULD_NOT_LEAK", "topsecret")
	cmd, cleanup, err := buildExecCmd(ExecSpec{
		Argv:       []string{"echo", "ok"},
		Env:        filterEnvAllowlist([]string{"MUSE_ALLOWED=yes", "MUSE_SECRET_SHOULD_NOT_LEAK=topsecret"}, []string{"MUSE_ALLOWED"}),
		ReplaceEnv: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "MUSE_SECRET_SHOULD_NOT_LEAK=") {
			t.Fatalf("secret env leaked into cmd.Env: %v", cmd.Env)
		}
	}
	foundAllowed := false
	for _, kv := range cmd.Env {
		if kv == "MUSE_ALLOWED=yes" {
			foundAllowed = true
		}
	}
	if !foundAllowed {
		t.Fatalf("expected MUSE_ALLOWED=yes in cmd.Env, got %v", cmd.Env)
	}
}

func TestDiffPoliciesIncludesClosedJobsTemplates(t *testing.T) {
	oldP := DefaultApprovalPolicy(nil, "")
	oldP.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"keep-change": {Argv: []string{"echo", "a"}, Effect: ClosedJobEffectReadOnly, Approval: ModeAllow},
			"removed":     {Argv: []string{"echo", "r"}, Effect: ClosedJobEffectReadOnly, Approval: ModeAllow},
		},
	}
	newP := DefaultApprovalPolicy(nil, "")
	newP.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"keep-change": {Argv: []string{"echo", "b"}, Effect: ClosedJobEffectReadOnly, Approval: ModeAllow},
			"added":       {Argv: []string{"gofmt", "-w", "."}, Effect: ClosedJobEffectMutating, Approval: ModeAsk},
		},
	}
	diffs := DiffPolicies(oldP, newP)
	seen := map[string]bool{}
	for _, d := range diffs {
		seen[d.Field] = true
	}
	for _, want := range []string{"closed_jobs.jobs.keep-change", "closed_jobs.jobs.removed", "closed_jobs.jobs.added"} {
		if !seen[want] {
			t.Errorf("missing diff item %q; got %+v", want, diffs)
		}
	}
}

func TestApprovalAuditHashChainSurvivesRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	approvalAuditMu.Lock()
	approvalAuditDir = ""
	approvalAuditLastHash = ""
	approvalAuditMu.Unlock()

	RecordApprovalAudit(ApprovalAuditRecord{Event: "decision", Tool: "muse.job_run", Summary: "first"})
	// Simulate daemon restart by clearing in-memory chain state.
	approvalAuditMu.Lock()
	approvalAuditDir = ""
	approvalAuditLastHash = ""
	approvalAuditMu.Unlock()
	RecordApprovalAudit(ApprovalAuditRecord{Event: "decision", Tool: "muse.job_run", Summary: "second"})

	raw, err := os.ReadFile(approvalAuditPath(home))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 audit lines, got %d: %s", len(lines), string(raw))
	}
	var r1, r2 ApprovalAuditRecord
	if err := json.Unmarshal([]byte(lines[0]), &r1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &r2); err != nil {
		t.Fatal(err)
	}
	if r1.Hash == "" || r2.PrevHash != r1.Hash {
		t.Fatalf("hash chain broken across restart: r1.Hash=%q r2.PrevHash=%q", r1.Hash, r2.PrevHash)
	}
}

func TestResolveClosedJobTightenedSlots(t *testing.T) {
	projectRoot := t.TempDir()
	sharedRoot := t.TempDir()
	mediaFile := filepath.Join(sharedRoot, "clip.mp4")
	if err := os.WriteFile(mediaFile, []byte("mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go binary not in PATH")
	}
	binBytes, err := os.ReadFile(goBin)
	if err != nil {
		t.Fatal(err)
	}
	binSum := sha256.Sum256(binBytes)
	goodBinHash := hex.EncodeToString(binSum[:])

	pol := DefaultApprovalPolicy(nil, projectRoot)
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"slots": {
				Argv:            []string{"go", "version", "{{opt_pos}}", "--crf={{crf}}", "{{msg}}", "{{media}}"},
				Effect:          ClosedJobEffectReadOnly,
				Approval:        ModeAllow,
				VerifyBinSHA256: goodBinHash,
				Params: map[string]ClosedJobParam{
					"opt_pos": {Type: "string"},
					"crf":     {Type: "int"},
					"msg":     {Type: "string"},
					"media": {
						Type:           "file",
						AllowedRoots:   []string{sharedRoot},
						AllowedExts:    []string{".mp4"},
						MustExist:      true,
						RejectSymlinks: true,
					},
				},
			},
			"dash-ok": {
				Argv:     []string{"go", "version", "{{arg}}"},
				Effect:   ClosedJobEffectReadOnly,
				Approval: ModeAllow,
				Params: map[string]ClosedJobParam{
					"arg": {Type: "string", AllowLeadingDash: true},
				},
			},
			"bad-bin": {
				Argv:            []string{"go", "version"},
				Effect:          ClosedJobEffectReadOnly,
				Approval:        ModeAllow,
				VerifyBinSHA256: strings.Repeat("0", 64),
			},
		},
	}

	// Optional unset params must be omitted (not "" or "--crf=").
	res, err := ResolveClosedJob(pol, projectRoot, "slots", map[string]any{
		"msg":   "hello",
		"media": mediaFile,
	})
	if err != nil {
		t.Fatalf("unexpected error for external allowed_root + optional params: %v", err)
	}
	if !filepath.IsAbs(res.Argv[0]) {
		t.Fatalf("expected absolute pinned argv[0], got %q", res.Argv[0])
	}
	if len(res.Argv) != 4 || res.Argv[2] != "hello" {
		t.Fatalf("expected unset optional args omitted, got argv=%v", res.Argv)
	}

	// Non-integer float64 must be rejected (no silent truncation).
	if _, err := ResolveClosedJob(pol, projectRoot, "slots", map[string]any{"crf": float64(1.9)}); err == nil {
		t.Fatal("expected rejection for non-integer float 1.9")
	}
	// Exact integer float64 must succeed.
	if _, err := ResolveClosedJob(pol, projectRoot, "slots", map[string]any{"crf": float64(23)}); err != nil {
		t.Fatalf("expected integer float 23 to succeed, got %v", err)
	}
	// Leading '-' in string param rejected by default, allowed when opted in.
	if _, err := ResolveClosedJob(pol, projectRoot, "slots", map[string]any{"msg": "-evil"}); err == nil {
		t.Fatal("expected rejection for leading '-' in string param")
	}
	if _, err := ResolveClosedJob(pol, projectRoot, "dash-ok", map[string]any{"arg": "-v"}); err != nil {
		t.Fatalf("expected leading '-' allowed with AllowLeadingDash, got %v", err)
	}
	// Mismatched verify_bin_sha256 rejected.
	if _, err := ResolveClosedJob(pol, projectRoot, "bad-bin", nil); err == nil || !strings.Contains(err.Error(), "verify_bin_sha256 mismatch") {
		t.Fatalf("expected verify_bin_sha256 mismatch, got %v", err)
	}

	// Intermediate symlink must be rejected when RejectSymlinks=true.
	if runtime.GOOS != "windows" {
		realSub := filepath.Join(sharedRoot, "real_sub")
		linkSub := filepath.Join(sharedRoot, "link_sub")
		if err := os.MkdirAll(realSub, 0o755); err == nil {
			target := filepath.Join(realSub, "v.mp4")
			_ = os.WriteFile(target, []byte("x"), 0o644)
			if serr := os.Symlink(realSub, linkSub); serr == nil {
				if _, err := ResolveClosedJob(pol, projectRoot, "slots", map[string]any{"media": filepath.Join(linkSub, "v.mp4")}); err == nil || !strings.Contains(err.Error(), "symlink") {
					t.Fatalf("expected intermediate symlink rejection, got %v", err)
				}
			}
		}
	}

	// Interpreter inline eval flag (-c) must fail validation.
	valPol := DefaultApprovalPolicy(nil, projectRoot)
	valPol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"eval": {Argv: []string{"python3", "-c", "print(1)"}, Effect: ClosedJobEffectReadOnly},
		},
	}
	raw, _ := json.Marshal(valPol)
	vr := ValidatePolicy(raw, ValidatePolicyOpts{})
	foundEval, foundWarn := false, false
	for _, it := range vr.Issues {
		if it.Code == "forbidden_interpreter_eval" {
			foundEval = true
		}
		if it.Code == "closed_job_interpreter_unpinned" {
			foundWarn = true
		}
	}
	if !foundEval || !foundWarn {
		t.Fatalf("expected forbidden_interpreter_eval and closed_job_interpreter_unpinned, got %+v", vr.Issues)
	}
}

func TestEvaluateAndGateClosedJobSingleResolve(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	SetServeRoot(root)

	script := filepath.Join(root, "run.py")
	content := []byte("print('ok')\n")
	if err := os.WriteFile(script, content, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	goodHash := hex.EncodeToString(sum[:])

	pol := DefaultApprovalPolicy(nil, root)
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"pinned": {
				Argv:               []string{"python3", "run.py"},
				Effect:             ClosedJobEffectReadOnly,
				Approval:           ModeAllow,
				VerifyScriptSHA256: map[string]string{"run.py": goodHash},
			},
		},
	}
	DefaultApprovalGate.SetPolicyForTest(pol)

	res, _, _, err := DefaultApprovalGate.EvaluateAndGateClosedJob(root, map[string]any{"name": "pinned"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || res.Name != "pinned" {
		t.Fatalf("expected resolved closed job, got %+v", res)
	}
}
