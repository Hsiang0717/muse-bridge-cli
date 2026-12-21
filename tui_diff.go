package main

import "fmt"
import "strings"

// formatDiffSummaryLine renders the default collapsed one-line summary
// for a local edit diff (file path + +N/-M counts + /diff hint).
func formatDiffSummaryLine(d diffEntry) string {
	add, del := diffStats(d.Lines)
	stat := ""
	if add > 0 || del > 0 {
		stat = "  " + successStyle.Render(fmt.Sprintf("+%d", add)) + " " + errorStyle.Render(fmt.Sprintf("-%d", del))
	}
	return toolGutterStyle.Render("  ") + toolStyle.Render(tr("± 修改檔案 ")+sanitizeDisplayText(d.Path)) +
		stat + subtleStyle.Render("  /diff")
}

// formatDiffBodyLines renders the red/green lines of a diff entry.
func formatDiffBodyLines(d diffEntry) []string {
	out := make([]string, 0, len(d.Lines))
	for _, line := range d.Lines {
		line = sanitizeDisplayText(line)
		switch {
		case strings.HasPrefix(line, "+ "):
			out = append(out, borderStyle.Render("  │ ")+successStyle.Render(line))
		case strings.HasPrefix(line, "- "):
			out = append(out, borderStyle.Render("  │ ")+errorStyle.Render(line))
		default:
			out = append(out, borderStyle.Render("  │ ")+statusStyle.Render(line))
		}
	}
	return out
}
