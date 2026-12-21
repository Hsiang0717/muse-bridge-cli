package session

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
//
// Verified live 2026-12-21 (probe-history, main): browser_task
// payload.data also carries {activity_title, current_site{domain,
// page_title,url}, display_state, display_status, latest_tab{
// title,url}, latest_screenshot{bytes,width,height,...},
// node_name, status, step_count, title}; those render as detail
// lines under the title instead of being dropped.

import (
	"fmt"
	"regexp"
	"strings"

	"muse/internal/i18n"
	"muse/internal/protocol"
)

var presentationLinkRe = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)\)`)

// PresentationFallbackLines returns display lines for one
// non-image delta.presentation event, or nil when the event is
// not a presentation, is an image, or is a tombstone.
func PresentationFallbackLines(e map[string]any) []string {
	if e["event_name"] != "delta.presentation" {
		return nil
	}
	p := protocol.EventPayload(e)
	kind := protocol.StrField(p, "kind")
	if kind == "image" {
		return nil
	}
	if strings.Contains(protocol.EventMessageID(e), "tombstone") ||
		strings.Contains(protocol.StrField(p, "id"), "tombstone") {
		return nil
	}
	title := SanitizeDisplayText(protocol.StrField(p, "display_text"))
	fallback := strings.TrimSpace(protocol.StrField(p, "fallback_text"))
	link := ""
	if m := presentationLinkRe.FindStringSubmatch(fallback); m != nil {
		link = m[2]
		if title == "" {
			title = SanitizeDisplayText(m[1])
		}
	}
	label := i18n.T("卡片")
	switch kind {
	case "file":
		label = i18n.T("檔案")
	case "browser_task":
		label = i18n.T("瀏覽器任務")
	case "":
		// Unknown shape: still show whatever text exists.
	default:
		label = i18n.T("卡片:") + SanitizeDisplayText(kind)
	}
	if title == "" {
		title = SanitizeDisplayText(FirstLine(fallback))
	}
	if title == "" && kind == "browser_task" {
		if data, ok := p["data"].(map[string]any); ok {
			title = SanitizeDisplayText(protocol.FirstStringField(data, "title", "activity_title"))
		}
	}
	if title == "" && link == "" {
		return []string{"[" + label + i18n.T("，請在 App 查看]")}
	}
	lines := []string{"[" + label + "] " + title}
	if kind == "browser_task" {
		lines = append(lines, browserTaskDetailLines(p)...)
	}
	if link != "" {
		lines = append(lines, "  "+SanitizeDisplayText(link))
	} else if fb := SanitizeDisplayText(fallback); fb != "" && fb != title {
		for _, l := range strings.Split(fb, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, "  "+l)
			}
		}
	}
	return lines
}

// browserTaskDetailLines renders the verified browser_task
// payload.data fields as indented detail lines: localized status
// and step count, current site, page URL, and screenshot size.
// Missing fields simply omit their segment; a payload without
// data yields no lines (the title line still renders).
func browserTaskDetailLines(p map[string]any) []string {
	data, ok := p["data"].(map[string]any)
	if !ok {
		return nil
	}
	var lines []string
	var head []string
	if s := SanitizeDisplayText(protocol.FirstStringField(data, "display_status", "status")); s != "" {
		head = append(head, s)
	}
	if n, ok := data["step_count"].(float64); ok && n > 0 {
		head = append(head, fmt.Sprintf(i18n.T("%d 步"), int(n)))
	}
	if node := SanitizeDisplayText(protocol.StrField(data, "node_name")); node != "" {
		head = append(head, node)
	}
	if len(head) > 0 {
		lines = append(lines, "  "+strings.Join(head, " · "))
	}
	site, _ := data["current_site"].(map[string]any)
	if site != nil {
		domain := SanitizeDisplayText(protocol.StrField(site, "domain"))
		pageTitle := strings.Join(strings.Fields(SanitizeDisplayText(protocol.StrField(site, "page_title"))), " ")
		if r := []rune(pageTitle); len(r) > 60 {
			pageTitle = string(r[:60]) + "…"
		}
		switch {
		case domain != "" && pageTitle != "":
			lines = append(lines, "  "+domain+" — "+pageTitle)
		case domain != "":
			lines = append(lines, "  "+domain)
		case pageTitle != "":
			lines = append(lines, "  "+pageTitle)
		}
	}
	url := ""
	if tab, ok := data["latest_tab"].(map[string]any); ok {
		url = protocol.StrField(tab, "url")
	}
	if url == "" && site != nil {
		url = protocol.StrField(site, "url")
	}
	if url = SanitizeDisplayText(url); url != "" {
		lines = append(lines, "  "+url)
	}
	if shot, ok := data["latest_screenshot"].(map[string]any); ok {
		var meta []string
		w, wok := shot["width"].(float64)
		h, hok := shot["height"].(float64)
		if wok && hok && w > 0 && h > 0 {
			meta = append(meta, fmt.Sprintf("%dx%d", int(w), int(h)))
		}
		if n, ok := shot["bytes"].(float64); ok && n > 0 {
			meta = append(meta, HumanBytes(int64(n)))
		}
		if len(meta) > 0 {
			lines = append(lines, i18n.T("  截圖 ")+strings.Join(meta, ", "))
		}
	}
	return lines
}
