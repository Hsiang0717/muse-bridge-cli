package mcp

import (
	"strings"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func TestUnifiedDiff(t *testing.T) {
	d := UnifiedDiff("a\nline two: before\nc\n", "a\nline two: after\nc\n")
	if !strings.Contains(d, "- line two: before") || !strings.Contains(d, "+ line two: after") {
		t.Fatalf("diff missing change lines:\n%s", d)
	}
	if UnifiedDiff("same\n", "same\n") != "" {
		t.Fatal("identical content must produce no diff")
	}
	d = UnifiedDiff("", "new file\n")
	if !strings.Contains(d, "+ new file") {
		t.Fatalf("new file diff wrong:\n%s", d)
	}
}

func TestSensitivePathNeverRecorded(t *testing.T) {
	for _, p := range []string{"cookies.txt", "muse-agent-token.txt", "muse-config.json", ".env"} {
		if !cfg.IsSensitivePath(p) {
			t.Fatalf("%s must be sensitive", p)
		}
	}
	if cfg.IsSensitivePath("scratch/diff-demo.txt") {
		t.Fatal("ordinary file must not be sensitive")
	}
}

func TestParseDiffLog(t *testing.T) {
	at := time.Date(2026, 12, 18, 16, 5, 0, 0, time.UTC)
	content := "@@DIFF@@ " + at.Format(time.RFC3339Nano) + " scratch/x.txt\n  a\n- b\n+ c\n@@END@@\n"
	entries := ParseDiffLog(content)
	if len(entries) != 1 || entries[0].Path != "scratch/x.txt" || len(entries[0].Lines) != 3 {
		t.Fatalf("got %+v", entries)
	}
}
