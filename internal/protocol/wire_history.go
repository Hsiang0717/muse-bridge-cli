package protocol

// Strongly-typed decoding of reverse-engineered chat.history records:
// source attribution (including client_app_id precedence and self-referential
// proactive pushes), payload.widgets, payload.metadata.attachments, and
// delta.presentation (image, file, browser_task, tombstone, unknown cards).

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
)

const (
	PresentationKindImage       = "image"
	PresentationKindFile        = "file"
	PresentationKindBrowserTask = "browser_task"

	// ProactiveSourceHint marks self-referential background pushes so upper
	// layers treat them distinctly from in-progress assistant replies.
	ProactiveSourceHint = "背景"
)

var presentationLinkRe = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)\)`)

// DisplayWidget is one gateway widget attached to a message.
type DisplayWidget struct {
	ID       string
	Kind     string // "option" for choice buttons; anything else is a card
	Options  []string
	Selected string // state.data.selectedText, set once tapped in the App
	Fallback string
}

// HistoryAttachment represents one user-uploaded attachment in synced history.
type HistoryAttachment struct {
	Filename      string
	Kind          string
	Mime          string
	Caption       string
	Transcription string
	Bytes         int64
	Width         int
	Height        int
}

// PresentationImage is one image from a delta.presentation event.
type PresentationImage struct {
	Label         string
	MIME          string
	SandboxPath   string // sandbox://workspace/… as emitted
	URLPath       string // /media/raw/… path replayed via the gateway
	ByteLen       int64
	Missing       bool
	PublicationID string
}

// BrowserTaskDetail holds the verified live browser_task payload.data fields.
type BrowserTaskDetail struct {
	Title            string
	DisplayStatus    string
	Status           string
	StepCount        int
	NodeName         string
	SiteDomain       string
	SitePageTitle    string
	SiteURL          string
	TabURL           string
	ScreenshotWidth  int
	ScreenshotHeight int
	ScreenshotBytes  int64
}

// PresentationCard is the decoded form of a non-image, non-tombstone
// delta.presentation event.
type PresentationCard struct {
	Kind        string
	Title       string
	Fallback    string
	Link        string
	BrowserTask *BrowserTaskDetail
}

// HistoryRecordKind classifies a displayable history record.
type HistoryRecordKind string

const (
	HistoryKindUser         HistoryRecordKind = "user"
	HistoryKindAssistant    HistoryRecordKind = "assistant"
	HistoryKindPresentation HistoryRecordKind = "presentation"
)

// HistoryRecord is one strongly-typed decoded chat.history event.
type HistoryRecord struct {
	Seq         int64
	ID          string
	Kind        HistoryRecordKind
	Status      string
	Source      string
	Text        string
	Widgets     []DisplayWidget
	Attachments []HistoryAttachment
	Images      []PresentationImage
	Card        *PresentationCard
}

// ExtractEventSource resolves the origin hint of a raw history event.
// Prefers metadata.client_app_id / client_app_id (e.g. "hatch-web" or numeric
// Android app id) so internal source="runtime" never shadows the real client.
func ExtractEventSource(e map[string]any) string {
	p := EventPayload(e)
	for _, src := range []map[string]any{p, e} {
		if md, ok := src["metadata"].(map[string]any); ok {
			if v := StrField(md, "client_app_id"); v != "" {
				return v
			}
		}
		if v := StrField(src, "client_app_id"); v != "" {
			return v
		}
	}
	for _, src := range []map[string]any{p, e} {
		for _, k := range []string{"source", "origin", "channel", "device", "surface", "client"} {
			if v := StrField(src, k); v != "" {
				return v
			}
		}
		if md, ok := src["metadata"].(map[string]any); ok {
			for _, k := range []string{"source", "origin", "channel", "device", "surface", "client"} {
				if v := StrField(md, k); v != "" {
					return v
				}
			}
		}
	}
	if isSelfReferentialReply(e) {
		return ProactiveSourceHint
	}
	return ""
}

// ParseEventWidgets extracts payload.widgets from a history event.
func ParseEventWidgets(e map[string]any) []DisplayWidget {
	raw, _ := EventPayload(e)["widgets"].([]any)
	var out []DisplayWidget
	for _, item := range raw {
		w, ok := item.(map[string]any)
		if !ok {
			continue
		}
		dw := DisplayWidget{
			ID:       StrField(w, "widget_id"),
			Kind:     StrField(w, "kind"),
			Fallback: StrField(w, "fallback_text"),
		}
		if data, ok := w["data"].(map[string]any); ok {
			if opts, ok := data["options"].([]any); ok {
				for _, o := range opts {
					if s, ok := o.(string); ok && strings.TrimSpace(s) != "" {
						dw.Options = append(dw.Options, s)
					}
				}
			}
		}
		if state, ok := w["state"].(map[string]any); ok {
			if sd, ok := state["data"].(map[string]any); ok {
				dw.Selected = StrField(sd, "selectedText")
			}
		}
		out = append(out, dw)
	}
	return out
}

// ParseHistoryAttachments extracts payload.metadata.attachments from a history event.
func ParseHistoryAttachments(e map[string]any) []HistoryAttachment {
	md, _ := EventPayload(e)["metadata"].(map[string]any)
	raw, _ := md["attachments"].([]any)
	var out []HistoryAttachment
	for _, item := range raw {
		a, ok := item.(map[string]any)
		if !ok {
			continue
		}
		att := HistoryAttachment{
			Filename:      StrField(a, "filename"),
			Kind:          StrField(a, "kind"),
			Mime:          StrField(a, "mime_type"),
			Caption:       StrField(a, "caption"),
			Transcription: StrField(a, "transcription"),
		}
		if n, ok := a["bytes_len"].(float64); ok {
			att.Bytes = int64(n)
		}
		if n, ok := a["width"].(float64); ok {
			att.Width = int(n)
		}
		if n, ok := a["height"].(float64); ok {
			att.Height = int(n)
		}
		out = append(out, att)
	}
	return out
}

// ParsePresentationImages extracts images from a delta.presentation image event.
// Non-presentation events and non-image kinds return nil.
func ParsePresentationImages(e map[string]any) []PresentationImage {
	if e["event_name"] != EventDeltaPresentation {
		return nil
	}
	p := EventPayload(e)
	if StrField(p, "kind") != PresentationKindImage {
		return nil
	}
	data, _ := p["data"].(map[string]any)
	rawImages, _ := data["images"].([]any)
	var out []PresentationImage
	for _, raw := range rawImages {
		img, _ := raw.(map[string]any)
		if img == nil {
			continue
		}
		pi := PresentationImage{
			Label:         StrField(img, "label"),
			MIME:          StrField(img, "mime"),
			SandboxPath:   StrField(img, "path"),
			PublicationID: StrField(img, "publication_id"),
		}
		if n, ok := img["byte_len"].(float64); ok {
			pi.ByteLen = int64(n)
		}
		pi.Missing, _ = img["missing"].(bool)
		if variants, ok := img["variants"].(map[string]any); ok {
			if orig := StrField(variants, "original"); orig != "" {
				if u, err := url.Parse(orig); err == nil {
					pi.URLPath = u.Path
				}
			}
		}
		out = append(out, pi)
	}
	return out
}

// ParsePresentationCard extracts a non-image, non-tombstone delta.presentation
// event into a strongly-typed PresentationCard, or nil when ignored.
func ParsePresentationCard(e map[string]any) *PresentationCard {
	if e["event_name"] != EventDeltaPresentation {
		return nil
	}
	p := EventPayload(e)
	kind := StrField(p, "kind")
	if kind == PresentationKindImage {
		return nil
	}
	if strings.Contains(EventMessageID(e), "tombstone") ||
		strings.Contains(StrField(p, "id"), "tombstone") {
		return nil
	}
	card := &PresentationCard{
		Kind:     kind,
		Title:    StrField(p, "display_text"),
		Fallback: strings.TrimSpace(StrField(p, "fallback_text")),
	}
	if m := presentationLinkRe.FindStringSubmatch(card.Fallback); m != nil {
		card.Link = m[2]
		if card.Title == "" {
			card.Title = m[1]
		}
	}
	if kind == PresentationKindBrowserTask {
		if data, ok := p["data"].(map[string]any); ok {
			bt := &BrowserTaskDetail{
				Title:         FirstStringField(data, "title", "activity_title"),
				DisplayStatus: FirstStringField(data, "display_status", "status"),
				Status:        StrField(data, "status"),
				NodeName:      StrField(data, "node_name"),
			}
			if n, ok := data["step_count"].(float64); ok && n > 0 {
				bt.StepCount = int(n)
			}
			if site, ok := data["current_site"].(map[string]any); ok {
				bt.SiteDomain = StrField(site, "domain")
				bt.SitePageTitle = StrField(site, "page_title")
				bt.SiteURL = StrField(site, "url")
			}
			if tab, ok := data["latest_tab"].(map[string]any); ok {
				bt.TabURL = StrField(tab, "url")
			}
			if shot, ok := data["latest_screenshot"].(map[string]any); ok {
				if w, ok := shot["width"].(float64); ok && w > 0 {
					bt.ScreenshotWidth = int(w)
				}
				if h, ok := shot["height"].(float64); ok && h > 0 {
					bt.ScreenshotHeight = int(h)
				}
				if n, ok := shot["bytes"].(float64); ok && n > 0 {
					bt.ScreenshotBytes = int64(n)
				}
			}
			card.BrowserTask = bt
		}
	}
	return card
}

// DecodeHistoryEvents converts raw chat.history event maps into strongly-typed
// HistoryRecords sorted oldest-first by seq.
func DecodeHistoryEvents(events []map[string]any) []HistoryRecord {
	var out []HistoryRecord
	for _, e := range events {
		name, _ := e["event_name"].(string)
		switch name {
		case EventMessageUser:
			out = append(out, HistoryRecord{
				Seq:         EventSeq(e),
				ID:          EventMessageID(e),
				Kind:        HistoryKindUser,
				Source:      ExtractEventSource(e),
				Text:        EventText(e),
				Widgets:     ParseEventWidgets(e),
				Attachments: ParseHistoryAttachments(e),
			})
		case EventMessageAssistant:
			status, _ := EventPayload(e)["status"].(string)
			out = append(out, HistoryRecord{
				Seq:         EventSeq(e),
				ID:          EventMessageID(e),
				Kind:        HistoryKindAssistant,
				Status:      status,
				Source:      ExtractEventSource(e),
				Text:        EventText(e),
				Widgets:     ParseEventWidgets(e),
				Attachments: ParseHistoryAttachments(e),
			})
		case EventDeltaPresentation:
			out = append(out, HistoryRecord{
				Seq:    EventSeq(e),
				ID:     EventMessageID(e),
				Kind:   HistoryKindPresentation,
				Source: ExtractEventSource(e),
				Images: ParsePresentationImages(e),
				Card:   ParsePresentationCard(e),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}
