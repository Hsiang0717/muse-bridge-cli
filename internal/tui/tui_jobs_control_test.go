package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"muse/internal/mcp"
)

func TestJobsControlCenterOfflineReadOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	jobsDir := filepath.Join(home, "jobs")
	if err := os.MkdirAll(jobsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	qBytes, _ := json.Marshal(mcp.PersistedQueueStore{
		Version: mcp.QueueVersion,
		Items: []mcp.QueuedJobEntry{
			{JobID: "job-11112222", JobName: "transcode", TriggerSource: "tui", QueuedAt: "2026-12-23T00:00:00Z"},
		},
	})
	_ = os.WriteFile(filepath.Join(jobsDir, mcp.QueueFileName), qBytes, 0o600)

	oBytes, _ := json.Marshal(mcp.PersistedOutboxStore{
		Version: mcp.OutboxVersion,
		Events: []mcp.OutboxEvent{
			{EventID: "evt-abcdef01", JobID: "job-11112222", Status: "done", DeliveryState: mcp.OutboxStatePending, CreatedAt: "2026-12-23T00:01:00Z"},
		},
	})
	_ = os.WriteFile(filepath.Join(jobsDir, mcp.OutboxFileName), oBytes, 0o600)

	if _, err := mcp.SaveClosedJobsDraft(home, mcp.ClosedJobsDraftDoc{
		Jobs: map[string]mcp.ClosedJobTemplate{
			"transcode": {Argv: []string{"echo", "ok"}, Effect: mcp.ClosedJobEffectReadOnly, Approval: mcp.ModeAllow},
		},
	}, "human"); err != nil {
		t.Fatal(err)
	}
	if _, err := mcp.SealClosedJobs(home); err != nil {
		t.Fatal(err)
	}

	msg := fetchJobsControlCmd()().(jobsControlDataMsg)
	if len(msg.queue) != 1 || msg.queue[0].JobID != "job-11112222" {
		t.Fatalf("unexpected queue: %+v", msg.queue)
	}
	if len(msg.outbox) != 1 || msg.outbox[0].EventID != "evt-abcdef01" {
		t.Fatalf("unexpected outbox: %+v", msg.outbox)
	}
	if msg.closed.Status != mcp.ClosedJobsStatusSealed || len(msg.closed.Sealed.Jobs) != 1 {
		t.Fatalf("unexpected closed jobs state: %+v", msg.closed)
	}
	if len(msg.audit) == 0 {
		t.Fatal("expected audit entries from draft save + seal")
	}

	var m tuiModel
	m.view.SetWidth(100)
	m.view.SetHeight(24)
	m.jobMgr.open = true
	m.handleJobsControlDataMsg(msg)

	m.jobMgr.ctrl.tab = jobsTabJobs
	banner := m.jobsStatusBanner(100)
	if !strings.Contains(banner, "已封存啟用") {
		t.Errorf("expected Chinese sealed status banner, got: %s", banner)
	}

	for _, tc := range []struct {
		tab  int
		want string
	}{
		{jobsTabQueue, "job-11112222"},
		{jobsTabTemplates, "transcode"},
		{jobsTabOutbox, "evt-abcdef01"},
		{jobsTabAudit, "closed_jobs_seal"},
	} {
		m.jobMgr.ctrl.tab = tc.tab
		rendered := m.renderJobsControlView(100, 24)
		if !strings.Contains(rendered, tc.want) {
			t.Errorf("tab %d view missing %q:\n%s", tc.tab, tc.want, rendered)
		}
	}

	// Adding a draft change must trigger proactive reminder banner.
	_, _ = mcp.SaveClosedJobsDraft(home, mcp.ClosedJobsDraftDoc{
		Jobs: map[string]mcp.ClosedJobTemplate{
			"transcode": {Argv: []string{"echo", "ok"}, Effect: mcp.ClosedJobEffectReadOnly, Approval: mcp.ModeAllow},
			"extra":     {Argv: []string{"echo", "2"}, Effect: mcp.ClosedJobEffectReadOnly, Approval: mcp.ModeAllow},
		},
	}, "agent")
	m.refreshJobsControlFromDisk()
	m.jobMgr.ctrl.tab = jobsTabJobs
	m.jobMgr.ctrl.advanced = false
	banner2 := m.jobsStatusBanner(100)
	if !strings.Contains(banner2, "草稿有變更") {
		t.Errorf("expected proactive draft change banner, got: %s", banner2)
	}
}
