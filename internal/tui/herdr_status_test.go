package tui

import (
	"bytes"
	"strings"
	"testing"

	"muse/internal/mcp"
	"muse/internal/protocol"
	"muse/internal/session"
)

func TestOSC7501Sequence(t *testing.T) {
	if got, want := session.OSC7501Sequence("working", ""), "\x1b]7501;state=working:app=muse\x1b\\"; got != want {
		t.Errorf("working: got %q want %q", got, want)
	}
	if got, want := session.OSC7501Sequence("blocked", "permission"), "\x1b]7501;state=blocked:app=muse:kind=permission\x1b\\"; got != want {
		t.Errorf("blocked: got %q want %q", got, want)
	}
}

func TestStatusReporterDedupes(t *testing.T) {
	var buf bytes.Buffer
	r := session.NewStatusReporter(&buf)
	r.Report("idle", "")
	r.Report("idle", "")
	r.Report("working", "")
	r.Report("done", "")
	want := session.OSC7501Sequence("idle", "") + session.OSC7501Sequence("working", "") + session.OSC7501Sequence("done", "")
	if buf.String() != want {
		t.Errorf("got %q want %q", buf.String(), want)
	}
}

func TestDesiredTUIHerdrState(t *testing.T) {
	cases := []struct {
		name string
		m    tuiModel
		want string
		kind string
	}{
		{"startup", tuiModel{}, "idle", ""},
		{"busy", tuiModel{busy: true}, "working", ""},
		{"approval", tuiModel{busy: true, tuiApprovalState: tuiApprovalState{pending: []protocol.Approval{{}}}}, "blocked", "permission"},
		{"local approval", tuiModel{busy: true, tuiLocalApprovalState: tuiLocalApprovalState{localPending: []mcp.PendingApproval{{}}}}, "blocked", "permission"},
		{"after working", tuiModel{herdrState: "working"}, "done", ""},
		{"after blocked", tuiModel{herdrState: "blocked"}, "done", ""},
		{"done persists", tuiModel{herdrState: "done"}, "done", ""},
		{"error", tuiModel{herdrState: "working", herdrErr: true}, "error", ""},
	}
	for _, c := range cases {
		state, kind := desiredTUIHerdrState(c.m)
		if state != c.want || kind != c.kind {
			t.Errorf("%s: got %s/%s want %s/%s", c.name, state, kind, c.want, c.kind)
		}
	}
}

func TestMuseTerminalIDFromEnv(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t8w")
	if got := session.MuseTerminalID(); got != "t8w" {
		t.Errorf("got %q want t8w", got)
	}
}

func TestHCEnvInjection(t *testing.T) {
	base := []string{"PATH=/bin", "HC_TERMINAL_ID=old", "HOME=/home/x"}
	got := session.HCEnv(base, "t8w")
	joined := strings.Join(got, "\n")
	if strings.Contains(joined, "HC_TERMINAL_ID=old") {
		t.Errorf("old id not replaced: %v", got)
	}
	if !strings.Contains(joined, "HC_TERMINAL_ID=t8w") {
		t.Errorf("new id missing: %v", got)
	}
	if len(got) != 3 {
		t.Errorf("env size changed: %v", got)
	}
	if got := session.HCEnv(base, ""); len(got) != len(base) {
		t.Errorf("empty id should leave env unchanged: %v", got)
	}
}

func TestParseHCSendTarget(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"send", "t87", "hi"}, "t87"},
		{[]string{"send", "--wait", "review", "hi"}, "review"},
		{[]string{"send", "--force", "--wait", "muse", "hi"}, "muse"},
		{[]string{"ls"}, ""},
		{[]string{"get", "t87"}, ""},
		{[]string{"send"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := session.ParseHCSendTarget(c.argv); got != c.want {
			t.Errorf("%v: got %q want %q", c.argv, got, c.want)
		}
	}
}

func TestFormatHCForeground(t *testing.T) {
	// Shape from a real `hc get t87` (2026-12-18).
	raw := []byte(`{"address":"t87","state":"live","foreground":{"name":"agy.EXE","cwd":"C:\\proj"},"status":{"app":"antigravity","state":"done"},"reported":true}`)
	got := session.FormatHCForeground(raw)
	want := "[hc-target] foreground=agy.EXE state=live status=antigravity/done"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// Plain shell: no status.
	raw = []byte(`{"address":"t89","state":"live","foreground":{"name":"pwsh.exe"}}`)
	got = session.FormatHCForeground(raw)
	want = "[hc-target] foreground=pwsh.exe state=live status=none"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got := session.FormatHCForeground([]byte("not json")); !strings.Contains(got, "unknown") {
		t.Errorf("bad json: got %q", got)
	}
}
