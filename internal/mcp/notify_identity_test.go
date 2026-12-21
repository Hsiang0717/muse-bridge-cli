package mcp

import (
	"testing"

	sess "muse/internal/session"
)

func TestJobSnapshotExposesNotifySession(t *testing.T) {
	job := &managedJob{
		id: "job-test", status: "running",
		notify: true, notifySession: "sess-42", notifyStatus: "pending",
		notifyWarning: sess.NotifyWarningFor(true, ""),
	}
	snap := job.snapshot()
	if snap.NotifySession != "sess-42" {
		t.Fatalf("snapshot notify_session = %q", snap.NotifySession)
	}
	if snap.NotifyWarning == "" {
		t.Fatal("snapshot should carry notify warning")
	}
}
