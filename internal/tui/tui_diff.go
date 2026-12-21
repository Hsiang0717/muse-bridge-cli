package tui

import (
	"fmt"

	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)
import "strings"

// formatDiffSummaryLine renders the default collapsed one-line summary
// for a local edit diff (file path + +N/-M counts + /diff hint).
func formatDiffSummaryLine(d mcp.DiffEntry) string {
	add, del := mcp.DiffStats(d.Lines)
	stat := ""
	if add > 0 || del > 0 {
		stat = "  " + successStyle.Render(fmt.Sprintf("+%d", add)) + " " + errorStyle.Render(fmt.Sprintf("-%d", del))
	}
	return toolGutterStyle.Render("  ") + toolStyle.Render(i18n.T("± 修改檔案 ")+session.SanitizeDisplayText(d.Path)) +
		stat + subtleStyle.Render("  /diff")
}

// formatDiffBodyLines renders the red/green lines of a diff entry.
func formatDiffBodyLines(d mcp.DiffEntry) []string {
	out := make([]string, 0, len(d.Lines))
	for _, line := range d.Lines {
		line = session.SanitizeDisplayText(line)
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
