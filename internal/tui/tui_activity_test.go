package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"muse/internal/mcp"
	"muse/internal/session"
)

func TestActivityLabelStates(t *testing.T) {
	cases := []struct {
		busy    bool
		stream  string
		tools   []string
		pending int
		ready   bool
		audit   string
		want    string
	}{
		{true, "", nil, 1, true, "", "等待核准"},
		{true, "x", []string{"讀取檔案 a.go"}, 0, true, "", "讀取檔案 a.go"},
		{true, "partial", nil, 0, true, "", "串流回覆中"},
		{true, "", nil, 0, true, "執行指令 go test", "執行指令 go test"},
		{true, "", nil, 0, true, "", "思考中"},
		{false, "", nil, 0, false, "", "連接 session 中"},
		{false, "", nil, 0, true, "", "就緒"},
	}
	for _, c := range cases {
		if got := activityLabel(c.busy, c.stream, c.tools, c.pending, c.ready, c.audit); got != c.want {
			t.Errorf("activityLabel(%v,%q,%v,%d,%v,%q)=%q want %q",
				c.busy, c.stream, c.tools, c.pending, c.ready, c.audit, got, c.want)
		}
	}
}

func TestActivityLineElapsedQueue(t *testing.T) {
	s := activityLine(true, "思考中", 65*time.Second, 3, 2)
	if !strings.Contains(s, "思考中 1m05s") || !strings.Contains(s, "佇列 2") {
		t.Fatalf("busy line: %q", s)
	}
	if spinnerFrame(3) == "" || !strings.HasPrefix(s, spinnerFrame(3)) {
		t.Fatalf("spinner missing: %q", s)
	}
	if got := activityLine(false, "就緒", 0, 0, 0); got != "就緒" {
		t.Fatalf("idle line: %q", got)
	}
}

func TestParseAuditLine(t *testing.T) {
	e, ok := parseAuditLine("2026-12-18T12:00:00+08:00 muse.read muse/tui.go ok")
	if !ok || e.Tool != "muse.read" || e.Target != "muse/tui.go" || !e.OK {
		t.Fatalf("with target: %+v %v", e, ok)
	}
	e, ok = parseAuditLine("2026-12-18T12:00:00+08:00 muse.exec ok")
	if !ok || e.Target != "" {
		t.Fatalf("old format: %+v %v", e, ok)
	}
	e, ok = parseAuditLine("2026-12-18T12:00:00+08:00 herdr.hc send muse error: boom")
	if !ok || e.OK || e.Target != "send muse" {
		t.Fatalf("error line: %+v %v", e, ok)
	}
	if _, ok := parseAuditLine("2026-12-18T12:00:00+08:00 update abc -> def ok"); ok {
		t.Fatal("update line must not parse as tool activity")
	}
	if got := auditToolLabel("muse.edit", "a.go"); got != "修改檔案 a.go" {
		t.Fatalf("label: %q", got)
	}
}

func TestAuditTailAndRecency(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	lines := []string{
		now.Add(-time.Hour).Format(time.RFC3339) + " muse.read old.go ok",
		now.Add(-5*time.Second).Format(time.RFC3339) + " muse.exec go test ./... ok",
	}
	if err := os.WriteFile(filepath.Join(dir, "muse-audit.log"),
		[]byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries := readAuditTail(dir, 5)
	if len(entries) != 2 {
		t.Fatalf("entries: %+v", entries)
	}
	if got := recentAuditLabel(entries, now, 30*time.Second); got != "執行指令 go test ./..." {
		t.Fatalf("recent: %q", got)
	}
	if got := recentAuditLabel(entries[:1], now, 30*time.Second); got != "" {
		t.Fatalf("stale must be empty: %q", got)
	}
}

func TestAgentsSummaryAndHCParse(t *testing.T) {
	st, err := session.ParseHCList([]byte(`{"terminals":[
		{"name":"muse","address":"t8s","state":"live","status":"working"},
		{"address":"t87","agent":"antigravity","state":"live","status":"idle"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := session.AgentsSummary(st.Agents); got != "muse:working · t87:idle" {
		t.Fatalf("summary: %q", got)
	}
	if !st.Found {
		t.Fatal("muse terminal not found")
	}
}

func TestAuditTargetSanitizes(t *testing.T) {
	if got := mcp.AuditTarget(map[string]any{"path": "a/b.go"}); got != "a/b.go" {
		t.Fatalf("path: %q", got)
	}
	got := mcp.AuditTarget(map[string]any{"command": "go test\n./...  "})
	if strings.Contains(got, "\n") {
		t.Fatalf("newline not stripped: %q", got)
	}
	if got := mcp.AuditTarget(map[string]any{"content": "secret body"}); got != "" {
		t.Fatalf("content must never be audited: %q", got)
	}
}
