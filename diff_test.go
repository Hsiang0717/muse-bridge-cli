package main

import (
	"strings"
	"testing"
	"time"
)

func TestUnifiedDiff(t *testing.T) {
	d := unifiedDiff("a\nline two: before\nc\n", "a\nline two: after\nc\n")
	if !strings.Contains(d, "- line two: before") || !strings.Contains(d, "+ line two: after") {
		t.Fatalf("diff missing change lines:\n%s", d)
	}
	if unifiedDiff("same\n", "same\n") != "" {
		t.Fatal("identical content must produce no diff")
	}
	d = unifiedDiff("", "new file\n")
	if !strings.Contains(d, "+ new file") {
		t.Fatalf("new file diff wrong:\n%s", d)
	}
}

func TestSensitivePathNeverRecorded(t *testing.T) {
	for _, p := range []string{"cookies.txt", "muse-agent-token.txt", "muse-config.json", ".env"} {
		if !isSensitivePath(p) {
			t.Fatalf("%s must be sensitive", p)
		}
	}
	if isSensitivePath("scratch/diff-demo.txt") {
		t.Fatal("ordinary file must not be sensitive")
	}
}

func TestParseDiffLog(t *testing.T) {
	at := time.Date(2026, 12, 18, 16, 5, 0, 0, time.UTC)
	content := "@@DIFF@@ " + at.Format(time.RFC3339Nano) + " scratch/x.txt\n  a\n- b\n+ c\n@@END@@\n"
	entries := parseDiffLog(content)
	if len(entries) != 1 || entries[0].Path != "scratch/x.txt" || len(entries[0].Lines) != 3 {
		t.Fatalf("got %+v", entries)
	}
}

func TestDiffShownOnceInTUI(t *testing.T) {
	m := initialTUIModel(&gatewaySender{})
	at := time.Now()
	d := diffEntry{At: at, Path: "scratch/x.txt", Lines: []string{"- old", "+ new"}}
	// First audit read: history is not replayed.
	next, _ := m.update(auditMsg{diffs: []diffEntry{d}})
	m = next.(tuiModel)
	before := len(m.lines)
	// Same entry again: still not shown (already watermarked).
	next, _ = m.update(auditMsg{diffs: []diffEntry{d}})
	m = next.(tuiModel)
	if len(m.lines) != before {
		t.Fatal("old diff must not replay")
	}
	// Newer entry: shown once with header + both lines.
	d2 := diffEntry{At: at.Add(time.Second), Path: "scratch/y.txt", Lines: []string{"- a", "+ b"}}
	next, _ = m.update(auditMsg{diffs: []diffEntry{d, d2}})
	m = next.(tuiModel)
	if len(m.lines) != before+3 {
		t.Fatalf("new diff must append header+2 lines, lines %d -> %d", before, len(m.lines))
	}
	next, _ = m.update(auditMsg{diffs: []diffEntry{d, d2}})
	m = next.(tuiModel)
	if len(m.lines) != before+3 {
		t.Fatal("diff must show exactly once")
	}
}
