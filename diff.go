package main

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
)

const (
	diffLogName    = "muse-diff.log"
	diffMaxLines   = 60
	diffMaxLineLen = 200
	diffContext    = 2
)

// isSensitivePath reports whether a file's contents must never be
// copied into the diff log.
func isSensitivePath(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	for _, frag := range []string{"cookie", "token", "secret", "credential", "password", ".env", "muse-config", "id_rsa", ".pem", ".key"} {
		if strings.Contains(base, frag) {
			return true
		}
	}
	return false
}

// unifiedDiff renders a capped unified diff of old vs new content.
// Returns "" when identical, binary, or too large to diff sanely
// (then a one-line summary is returned instead).
func unifiedDiff(oldText, newText string) string {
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

// recordDiff appends one edit's diff to the diff log for the TUI.
// Best-effort: a logging failure never fails the edit itself.
func recordDiff(path, oldText, newText string) {
	if isSensitivePath(path) {
		return
	}
	d := unifiedDiff(oldText, newText)
	if d == "" {
		return
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	f, err := os.OpenFile(filepath.Join(ensureMuseHomeDir(), diffLogName),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "@@DIFF@@ %s %s\n%s\n@@END@@\n",
		time.Now().Format(time.RFC3339Nano), path, d)
}

// diffEntry is one recorded edit diff.
type diffEntry struct {
	At    time.Time
	Path  string
	Lines []string
}

// parseDiffLog parses diff-log content into entries, oldest first.
func parseDiffLog(content string) []diffEntry {
	var entries []diffEntry
	var cur *diffEntry
	for _, line := range strings.Split(content, "\n") {
		switch {
		case strings.HasPrefix(line, "@@DIFF@@ "):
			rest := strings.TrimPrefix(line, "@@DIFF@@ ")
			ts, path, _ := strings.Cut(rest, " ")
			at, _ := time.Parse(time.RFC3339Nano, ts)
			entries = append(entries, diffEntry{At: at, Path: path})
			cur = &entries[len(entries)-1]
		case line == "@@END@@":
			cur = nil
		case cur != nil:
			cur.Lines = append(cur.Lines, line)
		}
	}
	return entries
}

// readDiffTail returns the last n diff entries beside the exe.
func readDiffTail(dir string, n int) []diffEntry {
	b, err := os.ReadFile(filepath.Join(dir, diffLogName))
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
	entries := parseDiffLog(string(b))
	if len(entries) > n {
		entries = entries[len(entries)-n:]
	}
	return entries
}

// diffStats counts added ("+ ") and removed ("- ") lines in a diff entry.
func diffStats(lines []string) (added, removed int) {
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

// formatDiffSummaryLine renders the default collapsed one-line summary
// for a local edit diff (file path + +N/-M counts + /diff hint).
func formatDiffSummaryLine(d diffEntry) string {
	add, del := diffStats(d.Lines)
	stat := ""
	if add > 0 || del > 0 {
		stat = "  " + successStyle.Render(fmt.Sprintf("+%d", add)) + " " + errorStyle.Render(fmt.Sprintf("-%d", del))
	}
	return toolStyle.Render("  ⚙ 修改檔案 "+sanitizeDisplayText(d.Path)) +
		stat + subtleStyle.Render("  （/diff 檢視）")
}

// formatDiffBodyLines renders the red/green lines of a diff entry.
func formatDiffBodyLines(d diffEntry) []string {
	out := make([]string, 0, len(d.Lines))
	for _, line := range d.Lines {
		line = sanitizeDisplayText(line)
		switch {
		case strings.HasPrefix(line, "+ "):
			out = append(out, successStyle.Render("  "+line))
		case strings.HasPrefix(line, "- "):
			out = append(out, errorStyle.Render("  "+line))
		default:
			out = append(out, statusStyle.Render("  "+line))
		}
	}
	return out
}
