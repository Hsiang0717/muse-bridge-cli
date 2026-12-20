package main

// Generic fallback for non-image delta.presentation events, so a
// card the TUI cannot render richly is never silently dropped:
// at least its title and link reach the transcript.
//
// Verified live 2026-12-20 via probe-history (main + muse-agent
// sessions): payload.kind is "file" (display_text=title,
// fallback_text="[title](sandbox://workspace/...)\n") or
// "browser_task" (display_text=fallback_text=task title).
// Browser-task tombstones repeat the same payload with a
// "browser-task-tombstone:" message_id; they mark removal of the
// live card, so they render nothing. Image presentations are
// handled in tui_image.go and excluded here.

import (
	"regexp"
	"strings"
)

var presentationLinkRe = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)\)`)

// presentationFallbackLines returns display lines for one
// non-image delta.presentation event, or nil when the event is
// not a presentation, is an image, or is a tombstone.
func presentationFallbackLines(e map[string]any) []string {
	if e["event_name"] != "delta.presentation" {
		return nil
	}
	p := eventPayload(e)
	kind := strField(p, "kind")
	if kind == "image" {
		return nil
	}
	if strings.Contains(eventMessageID(e), "tombstone") ||
		strings.Contains(strField(p, "id"), "tombstone") {
		return nil
	}
	title := sanitizeDisplayText(strField(p, "display_text"))
	fallback := strings.TrimSpace(strField(p, "fallback_text"))
	link := ""
	if m := presentationLinkRe.FindStringSubmatch(fallback); m != nil {
		link = m[2]
		if title == "" {
			title = sanitizeDisplayText(m[1])
		}
	}
	label := "卡片"
	switch kind {
	case "file":
		label = "檔案"
	case "browser_task":
		label = "瀏覽器任務"
	case "":
		// Unknown shape: still show whatever text exists.
	default:
		label = "卡片:" + sanitizeDisplayText(kind)
	}
	if title == "" {
		title = sanitizeDisplayText(firstLine(fallback))
	}
	if title == "" && link == "" {
		return []string{"[" + label + "，請在 App 查看]"}
	}
	lines := []string{"[" + label + "] " + title}
	if link != "" {
		lines = append(lines, "  "+sanitizeDisplayText(link))
	} else if fb := sanitizeDisplayText(fallback); fb != "" && fb != title {
		for _, l := range strings.Split(fb, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, "  "+l)
			}
		}
	}
	return lines
}
