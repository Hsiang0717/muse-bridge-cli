package tui

import (
	"strings"
	"testing"
	"time"

	"muse/internal/mcp"
	"muse/internal/session"
)

func TestDiffShownOnceInTUI(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	at := time.Now()
	d := mcp.DiffEntry{At: at, Path: "scratch/x.txt", Lines: []string{"- old", "+ new"}}
	// First audit read: history is not replayed.
	next, _ := m.update(auditMsg{diffs: []mcp.DiffEntry{d}})
	m = next.(tuiModel)
	before := len(m.lines)
	// Same entry again: still not shown (already watermarked).
	next, _ = m.update(auditMsg{diffs: []mcp.DiffEntry{d}})
	m = next.(tuiModel)
	if len(m.lines) != before {
		t.Fatal("old diff must not replay")
	}
	// Newer entry: collapsed to 1 summary line by default (+1 -1).
	d2 := mcp.DiffEntry{At: at.Add(time.Second), Path: "scratch/y.txt", Lines: []string{"- a", "+ b"}}
	next, _ = m.update(auditMsg{diffs: []mcp.DiffEntry{d, d2}})
	m = next.(tuiModel)
	if len(m.lines) != before+1 {
		t.Fatalf("collapsed diff must append 1 summary line, lines %d -> %d", before, len(m.lines))
	}
	summary := stripANSI(m.lines[len(m.lines)-1])
	if !strings.Contains(summary, "scratch/y.txt") || !strings.Contains(summary, "+1") || !strings.Contains(summary, "-1") {
		t.Fatalf("unexpected diff summary: %q", summary)
	}
	next, _ = m.update(auditMsg{diffs: []mcp.DiffEntry{d, d2}})
	m = next.(tuiModel)
	if len(m.lines) != before+1 {
		t.Fatal("diff must show exactly once")
	}

	// /diff opens panel showing full diff lines.
	m.slash("/diff")
	if !m.panel.Open || len(m.panel.Lines) == 0 {
		t.Fatalf("/diff should open panel with recent diffs: open=%v lines=%d", m.panel.Open, len(m.panel.Lines))
	}

	// /settings diff expand switches future diffs to inline expanded lines.
	m.closePanel()
	m.slash("/settings diff expand")
	beforeExpand := len(m.lines)
	d3 := mcp.DiffEntry{At: at.Add(2 * time.Second), Path: "scratch/z.txt", Lines: []string{"- old", "+ new"}}
	next, _ = m.update(auditMsg{diffs: []mcp.DiffEntry{d, d2, d3}})
	m = next.(tuiModel)
	if len(m.lines) != beforeExpand+3 {
		t.Fatalf("expanded diff must append header+2 lines, lines %d -> %d", beforeExpand, len(m.lines))
	}
}
