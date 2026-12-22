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

	args := testExecDecl(map[string]any{"command": "rm -rf nope.tmp"})
	_, err := CallTool("muse.exec", args)
	if err == nil {
		t.Fatal("destructive exec must require approval")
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

	// Destructive op must refuse timed grant.
	badGrant := DefaultApprovalGate.Decide(DecideRequest{ID: aprErr.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveGrant, TTL: "1h"})
	if badGrant.OK {
		t.Fatal("destructive op must refuse timed grant")
	}

	// First approve_once wins; second decision gets already_decided.
	ok := DefaultApprovalGate.Decide(DecideRequest{ID: aprErr.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionApproveOnce})
	if !ok.OK || ok.Code != "decided" {
		t.Fatalf("approve_once failed: %+v", ok)
	}
	dup := DefaultApprovalGate.Decide(DecideRequest{ID: aprErr.ApprovalID, Nonce: pend[0].Nonce, Decision: DecisionDenyOnce})
	if dup.OK || dup.Code != "already_decided" {
		t.Fatalf("second decision should return already_decided, got %+v", dup)
	}

	// op_hash mismatch must reject consumption.
	mismatch := testExecDecl(map[string]any{"command": "rm -rf other.tmp", "approval_id": aprErr.ApprovalID})
	if _, err := CallTool("muse.exec", mismatch); err == nil || !strings.Contains(err.Error(), "op_hash") {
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
			if err := DefaultApprovalGate.EvaluateAndGate("muse.exec", dir, args); err == nil {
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
	pol.Tools["muse.job_list"] = ToolOverride{Exposure: ExposureHidden}
	DefaultApprovalGate.SetPolicyForTest(pol)

	// Hidden tool omitted from ToolDefs and blocked from CallTool.
	for _, td := range ToolDefs() {
		if m, ok := td.(map[string]any); ok && m["name"] == "muse.job_list" {
			t.Fatal("hidden tool must not appear in ToolDefs")
		}
	}
	if _, err := CallTool("muse.job_list", map[string]any{}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("hidden tool call must return unknown tool, got %v", err)
	}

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
	if _, err := CallTool("muse.job_status", map[string]any{"job_id": "job-aabb1122", "project": "b"}); err == nil {
		t.Fatal("cross-project job_status must be blocked")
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
