package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDelta(t *testing.T) {
	cases := []struct {
		line string
		kind string
		text string
	}{
		{`{"event":"delta.text_append","payload":{"message_seq":5,"text":"你好"}}`, "append", "你好"},
		{`{"type":"delta.message_done","payload":{"display_text":"完整回覆"}}`, "done", "完整回覆"},
		{`{"event":"delta.tool","payload":{"activity_text":"muse.read README.md"}}`, "tool", "muse.read README.md"},
		{`{"event":"sessions.updated","payload":{"snippet":"x"}}`, "", ""},
		{`not json`, "", ""},
	}
	for _, c := range cases {
		d := parseDelta([]byte(c.line))
		if d.kind != c.kind || d.text != c.text {
			t.Fatalf("%s: got %+v want %s/%s", c.line, d, c.kind, c.text)
		}
	}
}

func TestParseApprovals(t *testing.T) {
	now := time.Now().UnixMilli()
	d := map[string]any{"pending_approvals": []any{
		map[string]any{
			"approval_id": "a1", "status": "pending",
			"message_revision": float64(7),
			"display": map[string]any{
				"action_description": "傳送郵件",
				"short_explanation":  "寄給團隊",
			},
			"decision_options": []any{
				map[string]any{"kind": "allow_once", "label_text": "允許一次"},
				map[string]any{"kind": "allow_always_scoped", "label_text": "永遠允許",
					"label": map[string]any{"kind": "allow_always_scoped", "scope": "destination_domain"}},
				map[string]any{"kind": "deny", "label_text": "拒絕"},
			},
		},
		map[string]any{"approval_id": "a2", "status": "approved"},
		map[string]any{"approval_id": "a3", "status": "pending",
			"request_expires_at_ms": float64(now - 1000)},
	}}
	got := parseApprovals(d, now)
	if len(got) != 1 || got[0].ID != "a1" || len(got[0].Options) != 3 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Options[1].Scope != "destination_domain" {
		t.Fatalf("scope lost: %+v", got[0].Options[1])
	}
}

func TestProjectSwitchAndServeRoot(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	// Isolate config in a temp exe dir via cfgVal reset.
	cfgMu.Lock()
	old := cfgVal
	cfgVal = &config{NodeID: "test", Current: dir1}
	cfgMu.Unlock()
	defer func() {
		cfgMu.Lock()
		cfgVal = old
		cfgMu.Unlock()
	}()

	path, err := setProject(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if path != dir2 || currentProject() != dir2 {
		t.Fatalf("switch failed: %s %s", path, currentProject())
	}
	if getServeRoot() != dir2 {
		t.Fatalf("serve root did not follow: %s", getServeRoot())
	}
	// Switch back by name.
	if _, err := setProject(filepath.Base(dir2)); err != nil {
		t.Fatal(err)
	}
	// File MCP confinement follows the new root.
	if err := os.WriteFile(filepath.Join(dir2, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := callTool("muse.read", map[string]any{"path": "hello.txt"})
	if err != nil || out != "hi" {
		t.Fatalf("read in project: %q %v", out, err)
	}
	if _, err := callTool("muse.read", map[string]any{"path": "../etc/passwd"}); err == nil ||
		!strings.Contains(err.Error(), "escapes") {
		t.Fatalf("escape not rejected: %v", err)
	}
	if _, err := setProject(filepath.Join(dir2, "nope")); err == nil {
		t.Fatal("missing path accepted")
	}
}

func TestPollInterval(t *testing.T) {
	if pollInterval(0) != 500*time.Millisecond ||
		pollInterval(30*time.Second) != time.Second ||
		pollInterval(120*time.Second) != 2*time.Second {
		t.Fatal("adaptive polling wrong")
	}
}

func TestPartialReply(t *testing.T) {
	events := []map[string]any{
		{"event_name": "message.assistant", "seq": float64(11),
			"payload": map[string]any{"display_text": "寫到一半", "message_id": "m1"}},
		{"event_name": "message.assistant", "seq": float64(12),
			"reply_to_message_id": "m2",
			"payload":             map[string]any{"display_text": "背景推送", "message_id": "m2"}},
	}
	if got := partialReply(events, 10); got != "寫到一半" {
		t.Fatalf("got %q", got)
	}
}
