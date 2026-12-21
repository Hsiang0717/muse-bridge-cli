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
	"strings"

	"muse/internal/i18n"
	"muse/internal/protocol"
)

// PresentationFallbackLines returns display lines for one
// non-image delta.presentation event, or nil when the event is
// not a presentation, is an image, or is a tombstone.
func PresentationFallbackLines(e map[string]any) []string {
	return RenderPresentationCard(protocol.ParsePresentationCard(e))
}

// RenderPresentationCard formats a decoded non-image presentation card
// into localized, sanitized transcript lines.
func RenderPresentationCard(card *protocol.PresentationCard) []string {
	if card == nil {
		return nil
	}
	title := SanitizeDisplayText(card.Title)
	fallback := card.Fallback
	link := card.Link
	label := i18n.T("卡片")
	switch card.Kind {
	case protocol.PresentationKindFile:
		label = i18n.T("檔案")
	case protocol.PresentationKindBrowserTask:
		label = i18n.T("瀏覽器任務")
	case "":
		// Unknown shape: still show whatever text exists.
	default:
		label = i18n.T("卡片:") + SanitizeDisplayText(card.Kind)
	}
	if title == "" {
		title = SanitizeDisplayText(FirstLine(fallback))
	}
	if title == "" && card.BrowserTask != nil {
		title = SanitizeDisplayText(card.BrowserTask.Title)
	}
	if title == "" && link == "" {
		return []string{"[" + label + i18n.T("，請在 App 查看]")}
	}
	lines := []string{"[" + label + "] " + title}
	if card.Kind == protocol.PresentationKindBrowserTask {
		lines = append(lines, browserTaskDetailLines(card.BrowserTask)...)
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
// detail fields as indented detail lines: localized status
// and step count, current site, page URL, and screenshot size.
// Missing fields simply omit their segment; a nil detail
// yields no lines (the title line still renders).
func browserTaskDetailLines(bt *protocol.BrowserTaskDetail) []string {
	if bt == nil {
		return nil
	}
	var lines []string
	var head []string
	if s := SanitizeDisplayText(bt.DisplayStatus); s != "" {
		head = append(head, s)
	}
	if bt.StepCount > 0 {
		head = append(head, fmt.Sprintf(i18n.T("%d 步"), bt.StepCount))
	}
	if node := SanitizeDisplayText(bt.NodeName); node != "" {
		head = append(head, node)
	}
	if len(head) > 0 {
		lines = append(lines, "  "+strings.Join(head, " · "))
	}
	domain := SanitizeDisplayText(bt.SiteDomain)
	pageTitle := strings.Join(strings.Fields(SanitizeDisplayText(bt.SitePageTitle)), " ")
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
	url := bt.TabURL
	if url == "" {
		url = bt.SiteURL
	}
	if url = SanitizeDisplayText(url); url != "" {
		lines = append(lines, "  "+url)
	}
	var meta []string
	if bt.ScreenshotWidth > 0 && bt.ScreenshotHeight > 0 {
		meta = append(meta, fmt.Sprintf("%dx%d", bt.ScreenshotWidth, bt.ScreenshotHeight))
	}
	if bt.ScreenshotBytes > 0 {
		meta = append(meta, HumanBytes(bt.ScreenshotBytes))
	}
	if len(meta) > 0 {
		lines = append(lines, i18n.T("  截圖 ")+strings.Join(meta, ", "))
	}
	return lines
}
