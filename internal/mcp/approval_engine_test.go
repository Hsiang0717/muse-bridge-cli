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

func TestApprovalGateStateMachineNonceAndRace(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	args := map[string]any{"path": "demo.txt", "content": "hello"}
	// Force write=ask so muse.write exercises the re-call (StateApprovedOnce) flow.
	pol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	pol.Categories.Write = ModeAsk
	DefaultApprovalGate.SetPolicyForTest(pol)

	_, err := CallTool("muse.write", args)
	if err == nil {
		t.Fatal("write=ask must require approval")
	}
	var aprErr ApprovalError
	if jerr := json.Unmarshal([]byte(err.Error()), &aprErr); jerr != nil {
		t.Fatalf("expected structured ApprovalError JSON, got %q", err.Error())
	}
	if aprErr.Code != "approval_required" || aprErr.ApprovalID == "" {
		t.Fatalf("unexpected approval error: %+v", aprErr)
	}
	// Nonce must NEVER appear in MCP error output.
	if strings.Contains(strings.ToLower(err.Error()), "nonce") {
		t.Fatalf("nonce leaked to MCP caller: %s", err.Error())
	}

	pend := DefaultApprovalGate.ListPending()
	if len(pend) != 1 || pend[0].Nonce == "" {
		t.Fatalf("expected 1 pending item with nonce on admin channel, got %+v", pend)
	}

	// Wrong nonce rejected.
	bad := DefaultApprovalGate.Decide(DecideRequest{ID: aprErr.ApprovalID, Nonce: "wrong", Decision: DecisionApproveOnce})
	if bad.OK {
		t.Fatal("wrong nonce must fail")
	}

	// Destructive exec must refuse timed grant.
	execArgs := testExecDecl(map[string]any{"command": "rm -rf nope.tmp"})
	_, execErr := CallTool("muse.exec", execArgs)
	var execAprErr ApprovalError
	if execErr == nil || json.Unmarshal([]byte(execErr.Error()), &execAprErr) != nil {
		t.Fatalf("destructive exec must require approval, got %v", execErr)
	}
	var execNonce string
	for _, p := range DefaultApprovalGate.ListPending() {
		if p.ID == execAprErr.ApprovalID {
			execNonce = p.Nonce
		}
	}
	badGrant := DefaultApprovalGate.Decide(DecideRequest{ID: execAprErr.ApprovalID, Nonce: execNonce, Decision: DecisionApproveGrant, TTL: "1h"})
	if badGrant.OK {
		t.Fatal("destructive op must refuse timed grant")
	}

	// First approve_once wins; second decision gets already_decided.
	ok := DefaultApprovalGate.Decide(DecideRequest{ID: aprErr.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveOnce})
	if !ok.OK || ok.Code != "decided" {
		t.Fatalf("approve_once failed: %+v", ok)
	}
	if ok.AutoExecuted {
		t.Fatal("muse.write must stay on re-call flow, not auto-execute")
	}
	dup := DefaultApprovalGate.Decide(DecideRequest{ID: aprErr.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionDenyOnce})
	if dup.OK || dup.Code != "already_decided" {
		t.Fatalf("second decision should return already_decided, got %+v", dup)
	}

	// op_hash mismatch must reject consumption.
	mismatch := map[string]any{"path": "other.txt", "content": "hello", "approval_id": aprErr.ApprovalID}
	if _, err := CallTool("muse.write", mismatch); err == nil || !strings.Contains(err.Error(), "op_hash") {
		t.Fatalf("expected op_hash mismatch error, got %v", err)
	}

	// Concurrent double consumption: exactly one goroutine succeeds.
	args["approval_id"] = aprErr.ApprovalID
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := DefaultApprovalGate.EvaluateAndGate("muse.write", dir, args); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 atomic consumption, got %d", wins.Load())
	}
}

func TestApprovalGateBatchPreFlightAndMixedEscalation(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	// Sub-op approval_id forbidden.
	_, err := CallTool("muse.batch", map[string]any{
		"ops": []any{
			map[string]any{"tool": "muse.read", "args": map[string]any{"path": "a.txt", "approval_id": "apr-123"}},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "sub-op approval_id") {
		t.Fatalf("expected sub-op approval_id rejection, got %v", err)
	}

	// Mixed write + auto-allowed exec must escalate entire batch to ask without writing.
	sentinel := filepath.Join(dir, "mixed.txt")
	_, err = CallTool("muse.batch", map[string]any{
		"ops": []any{
			map[string]any{"tool": "muse.write", "args": map[string]any{"path": "mixed.txt", "content": "hi"}},
			map[string]any{"tool": "muse.exec", "args": testExecDecl(map[string]any{"command": "echo ok"})},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "approval_required") {
		t.Fatalf("expected mixed batch approval_required, got %v", err)
	}
	if _, serr := os.Stat(sentinel); !os.IsNotExist(serr) {
		t.Fatal("mixed batch must not write before approval")
	}
}

func TestApprovalGateJobIsolationHerdrHiddenAndPolicyDeny(t *testing.T) {
	base := t.TempDir()
	projA := filepath.Join(base, "a")
	projB := filepath.Join(base, "b")
	_ = os.MkdirAll(projA, 0o755)
	_ = os.MkdirAll(projB, 0o755)
	withTempConfig(t, projA)
	cfg.MutateForTest(func(c *cfg.Config) {
		c.Projects = []cfg.Project{{Name: "a", Path: projA}, {Name: "b", Path: projB}}
	})
	withServeRoot(t, projA)
	pol := DefaultApprovalPolicy([]cfg.Project{{Name: "a", Path: projA}, {Name: "b", Path: projB}}, projA)
	pol.Tools["muse.job"] = ToolOverride{Exposure: ExposureHidden}
	DefaultApprovalGate.SetPolicyForTest(pol)

	// Hidden tool omitted from ToolDefs and blocked from CallTool.
	for _, td := range ToolDefs() {
		if m, ok := td.(map[string]any); ok && m["name"] == "muse.job" {
			t.Fatal("hidden tool must not appear in ToolDefs")
		}
	}
	if _, err := CallTool("muse.job", map[string]any{"action": "list"}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("hidden tool call must return unknown tool, got %v", err)
	}

	// Re-expose muse.job to test cross-project isolation and action classification.
	delete(pol.Tools, "muse.job")
	DefaultApprovalGate.SetPolicyForTest(pol)

	// Cross-project job isolation using isolated job store dir restored after test.
	jm := DefaultJobManager
	jm.mu.Lock()
	prevLogDir, prevLoadedDir := jm.logDir, jm.loadedDir
	jm.mu.Unlock()
	t.Cleanup(func() {
		jm.mu.Lock()
		delete(jm.jobs, "job-aabb1122")
		jm.logDir = prevLogDir
		jm.loadedDir = prevLoadedDir
		jm.mu.Unlock()
	})
	jm.Init(t.TempDir())
	jm.jobs["job-aabb1122"] = &managedJob{
		id: "job-aabb1122", projectRoot: projA, status: "done",
		startedAt: time.Now(), finishedAt: time.Now(), doneCh: make(chan struct{}),
	}
	if _, err := CallTool("muse.job", map[string]any{"action": "status", "job_id": "job-aabb1122", "project": "b"}); err == nil {
		t.Fatal("cross-project muse.job status must be blocked")
	}

	// Herdr read-only allowlist vs attach / leading flag / stdin.
	if !isHerdrReadOnly([]string{"ls"}, "") || !isHerdrReadOnly([]string{"server", "status"}, "") {
		t.Fatal("expected herdr read-only allowlist to accept ls and server status")
	}
	if isHerdrReadOnly([]string{"--json", "ls"}, "") || isHerdrReadOnly([]string{"read", "t1"}, "stdin") || isHerdrReadOnly([]string{"send", "t1", "hi"}, "") {
		t.Fatal("herdr flags/stdin/send must NOT be read-only")
	}
	if !hasHerdrAttach([]string{"--json", "ATTACH", "t1"}) {
		t.Fatal("case-insensitive attach with leading flag must be caught")
	}

	// Policy file write hard-denied with sanitized summary.
	_, err := CallTool("muse.write", map[string]any{"path": "approval-policy.json", "content": "{}"})
	if err == nil || !strings.Contains(err.Error(), "approval_denied") || !strings.Contains(err.Error(), "policy_summary") {
		t.Fatalf("expected sanitized approval_denied for policy write, got %v", err)
	}
}

func TestMergedJobAndExposureGating(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	prevLookPath := lookPathHC
	t.Cleanup(func() { lookPathHC = prevLookPath })

	pol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	DefaultApprovalGate.SetPolicyForTest(pol)

	// Closed jobs disabled & unsealed: job_templates and job_run hidden, job_draft exposed.
	if DefaultApprovalGate.IsToolExposed("muse.job_templates") || DefaultApprovalGate.IsToolExposed("muse.job_run") {
		t.Fatal("muse.job_templates and muse.job_run must be hidden when closed jobs disabled and unsealed")
	}
	if !DefaultApprovalGate.IsToolExposed("muse.job_draft") {
		t.Fatal("muse.job_draft must remain exposed so users/agents can co-edit drafts")
	}

	// herdr.hc hidden when hc not on PATH (default policy has unset Exposure).
	lookPathHC = func() (string, error) { return "", os.ErrNotExist }
	if DefaultApprovalGate.IsToolExposed("herdr.hc") {
		t.Fatal("herdr.hc must be hidden when hc binary is absent and exposure is unset")
	}
	// herdr.hc exposed when hc IS on PATH.
	lookPathHC = func() (string, error) { return "/usr/local/bin/hc", nil }
	if !DefaultApprovalGate.IsToolExposed("herdr.hc") {
		t.Fatal("herdr.hc must be exposed when hc binary is present")
	}
	// Explicit ExposureExposed overrides absent hc binary.
	lookPathHC = func() (string, error) { return "", os.ErrNotExist }
	ov := pol.Tools["herdr.hc"]
	ov.Exposure = ExposureExposed
	pol.Tools["herdr.hc"] = ov
	DefaultApprovalGate.SetPolicyForTest(pol)
	if !DefaultApprovalGate.IsToolExposed("herdr.hc") {
		t.Fatal("herdr.hc with explicit exposure=exposed must stay exposed even when hc absent")
	}

	// Enabled closed jobs exposes job_templates and job_run.
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"check": {Argv: []string{"go", "version"}, Effect: ClosedJobEffectReadOnly, Approval: ModeAllow},
		},
	}
	DefaultApprovalGate.SetPolicyForTest(pol)
	if !DefaultApprovalGate.IsToolExposed("muse.job_templates") || !DefaultApprovalGate.IsToolExposed("muse.job_run") {
		t.Fatal("muse.job_templates and muse.job_run must be exposed when closed jobs enabled")
	}

	// Unknown or removed tools must fail closed before reaching the approval gate.
	for _, unknown := range []string{"muse.job_list", "muse.job_kill", "muse.job_draft_set", "muse.nonexistent"} {
		if DefaultApprovalGate.IsToolExposed(unknown) {
			t.Fatalf("unknown/removed tool %q must not be exposed", unknown)
		}
		if _, err := CallTool(unknown, map[string]any{}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Fatalf("CallTool(%q) err = %v, want unknown tool error", unknown, err)
		}
	}
	if pend := DefaultApprovalGate.ListPending(); len(pend) != 0 {
		t.Fatalf("unknown tool calls must not enqueue pending approvals, got %d", len(pend))
	}

	// Action-aware security classification for muse.job and muse.job_draft.
	DefaultApprovalGate.mu.Lock()
	readOut := DefaultApprovalGate.evaluateLocked("muse.job", dir, map[string]any{"action": "list"})
	statusOut := DefaultApprovalGate.evaluateLocked("muse.job", dir, map[string]any{"action": "status", "job_id": "j1"})
	logOut := DefaultApprovalGate.evaluateLocked("muse.job", dir, map[string]any{"action": "read", "job_id": "j1"})
	killOut := DefaultApprovalGate.evaluateLocked("muse.job", dir, map[string]any{"action": "kill", "job_id": "j1"})
	badJobOut := DefaultApprovalGate.evaluateLocked("muse.job", dir, map[string]any{"action": "unknown"})
	emptyJobOut := DefaultApprovalGate.evaluateLocked("muse.job", dir, map[string]any{})
	draftGetOut := DefaultApprovalGate.evaluateLocked("muse.job_draft", dir, map[string]any{"action": "get"})
	draftSetOut := DefaultApprovalGate.evaluateLocked("muse.job_draft", dir, map[string]any{"action": "set"})
	badDraftOut := DefaultApprovalGate.evaluateLocked("muse.job_draft", dir, map[string]any{"action": "delete"})
	DefaultApprovalGate.mu.Unlock()

	for name, out := range map[string]EvalOutcome{"list": readOut, "status": statusOut, "read": logOut} {
		if out.Category != "job_read" || out.Risk != RiskSafe || out.Mode != ModeAllow {
			t.Fatalf("muse.job %s unexpected outcome: %+v", name, out)
		}
	}
	if killOut.Category != "job" || killOut.Risk != RiskHighRisk || killOut.Mode != ModeAsk || killOut.AllowGrant || killOut.AllowPersistent {
		t.Fatalf("muse.job kill unexpected outcome: %+v", killOut)
	}
	if badJobOut.Mode != ModeDeny || badJobOut.RuleID != "job.invalid_action" || emptyJobOut.Mode != ModeDeny {
		t.Fatalf("muse.job invalid/empty action must deny: bad=%+v empty=%+v", badJobOut, emptyJobOut)
	}
	if draftGetOut.Category != "job_read" || draftGetOut.Risk != RiskSafe || draftGetOut.Mode != ModeAllow {
		t.Fatalf("muse.job_draft get unexpected outcome: %+v", draftGetOut)
	}
	if draftSetOut.Category != "job" || draftSetOut.Risk != RiskNormal || draftSetOut.Mode != ModeAllow {
		t.Fatalf("muse.job_draft set unexpected outcome: %+v", draftSetOut)
	}
	if badDraftOut.Mode != ModeDeny || badDraftOut.RuleID != "job_draft.invalid_action" {
		t.Fatalf("muse.job_draft invalid action must deny: %+v", badDraftOut)
	}
}

func TestApprovalGatePostDecisionAndExpiryNotify(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	type captured struct {
		project string
		session string
		text    string
	}
	ch := make(chan captured, 8)
	DefaultApprovalGate.SetNotifyForTest(func(projectRoot, sessionTarget, text string) error {
		ch <- captured{project: projectRoot, session: sessionTarget, text: text}
		return nil
	})
	t.Cleanup(func() { DefaultApprovalGate.SetNotifyForTest(nil) })

	waitEvent := func(wantSub string) captured {
		t.Helper()
		select {
		case ev := <-ch:
			if !strings.Contains(ev.text, wantSub) {
				t.Fatalf("notify text %q missing %q", ev.text, wantSub)
			}
			return ev
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for notify event containing %q", wantSub)
			return captured{}
		}
	}

	// Non-exec tool schema exposes optional notify_session.
	foundReadNotify := false
	for _, td := range ToolDefs() {
		m, _ := td.(map[string]any)
		if m["name"] == "muse.read" {
			schema, _ := m["inputSchema"].(map[string]any)
			props, _ := schema["properties"].(map[string]any)
			if _, ok := props["notify_session"]; ok {
				foundReadNotify = true
			}
		}
	}
	if !foundReadNotify {
		t.Fatal("muse.read ToolDef missing optional notify_session")
	}

	// 1. Approve on non-auto-exec tool (muse.write with write=ask) emits state=approved_once and NO nonce.
	pol := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	pol.Categories.Write = ModeAsk
	DefaultApprovalGate.SetPolicyForTest(pol)

	args1 := map[string]any{"path": "approve.txt", "content": "ok", "notify_session": "sess-target-1"}
	_, err := CallTool("muse.write", args1)
	var e1 ApprovalError
	if err == nil || json.Unmarshal([]byte(err.Error()), &e1) != nil {
		t.Fatalf("expected approval_required, got %v", err)
	}
	p1 := DefaultApprovalGate.ListPending()[0]
	res1 := DefaultApprovalGate.Decide(DecideRequest{ID: e1.ApprovalID, Nonce: p1.Nonce, Decision: DecisionApproveOnce})
	if !res1.OK || res1.AutoExecuted {
		t.Fatalf("decide approve failed or unexpectedly auto-executed: %+v", res1)
	}
	ev1 := waitEvent("state=approved_once")
	if ev1.session != "sess-target-1" {
		t.Fatalf("notify session = %q, want sess-target-1", ev1.session)
	}
	if !strings.Contains(ev1.text, "[MUSE-APPROVAL-EVENT]") || !strings.Contains(ev1.text, "approval_id="+e1.ApprovalID) {
		t.Fatalf("unexpected approve notify text: %q", ev1.text)
	}
	if strings.Contains(ev1.text, p1.Nonce) || strings.Contains(strings.ToLower(ev1.text), "nonce") {
		t.Fatalf("nonce leaked in approval event: %q", ev1.text)
	}

	// 2. Deny emits [MUSE-APPROVAL-EVENT] with state=denied and NO nonce.
	args2 := testExecDecl(map[string]any{"command": "rm -rf deny.tmp", "notify_session": "sess-target-2"})
	_, err = CallTool("muse.exec", args2)
	var e2 ApprovalError
	if err == nil || json.Unmarshal([]byte(err.Error()), &e2) != nil {
		t.Fatalf("expected approval_required, got %v", err)
	}
	p2 := DefaultApprovalGate.ListPending()[0]
	res2 := DefaultApprovalGate.Decide(DecideRequest{ID: e2.ApprovalID, Nonce: p2.Nonce, Decision: DecisionDenyOnce})
	if !res2.OK {
		t.Fatalf("decide deny failed: %+v", res2)
	}
	ev2 := waitEvent("state=denied")
	if ev2.session != "sess-target-2" || strings.Contains(ev2.text, p2.Nonce) || strings.Contains(strings.ToLower(ev2.text), "nonce") {
		t.Fatalf("unexpected deny notify event: %+v", ev2)
	}

	// 3. Expired pending approval emits [MUSE-APPROVAL-EVENT] with state=expired and NO nonce.
	args3 := testExecDecl(map[string]any{"command": "rm -rf expire.tmp", "notify_session": "sess-target-3"})
	_, err = CallTool("muse.exec", args3)
	var e3 ApprovalError
	if err == nil || json.Unmarshal([]byte(err.Error()), &e3) != nil {
		t.Fatalf("expected approval_required, got %v", err)
	}
	var nonce3 string
	DefaultApprovalGate.mu.Lock()
	p3 := DefaultApprovalGate.pending[e3.ApprovalID]
	nonce3 = p3.Nonce
	p3.ExpiresAt = time.Now().Add(-time.Second)
	DefaultApprovalGate.mu.Unlock()
	_ = DefaultApprovalGate.ListPending()
	ev3 := waitEvent("state=expired")
	if ev3.session != "sess-target-3" || strings.Contains(ev3.text, nonce3) || strings.Contains(strings.ToLower(ev3.text), "nonce") {
		t.Fatalf("unexpected expired notify event: %+v", ev3)
	}
}
