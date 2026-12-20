package main

import (
	"strings"
	"testing"
)

func TestNotifySessionValue(t *testing.T) {
	if got := notifySessionValue(""); got != "main" {
		t.Fatalf("empty session id = %q, want main", got)
	}
	if got := notifySessionValue("abc-123"); got != "abc-123" {
		t.Fatalf("session id = %q, want abc-123", got)
	}
}

func TestSessionIdentityBlockDeclaresOwnID(t *testing.T) {
	block := sessionIdentityBlock("sess-42")
	if !strings.Contains(block, `notify_session: "sess-42"`) {
		t.Fatalf("identity block does not declare own id:\n%s", block)
	}
	main := sessionIdentityBlock("")
	if !strings.Contains(main, `notify_session: "main"`) {
		t.Fatalf("main identity block wrong:\n%s", main)
	}
}

func TestStripAgentsBlockRemovesIdentity(t *testing.T) {
	text := "intro\n" + sessionIdentityBlock("sess-42") + "hello"
	clean, _ := stripAgentsBlockInfo(text)
	if strings.Contains(clean, "sess-42") || strings.Contains(clean, "muse-session-identity") {
		t.Fatalf("identity block leaked into display text: %q", clean)
	}
	if !strings.Contains(clean, "hello") {
		t.Fatalf("user text lost: %q", clean)
	}
	unclosed := "x " + sessionIdentityOpen + " dangling"
	if got := stripSessionIdentityBlocks(unclosed); strings.Contains(got, "dangling") {
		t.Fatalf("unclosed identity block not cut: %q", got)
	}
}

func TestNotifyWarningFor(t *testing.T) {
	if w := notifyWarningFor(true, ""); w == "" {
		t.Fatal("notify without session should warn")
	}
	if w := notifyWarningFor(true, "sess-42"); w != "" {
		t.Fatalf("notify with session warned: %q", w)
	}
	if w := notifyWarningFor(false, ""); w != "" {
		t.Fatalf("notify off warned: %q", w)
	}
}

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
