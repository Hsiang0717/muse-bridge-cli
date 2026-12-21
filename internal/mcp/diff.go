package mcp

// Local-edit diff feed: file MCP edit/write records a capped
// unified diff to muse-diff.log beside the exe; the TUI tails it
// (with the audit log) and renders new diffs as red/green tool
// lines in the conversation. Sensitive files (cookies, tokens,
// config) are never recorded.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	cfg "muse/internal/config"
)

const (
	DiffLogName    = "muse-diff.log"
	diffMaxLines   = 60
	diffMaxLineLen = 200
	diffContext    = 2
)

// UnifiedDiff renders a capped unified diff of old vs new content.
// Returns "" when identical, binary, or too large to diff sanely
// (then a one-line summary is returned instead).
func UnifiedDiff(oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	if !utf8.ValidString(oldText) || !utf8.ValidString(newText) ||
		strings.ContainsRune(oldText, '\x00') || strings.ContainsRune(newText, '\x00') {
		return "(binary content changed)"
	}
	oldLines := strings.Split(strings.TrimSuffix(oldText, "\n"), "\n")
	newLines := strings.Split(strings.TrimSuffix(newText, "\n"), "\n")
	if oldText == "" {
		oldLines = nil
	}
	if newText == "" {
		newLines = nil
	}
	if len(oldLines) > 2000 || len(newLines) > 2000 {
		return fmt.Sprintf("(%d lines -> %d lines, diff too large to show)", len(oldLines), len(newLines))
	}
	ops := diffOps(oldLines, newLines)
	// Keep changed lines plus diffContext lines around them.
	keep := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind != ' ' {
			for j := max(0, i-diffContext); j <= min(len(ops)-1, i+diffContext); j++ {
				keep[j] = true
			}
		}
	}
	var out []string
	skipped := 0
	for i, op := range ops {
		if !keep[i] {
			skipped++
			continue
		}
		if skipped > 0 {
			out = append(out, fmt.Sprintf("@@ … %d unchanged lines … @@", skipped))
			skipped = 0
		}
		line := string(op.kind) + " " + op.text
		if r := []rune(line); len(r) > diffMaxLineLen {
			line = string(r[:diffMaxLineLen]) + "…"
		}
		out = append(out, line)
		if len(out) >= diffMaxLines {
			out = append(out, "…(diff truncated)")
			break
		}
	}
	return strings.Join(out, "\n")
}

type diffOp struct {
	kind byte // ' ', '-', '+'
	text string
}

// diffOps is a plain LCS line diff; inputs are capped by caller.
func diffOps(a, b []string) []diffOp {
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}

// RecordDiff appends one edit's diff to the diff log for the TUI.
// Best-effort: a logging failure never fails the edit itself.
func RecordDiff(path, oldText, newText string) {
	if cfg.IsSensitivePath(path) {
		return
	}
	d := UnifiedDiff(oldText, newText)
	if d == "" {
		return
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	f, err := os.OpenFile(filepath.Join(cfg.EnsureMuseHomeDir(), DiffLogName),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "@@DIFF@@ %s %s\n%s\n@@END@@\n",
		time.Now().Format(time.RFC3339Nano), path, d)
}

// DiffEntry is one recorded edit diff.
type DiffEntry struct {
	At    time.Time
	Path  string
	Lines []string
}

// ParseDiffLog parses diff-log content into entries, oldest first.
func ParseDiffLog(content string) []DiffEntry {
	var entries []DiffEntry
	var cur *DiffEntry
	for _, line := range strings.Split(content, "\n") {
		switch {
		case strings.HasPrefix(line, "@@DIFF@@ "):
			rest := strings.TrimPrefix(line, "@@DIFF@@ ")
			ts, path, _ := strings.Cut(rest, " ")
			at, _ := time.Parse(time.RFC3339Nano, ts)
			entries = append(entries, DiffEntry{At: at, Path: path})
			cur = &entries[len(entries)-1]
		case line == "@@END@@":
			cur = nil
		case cur != nil:
			cur.Lines = append(cur.Lines, line)
		}
	}
	return entries
}

// ReadDiffTail returns the last n diff entries beside the exe.
func ReadDiffTail(dir string, n int) []DiffEntry {
	b, err := os.ReadFile(filepath.Join(dir, DiffLogName))
	if err != nil {
		return nil
	}
	if len(b) > 256<<10 {
		b = b[len(b)-(256<<10):]
		// Drop the partial first entry.
		if i := strings.Index(string(b), "@@DIFF@@ "); i >= 0 {
			b = b[i:]
		}
	}
	entries := ParseDiffLog(string(b))
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}
	return entries
}

// DiffStats counts added ("+ ") and removed ("- ") lines in a diff entry.
func DiffStats(lines []string) (added, removed int) {
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "+ "):
			added++
		case strings.HasPrefix(l, "- "):
			removed++
		}
	}
	return added, removed
}
