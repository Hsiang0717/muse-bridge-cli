package main

import "testing"

func TestJobSnapshotExposesNotifySession(t *testing.T) {
	job := &managedJob{
		id: "job-test", status: "running",
		notify: true, notifySession: "sess-42", notifyStatus: "pending",
		notifyWarning: notifyWarningFor(true, ""),
	}
	snap := job.snapshot()
	if snap.NotifySession != "sess-42" {
		t.Fatalf("snapshot notify_session = %q", snap.NotifySession)
	}
	if snap.NotifyWarning == "" {
		t.Fatal("snapshot should carry notify warning")
	}
}
