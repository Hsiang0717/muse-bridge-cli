package main

// Session (side chat / thread) support. The main chat is session_id
// "" (omitted); a side chat is scoped by passing session_id to both
// chat.history and chat.stream. Sessions are created with
// session.start + session.rename (start ignores the title) and listed
// with sessions.list. Protocol shape per muse-cli research notes.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type session struct {
	ID        string // "" = main chat
	Title     string
	IsThread  bool
	Archived  bool
	UpdatedMs int64
}

func (s session) label() string {
	if s.ID == "" {
		return tr("main（主對話）")
	}
	if s.Title != "" {
		return s.Title
	}
	return s.ID
}

func parseSessions(d map[string]any) []session {
	raw, _ := d["sessions"].([]any)
	out := make([]session, 0, len(raw)+1)
	seenMain := false
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		s := session{
			Title:    strField(m, "title"),
			IsThread: boolField(m, "is_thread"),
			Archived: boolField(m, "archived"),
		}
		s.ID = strField(m, "session_id")
		if s.ID == "" {
			s.ID = strField(m, "id")
		}
		if v, ok := m["updated_at_ms"].(float64); ok {
			s.UpdatedMs = int64(v)
		}
		if !s.IsThread {
			// The primary entry is the main chat; normalize its id to
			// "" so history/send omit session_id for it.
			s.ID = ""
			if s.Title == "" {
				s.Title = "main"
			}
			seenMain = true
		}
		out = append(out, s)
	}
	if !seenMain {
		out = append([]session{{ID: "", Title: "main"}}, out...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].ID == "") != (out[j].ID == "") {
			return out[i].ID == ""
		}
		return out[i].UpdatedMs > out[j].UpdatedMs
	})
	return out
}

func strField(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func boolField(m map[string]any, k string) bool {
	b, _ := m[k].(bool)
	return b
}

func (g *gateway) listSessions() ([]session, error) {
	d, err := g.callJSON("sessions.list", nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return parseSessions(d), nil
}

// startSession creates a persistent side chat and names it. A failed
// rename does not hide the new id.
func (g *gateway) startSession(title string) (session, error) {
	d, err := g.callJSON("session.start", map[string]any{
		"method": "/api/session/start",
		"params": map[string]any{"origin": "fresh", "lifecycle": "persistent"},
	}, 30*time.Second)
	if err != nil {
		return session{}, err
	}
	sid := strField(d, "session_id")
	if sid == "" {
		sid = strField(d, "id")
	}
	if sid == "" {
		return session{}, errors.New(tr("session.start 沒有回傳 session id"))
	}
	s := session{ID: sid, Title: title, IsThread: true}
	if title != "" {
		if _, err := g.callJSON("session.rename", map[string]any{
			"session_id": sid, "title": title,
		}, 30*time.Second); err != nil {
			s.Title = title // keep intended name locally
		}
	}
	return s, nil
}

// findSession matches by exact id, id prefix, exact title, then
// case-insensitive title substring. "main" selects the main chat.
func findSession(list []session, query string) (session, bool) {
	q := strings.TrimSpace(query)
	if strings.EqualFold(q, "main") || q == "主對話" {
		return session{ID: "", Title: "main"}, true
	}
	for _, s := range list {
		if s.ID != "" && s.ID == q {
			return s, true
		}
	}
	for _, s := range list {
		if strings.EqualFold(s.Title, q) && s.ID != "" {
			return s, true
		}
	}
	var matches []session
	for _, s := range list {
		if s.Archived {
			continue
		}
		if s.ID != "" && (strings.HasPrefix(s.ID, q) ||
			strings.Contains(strings.ToLower(s.Title), strings.ToLower(q))) {
			matches = append(matches, s)
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return session{}, false
}

// ensureNamedSession returns the existing session with this exact
// title, or creates it. This is how per-project / herdr defaults stay
// stable across restarts without polluting the main chat.
func (g *gateway) ensureNamedSession(title string) (session, error) {
	list, err := g.listSessions()
	if err != nil {
		return session{}, err
	}
	for _, s := range list {
		if s.ID != "" && !s.Archived && strings.EqualFold(s.Title, title) {
			return s, nil
		}
	}
	return g.startSession(title)
}

// resolveSessionArg turns a user-supplied name/id (or "main") into a
// session, creating a named one when create is true and none matches.
func (g *gateway) resolveSessionArg(arg string, create bool) (session, error) {
	if strings.EqualFold(strings.TrimSpace(arg), "main") || strings.TrimSpace(arg) == "主對話" {
		return session{ID: "", Title: "main"}, nil
	}
	list, err := g.listSessions()
	if err != nil {
		return session{}, err
	}
	if s, ok := findSession(list, arg); ok {
		return s, nil
	}
	if create {
		return g.startSession(arg)
	}
	return session{}, fmt.Errorf(tr("找不到 session: %s（/session 看清單，/session new <名稱> 建立）"), arg)
}

// --- synced history rendering ---

type syncMessage struct {
	Seq     int64
	ID      string
	Role    string // "user" or "assistant"
	Source  string // surface hint when the event carries one
	Text    string
	Widgets []displayWidget // payload.widgets (choice buttons, cards)
	// Attachments is payload.metadata.attachments (user uploads);
	// rendered as summary lines under the message text.
	Attachments []historyAttachment
	Images      []presentationImage
	// ImageLines is the prepared half-block rendering of Images
	// (caption + block lines), filled by prepareImageLines on the
	// sync goroutine before the message reaches the TUI.
	ImageLines []string
	// PresentationLines is the generic fallback rendering of a
	// non-image delta.presentation event (file, browser_task,
	// unknown cards): title + link, never silently dropped.
	PresentationLines []string
}

func eventMessageID(e map[string]any) string {
	p := eventPayload(e)
	if id := strField(p, "message_id"); id != "" {
		return id
	}
	if id := strField(e, "message_id"); id != "" {
		return id
	}
	return fmt.Sprintf("seq:%d", eventSeq(e))
}

func eventSource(e map[string]any) string {
	p := eventPayload(e)
	// Prefer metadata.client_app_id (verified live gateway field,
	// e.g. "hatch-web") so an internal source like "runtime" never
	// shadows the real client origin.
	for _, src := range []map[string]any{p, e} {
		if md, ok := src["metadata"].(map[string]any); ok {
			if v := strField(md, "client_app_id"); v != "" {
				return v
			}
		}
		if v := strField(src, "client_app_id"); v != "" {
			return v
		}
	}
	for _, src := range []map[string]any{p, e} {
		for _, k := range []string{"source", "origin", "channel", "device", "surface", "client"} {
			if v := strField(src, k); v != "" {
				return v
			}
		}
		if md, ok := src["metadata"].(map[string]any); ok {
			for _, k := range []string{"source", "origin", "channel", "device", "surface", "client"} {
				if v := strField(md, k); v != "" {
					return v
				}
			}
		}
	}
	// Proactive background pushes are self-referential.
	target := strField(e, "reply_to_message_id")
	if target == "" {
		target = strField(p, "reply_to_message_id")
	}
	if target != "" && target == eventMessageID(e) {
		return "背景"
	}
	return ""
}

// syncMessages extracts displayable user/assistant messages from
// history events, oldest first.
func syncMessages(events []map[string]any) []syncMessage {
	var out []syncMessage
	for _, e := range events {
		name, _ := e["event_name"].(string)
		var role string
		switch name {
		case "message.user":
			role = "user"
		case "message.assistant":
			role = "assistant"
			if status, _ := eventPayload(e)["status"].(string); status == "" &&
				eventSource(e) != "背景" {
				continue // still being written; a later sync gets it whole
			}
		case "delta.presentation":
			// Presentation events carry no text body (display_text
			// is just the label): images render as half-block art,
			// every other kind gets a title+link fallback so no
			// card is silently dropped (tombstones render nil).
			images := parsePresentationImages(e)
			lines := presentationFallbackLines(e)
			if len(images) == 0 && len(lines) == 0 {
				continue
			}
			out = append(out, syncMessage{
				Seq: eventSeq(e), ID: eventMessageID(e), Role: "assistant",
				Source: eventSource(e), Images: images,
				PresentationLines: lines,
			})
			continue
		default:
			continue
		}
		text := eventText(e)
		atts := parseHistoryAttachments(e)
		if strings.TrimSpace(text) == "" && len(atts) == 0 {
			continue
		}
		out = append(out, syncMessage{
			Seq: eventSeq(e), ID: eventMessageID(e), Role: role,
			Source: eventSource(e), Text: text,
			Widgets: parseEventWidgets(e), Attachments: atts,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// dedupeSync returns messages not in seen and marks them seen.
func dedupeSync(msgs []syncMessage, seen map[string]bool) []syncMessage {
	var out []syncMessage
	for _, m := range msgs {
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

// viaHCMarker is the legacy origin tag for hc terminal messages.
// It is only sent when message_prefix is enabled; by default the
// TUI labels hc origin from the local fingerprint record instead
// (see hc_sent.go). Old history carrying it is still stripped.
const viaHCMarker = "[via hc]"

// outgoingMessage prepares a user message for the gateway. Plain
// text by default; with "message_prefix": true it restores the
// legacy [project: <path>] scope line (plus [via hc] for terminal
// messages).
func outgoingMessage(text string, viaHC bool) string {
	if !messagePrefix() {
		return text
	}
	prefix := "[project: " + currentProject() + "]\n"
	if viaHC {
		prefix += viaHCMarker + "\n"
	}
	return prefix + text
}

// stripMessageMarkers removes the legacy machine prefixes
// ([project: ...] scope line, [via hc] origin line, in either
// order) from messages sent before plain-text became the default
// (or with message_prefix enabled), and reports whether the
// message arrived via hc.
func stripMessageMarkers(text string) (clean string, viaHC bool) {
	clean, viaHC, _ = stripMessageMarkersInfo(text)
	return clean, viaHC
}

// stripMessageMarkersInfo is stripMessageMarkers plus the number
// of injected AGENTS.md files stripped, for the one-line TUI
// indicator. Markers and the injection block are stripped in any
// interleaving: the block may precede or follow the legacy
// [project:] / [via hc] lines depending on which surface sent it.
func stripMessageMarkersInfo(text string) (clean string, viaHC bool, agentsFiles int) {
	clean, info := sanitizeDisplay(text, nil)
	return clean, info.viaHC, info.agentsFiles
}
