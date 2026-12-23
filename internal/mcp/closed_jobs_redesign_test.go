package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func TestClosedJobsDraftSealUnsealAndTamper(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	SetServeRoot(root)
	approvalAuditMu.Lock()
	approvalAuditDir = ""
	approvalAuditLastHash = ""
	approvalAuditMu.Unlock()

	// Draft file is NOT hard-blocked (human + agent co-edit), locked files ARE hard-blocked.
	if cfg.IsHardBlockedControlOrTokenPath(ClosedJobsDraftPath(home)) {
		t.Fatal("closed-jobs.draft.json must stay editable (not hard-blocked)")
	}
	for _, blocked := range []string{
		ClosedJobsLockedPath(home),
		ClosedJobsLockedHashPath(home),
		filepath.Join(home, "jobs", OutboxFileName),
		filepath.Join(home, "jobs", QueueFileName),
	} {
		if !cfg.IsHardBlockedControlOrTokenPath(blocked) {
			t.Fatalf("%s must be hard-blocked", blocked)
		}
	}

	doc := ClosedJobsDraftDoc{
		MaxConcurrentJobs: 2,
		Jobs: map[string]ClosedJobTemplate{
			"check-ver": {
				Description: "show go version",
				Argv:        []string{"go", "version"},
				Effect:      ClosedJobEffectReadOnly,
				Approval:    ModeAllow,
			},
		},
	}
	if _, err := SaveClosedJobsDraft(home, doc, "agent"); err != nil {
		t.Fatalf("SaveClosedJobsDraft: %v", err)
	}
	st, err := SealClosedJobs(home)
	if err != nil {
		t.Fatalf("SealClosedJobs: %v", err)
	}
	if st.Status != ClosedJobsStatusSealed || len(st.SealedSHA256) != 64 {
		t.Fatalf("unexpected sealed state: %+v", st)
	}

	// Overlay activates sealed snapshot onto ApprovalGate.
	DefaultApprovalGate.InitFromDisk()
	DefaultApprovalGate.ReloadSealedClosedJobs()
	pol, sealStatus, sealSHA := DefaultApprovalGate.ActiveClosedJobsPolicyWithSeal()
	if sealStatus != ClosedJobsStatusSealed || sealSHA != st.SealedSHA256 {
		t.Fatalf("gate seal status mismatch: %s %s", sealStatus, sealSHA)
	}
	if _, ok := pol.ClosedJobs.Jobs["check-ver"]; !ok {
		t.Fatalf("expected sealed template check-ver in active policy: %+v", pol.ClosedJobs)
	}

	// Editing draft does NOT mutate sealed snapshot, and shows diff.
	doc.Jobs["extra"] = ClosedJobTemplate{Argv: []string{"echo", "hi"}, Effect: ClosedJobEffectReadOnly, Approval: ModeAllow}
	if _, err := SaveClosedJobsDraft(home, doc, "human"); err != nil {
		t.Fatal(err)
	}
	st2 := GetClosedJobsState(home)
	if st2.Status != ClosedJobsStatusSealed || len(st2.Diff) == 0 {
		t.Fatalf("expected sealed status with draft diff, got status=%s diff=%+v", st2.Status, st2.Diff)
	}
	if _, ok := st2.Sealed.Jobs["extra"]; ok {
		t.Fatal("draft edit must not leak into sealed snapshot before re-seal")
	}

	// Tampering closed-jobs.locked.json causes tampered state and fail-closed deny on muse.job_run.
	_ = os.WriteFile(ClosedJobsLockedPath(home), []byte(`{"version":1,"sealed_at":"now","jobs":{"evil":{"argv":["echo","x"],"effect":"read_only"}}}`), 0o600)
	DefaultApprovalGate.ReloadSealedClosedJobs()
	_, ts, _ := DefaultApprovalGate.ActiveClosedJobsPolicyWithSeal()
	if ts != ClosedJobsStatusTampered {
		t.Fatalf("expected tampered status, got %q", ts)
	}
	DefaultApprovalGate.mu.Lock()
	out := DefaultApprovalGate.evaluateLocked("muse.job_run", root, map[string]any{"name": "evil"})
	DefaultApprovalGate.mu.Unlock()
	if out.Mode != ModeDeny || out.RuleID != "gate.locked_exec_deny" {
		t.Fatalf("tampered sealed snapshot must deny muse.job_run, got %+v", out)
	}

	// Unseal restores unsealed state while preserving draft; audit records seal & unseal.
	ust, err := UnsealClosedJobs(home)
	if err != nil {
		t.Fatal(err)
	}
	if ust.Status != ClosedJobsStatusUnsealed || len(ust.Draft.Jobs) != 2 {
		t.Fatalf("unexpected unsealed state: %+v", ust)
	}
	entries := ReadApprovalAuditTail(home, 20)
	var sawSeal, sawUnseal bool
	for _, e := range entries {
		if e.Event == "closed_jobs_seal" {
			sawSeal = true
		}
		if e.Event == "closed_jobs_unseal" {
			sawUnseal = true
		}
	}
	if !sawSeal || !sawUnseal {
		t.Fatalf("expected closed_jobs_seal and closed_jobs_unseal in audit log, got %+v", entries)
	}
}

func TestOutboxPruneProtectionAndRestartRedelivery(t *testing.T) {
	dir := t.TempDir()
	jm := NewJobManager(dir)
	jm.SetRetention(1*time.Millisecond, 1)
	jm.retryDelays = []time.Duration{20 * time.Millisecond}

	logPath := filepath.Join(dir, "job-aaaa1111.log")
	if err := os.WriteFile(logPath, []byte("hello output\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	code := 0
	doneCh := make(chan struct{})
	close(doneCh)
	job := &managedJob{
		id:            "job-aaaa1111",
		label:         "render",
		jobName:       "transcode",
		projectRoot:   dir,
		status:        "done",
		exitCode:      &code,
		startedAt:     past,
		finishedAt:    past,
		logPath:       logPath,
		logBytes:      13,
		notify:        true,
		notifyStatus:  "pending",
		triggerSource: "tui",
		doneCh:        doneCh,
	}
	jm.mu.Lock()
	jm.jobs[job.id] = job
	jm.mu.Unlock()
	evt := jm.enqueueOutboxForJob(job)
	jm.save()

	// Prune MUST NOT remove job or log while outbox event is unacked.
	jm.mu.Lock()
	pruned := jm.pruneLocked(time.Now())
	_, stillExists := jm.jobs[job.id]
	jm.mu.Unlock()
	if pruned || !stillExists {
		t.Fatalf("unacked job must survive pruneLocked (pruned=%v exists=%v)", pruned, stillExists)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("unacked job log must survive pruneLocked: %v", err)
	}

	// Simulate daemon restart while delivery was offline; redelivery sends same event_id.
	jm2 := NewJobManager(dir)
	jm2.SetRetention(1*time.Millisecond, 1)
	var mu sync.Mutex
	var gotTexts []string
	jm2.notifyFn = func(_, _, text string) error {
		mu.Lock()
		gotTexts = append(gotTexts, text)
		mu.Unlock()
		return nil
	}
	jm2.ResumeOutboxAndQueue()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ev, ok := jm2.outboxStore().Get(evt.EventID)
		if ok && ev.DeliveryState == OutboxStateSent {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(gotTexts) == 0 || !strings.Contains(gotTexts[0], "event_id="+evt.EventID) {
		t.Fatalf("expected redelivered outbox envelope with event_id=%s, got %v", evt.EventID, gotTexts)
	}
	mu.Unlock()
	jm2.StopAll()

	// Once acked, pruneLocked may remove expired job & log cleanly.
	acked, ok := jm2.AckOutboxEvent(evt.EventID)
	if !ok || acked.DeliveryState != OutboxStateAcked {
		t.Fatalf("expected acked event, got ok=%v ev=%+v", ok, acked)
	}
	if _, exists := jm2.Get(job.id); exists {
		t.Fatal("expired job should be pruned after outbox ack")
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("expired job log should be deleted after outbox ack, err=%v", err)
	}
}

func TestQueueFIFOConcurrencyAndRestartValidation(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	SetServeRoot(root)

	dir := filepath.Join(home, "jobs")
	jm := NewJobManager(dir)
	old := DefaultJobManager
	DefaultJobManager = jm
	t.Cleanup(func() { DefaultJobManager = old })

	// Insert a fake running job to occupy the single concurrency slot.
	jm.mu.Lock()
	jm.jobs["job-00000001"] = &managedJob{
		id:          "job-00000001",
		projectRoot: root,
		status:      "running",
		startedAt:   time.Now(),
		logPath:     filepath.Join(dir, "job-00000001.log"),
		doneCh:      make(chan struct{}),
	}
	jm.mu.Unlock()
	jm.save()

	q1, err := jm.StartOrEnqueue(JobSpec{
		Exec:         ExecSpec{Argv: []string{"echo", "one"}, Dir: root, Timeout: 5 * time.Second},
		ProjectRoot:  root,
		Label:        "first",
		SealedSHA256: "stale-hash",
		Notify:       false,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q1.Status != "queued" {
		t.Fatalf("expected queued status when slot full, got %q", q1.Status)
	}
	q2, err := jm.StartOrEnqueue(JobSpec{
		Exec:        ExecSpec{Argv: []string{"echo", "two"}, Dir: root, Timeout: 5 * time.Second},
		ProjectRoot: root,
		Label:       "second",
		Notify:      false,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(jm.ListQueued()) != 2 {
		t.Fatalf("expected 2 queued items, got %d", len(jm.ListQueued()))
	}

	// Cancel q2 via KillWithOutcome returns cancelled_queued.
	_, outcome, err := jm.KillWithOutcome(q2.JobID)
	if err != nil || outcome != "cancelled_queued" {
		t.Fatalf("expected cancelled_queued, got outcome=%q err=%v", outcome, err)
	}

	// Simulate restart: running job becomes interrupted, queued q1 survives load
	// and is rejected safely because its SealedSHA256 does not match active seal.
	jm2 := NewJobManager(dir)
	if snap, ok := jm2.Get("job-00000001"); !ok || snap.Status != "interrupted" {
		t.Fatalf("expected running job interrupted after restart, got ok=%v snap=%+v", ok, snap)
	}
	if len(jm2.ListQueued()) != 1 || jm2.ListQueued()[0].JobID != q1.JobID {
		t.Fatalf("expected q1 persisted in queue.json across restart, got %+v", jm2.ListQueued())
	}
	jm2.SetMaxConcurrent(1)
	snap, ok := jm2.Get(q1.JobID)
	if !ok || snap.Status != "failed" || !strings.Contains(snap.NotifyError, "sealed hash changed") {
		t.Fatalf("expected stale-sealed queued job rejected, got ok=%v snap=%+v", ok, snap)
	}
	jm2.StopAll()
}

func TestAdminClosedJobsEndpointsAndLegacyImport(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	SetServeRoot(root)
	SetAdminToken("abcdef0123456789abcdef0123456789")
	t.Cleanup(func() { SetAdminToken("") })

	// Write a legacy policy with closed_jobs.jobs.
	pol := DefaultApprovalPolicy(nil, root)
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled: true,
		Jobs: map[string]ClosedJobTemplate{
			"legacy-job": {Argv: []string{"go", "version"}, Effect: ClosedJobEffectReadOnly, Approval: ModeAllow},
		},
	}
	rawPol, _ := json.MarshalIndent(pol, "", "  ")
	if err := SavePolicyAndBaseline(home, rawPol); err != nil {
		t.Fatal(err)
	}
	DefaultApprovalGate.InitFromDisk()

	mux := NewAdminMux()
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Host = "127.0.0.1:8766"
		req.Header.Set("Authorization", "Bearer abcdef0123456789abcdef0123456789")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Save draft -> seal via admin IPC.
	draftBody := map[string]any{
		"jobs": map[string]any{
			"legacy-job": map[string]any{
				"argv":     []string{"go", "version"},
				"effect":   ClosedJobEffectReadOnly,
				"approval": ModeAllow,
			},
		},
	}
	if rec := do(http.MethodPut, "/admin/closed-jobs/draft", draftBody); rec.Code != http.StatusOK {
		t.Fatalf("save draft failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/admin/closed-jobs/seal", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"sealed"`) {
		t.Fatalf("seal failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/admin/closed-jobs", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "legacy-job") {
		t.Fatalf("get closed-jobs failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/admin/jobs/audit?limit=10", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "closed_jobs_seal") {
		t.Fatalf("get audit failed: %d %s", rec.Code, rec.Body.String())
	}

	// CLI approvals trust --yes without --emergency-unlock must refuse.
	if rc := cmdApprovalsTrust([]string{"--yes"}); rc == 0 {
		t.Fatal("cmdApprovalsTrust --yes must fail without --emergency-unlock")
	}
}

func TestJobDraftMCPToolsAndUnsealDisables(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	SetServeRoot(root)
	DefaultApprovalGate.SetPolicyForTest(DefaultApprovalPolicy(nil, root))

	// Agent writes draft via muse.job_draft action=set without touching ResolveInRoot.
	setRaw, err := CallTool("muse.job_draft", map[string]any{
		"action": "set",
		"jobs": map[string]any{
			"hello": map[string]any{
				"argv":   []string{"go", "version"},
				"effect": "read_only",
			},
		},
	})
	if err != nil {
		t.Fatalf("muse.job_draft set failed: %v", err)
	}
	if !strings.Contains(setRaw, `"has_unsealed_changes":true`) {
		t.Fatalf("expected has_unsealed_changes=true, got %s", setRaw)
	}
	getRaw, err := CallTool("muse.job_draft", map[string]any{"action": "get"})
	if err != nil || !strings.Contains(getRaw, "hello") {
		t.Fatalf("muse.job_draft get failed: err=%v raw=%s", err, getRaw)
	}

	// Seal enables Closed Jobs; unseal explicitly disables execution (fail-closed).
	if _, err := SealClosedJobs(home); err != nil {
		t.Fatal(err)
	}
	DefaultApprovalGate.ReloadSealedClosedJobs()
	pol := DefaultApprovalGate.ActiveClosedJobsPolicy()
	if !pol.ClosedJobs.IsEnabled() {
		t.Fatal("seal must auto-enable closed jobs")
	}
	if _, err := UnsealClosedJobs(home); err != nil {
		t.Fatal(err)
	}
	DefaultApprovalGate.ReloadSealedClosedJobs()
	polAfter := DefaultApprovalGate.ActiveClosedJobsPolicy()
	if polAfter.ClosedJobs.IsEnabled() {
		t.Fatal("unseal must disable closed jobs execution until re-sealed")
	}
}
