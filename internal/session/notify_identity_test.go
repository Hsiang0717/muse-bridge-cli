package session

import (
	"strings"
	"testing"
)

func TestNotifySessionValue(t *testing.T) {
	if got := NotifySessionValue(""); got != "main" {
		t.Fatalf("empty session id = %q, want main", got)
	}
	if got := NotifySessionValue("abc-123"); got != "abc-123" {
		t.Fatalf("session id = %q, want abc-123", got)
	}
}

func TestSessionIdentityBlockDeclaresOwnID(t *testing.T) {
	block := SessionIdentityBlock("sess-42")
	if !strings.Contains(block, `notify_session: "sess-42"`) {
		t.Fatalf("identity block does not declare own id:\n%s", block)
	}
	main := SessionIdentityBlock("")
	if !strings.Contains(main, `notify_session: "main"`) {
		t.Fatalf("main identity block wrong:\n%s", main)
	}
}

func TestStripAgentsBlockRemovesIdentity(t *testing.T) {
	text := "intro\n" + SessionIdentityBlock("sess-42") + "hello"
	clean, _ := StripAgentsBlockInfo(text)
	if strings.Contains(clean, "sess-42") || strings.Contains(clean, "muse-session-identity") {
		t.Fatalf("identity block leaked into display text: %q", clean)
	}
	if !strings.Contains(clean, "hello") {
		t.Fatalf("user text lost: %q", clean)
	}
	unclosed := "x " + sessionIdentityOpen + " dangling"
	if got := StripSessionIdentityBlocks(unclosed); strings.Contains(got, "dangling") {
		t.Fatalf("unclosed identity block not cut: %q", got)
	}
}

func TestNotifyWarningFor(t *testing.T) {
	if w := NotifyWarningFor(true, ""); w == "" {
		t.Fatal("notify without session should warn")
	}
	if w := NotifyWarningFor(true, "sess-42"); w != "" {
		t.Fatalf("notify with session warned: %q", w)
	}
	if w := NotifyWarningFor(false, ""); w != "" {
		t.Fatalf("notify off warned: %q", w)
	}
}
