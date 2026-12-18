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
	// Newer entry: collapsed to 1 summary line by default (+1 -1).
	d2 := diffEntry{At: at.Add(time.Second), Path: "scratch/y.txt", Lines: []string{"- a", "+ b"}}
	next, _ = m.update(auditMsg{diffs: []diffEntry{d, d2}})
	m = next.(tuiModel)
	if len(m.lines) != before+1 {
		t.Fatalf("collapsed diff must append 1 summary line, lines %d -> %d", before, len(m.lines))
	}
	summary := stripANSI(m.lines[len(m.lines)-1])
	if !strings.Contains(summary, "scratch/y.txt") || !strings.Contains(summary, "+1") || !strings.Contains(summary, "-1") {
		t.Fatalf("unexpected diff summary: %q", summary)
	}
	next, _ = m.update(auditMsg{diffs: []diffEntry{d, d2}})
	m = next.(tuiModel)
	if len(m.lines) != before+1 {
		t.Fatal("diff must show exactly once")
	}

	// /diff opens panel showing full diff lines.
	m.slash("/diff")
	if !m.panel.Open || len(m.panel.Lines) == 0 {
		t.Fatalf("/diff should open panel with recent diffs: open=%v lines=%d", m.panel.Open, len(m.panel.Lines))
	}

	// /diff expand switches future diffs to inline expanded lines.
	m.closePanel()
	m.slash("/diff expand")
	beforeExpand := len(m.lines)
	d3 := diffEntry{At: at.Add(2 * time.Second), Path: "scratch/z.txt", Lines: []string{"- old", "+ new"}}
	next, _ = m.update(auditMsg{diffs: []diffEntry{d, d2, d3}})
	m = next.(tuiModel)
	if len(m.lines) != beforeExpand+3 {
		t.Fatalf("expanded diff must append header+2 lines, lines %d -> %d", beforeExpand, len(m.lines))
	}
}
