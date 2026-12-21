package session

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

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/protocol"
)

type Session struct {
	ID        string // "" = main chat
	Title     string
	IsThread  bool
	Archived  bool
	UpdatedMs int64
}

func (s Session) Label() string {
	if s.ID == "" {
		return i18n.T("main（主對話）")
	}
	if s.Title != "" {
		return s.Title
	}
	return s.ID
}

func ParseSessions(d map[string]any) []Session {
	raw, _ := d["sessions"].([]any)
	out := make([]Session, 0, len(raw)+1)
	seenMain := false
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		s := Session{
			Title:    protocol.StrField(m, "title"),
			IsThread: protocol.BoolField(m, "is_thread"),
			Archived: protocol.BoolField(m, "archived"),
		}
		s.ID = protocol.StrField(m, "session_id")
		if s.ID == "" {
			s.ID = protocol.StrField(m, "id")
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
		out = append([]Session{{ID: "", Title: "main"}}, out...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].ID == "") != (out[j].ID == "") {
			return out[i].ID == ""
		}
		return out[i].UpdatedMs > out[j].UpdatedMs
	})
	return out
}

func ListSessions(g *protocol.Gateway) ([]Session, error) {
	d, err := g.CallJSON("sessions.list", nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return ParseSessions(d), nil
}

// StartSession creates a persistent side chat and names it. A failed
// rename does not hide the new id.
func StartSession(g *protocol.Gateway, title string) (Session, error) {
	d, err := g.CallJSON("session.start", map[string]any{
		"method": "/api/session/start",
		"params": map[string]any{"origin": "fresh", "lifecycle": "persistent"},
	}, 30*time.Second)
	if err != nil {
		return Session{}, err
	}
	sid := protocol.StrField(d, "session_id")
	if sid == "" {
		sid = protocol.StrField(d, "id")
	}
	if sid == "" {
		return Session{}, errors.New(i18n.T("session.start 沒有回傳 session id"))
	}
	s := Session{ID: sid, Title: title, IsThread: true}
	if title != "" {
		if _, err := g.CallJSON("session.rename", map[string]any{
			"session_id": sid, "title": title,
		}, 30*time.Second); err != nil {
			s.Title = title // keep intended name locally
		}
	}
	return s, nil
}

// FindSession matches by exact id, id prefix, exact title, then
// case-insensitive title substring. "main" selects the main chat.
func FindSession(list []Session, query string) (Session, bool) {
	q := strings.TrimSpace(query)
	if strings.EqualFold(q, "main") || q == "主對話" {
		return Session{ID: "", Title: "main"}, true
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
	var matches []Session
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
	return Session{}, false
}

// EnsureNamedSession returns the existing session with this exact
// title, or creates it. This is how per-project / herdr defaults stay
// stable across restarts without polluting the main chat.
func EnsureNamedSession(g *protocol.Gateway, title string) (Session, error) {
	list, err := ListSessions(g)
	if err != nil {
		return Session{}, err
	}
	for _, s := range list {
		if s.ID != "" && !s.Archived && strings.EqualFold(s.Title, title) {
			return s, nil
		}
	}
	return StartSession(g, title)
}

// ResolveSessionArg turns a user-supplied name/id (or "main") into a
// session, creating a named one when create is true and none matches.
func ResolveSessionArg(g *protocol.Gateway, arg string, create bool) (Session, error) {
	if strings.EqualFold(strings.TrimSpace(arg), "main") || strings.TrimSpace(arg) == "主對話" {
		return Session{ID: "", Title: "main"}, nil
	}
	list, err := ListSessions(g)
	if err != nil {
		return Session{}, err
	}
	if s, ok := FindSession(list, arg); ok {
		return s, nil
	}
	if create {
		return StartSession(g, arg)
	}
	return Session{}, fmt.Errorf(i18n.T("找不到 session: %s（/session 看清單，/session new <名稱> 建立）"), arg)
}

// --- synced history rendering ---

type SyncMessage struct {
	Seq     int64
	ID      string
	Role    string // "user" or "assistant"
	Source  string // surface hint when the event carries one
	Text    string
	Widgets []DisplayWidget // payload.widgets (choice buttons, cards)
	// Attachments is payload.metadata.attachments (user uploads);
	// rendered as summary lines under the message text.
	Attachments []HistoryAttachment
	Images      []PresentationImage
	// ImageLines is the prepared half-block rendering of Images
	// (caption + block lines), filled by OnPrepareImageLines on the
	// sync goroutine before the message reaches the TUI.
	ImageLines []string
	// PresentationLines is the generic fallback rendering of a
	// non-image delta.presentation event (file, browser_task,
	// unknown cards): title + link, never silently dropped.
	PresentationLines []string
}

func EventSource(e map[string]any) string {
	p := protocol.EventPayload(e)
	// Prefer metadata.client_app_id (verified live gateway field,
	// e.g. "hatch-web") so an internal source like "runtime" never
	// shadows the real client origin.
	for _, src := range []map[string]any{p, e} {
		if md, ok := src["metadata"].(map[string]any); ok {
			if v := protocol.StrField(md, "client_app_id"); v != "" {
				return v
			}
		}
		if v := protocol.StrField(src, "client_app_id"); v != "" {
			return v
		}
	}
	for _, src := range []map[string]any{p, e} {
		for _, k := range []string{"source", "origin", "channel", "device", "surface", "client"} {
			if v := protocol.StrField(src, k); v != "" {
				return v
			}
		}
		if md, ok := src["metadata"].(map[string]any); ok {
			for _, k := range []string{"source", "origin", "channel", "device", "surface", "client"} {
				if v := protocol.StrField(md, k); v != "" {
					return v
				}
			}
		}
	}
	// Proactive background pushes are self-referential.
	target := protocol.StrField(e, "reply_to_message_id")
	if target == "" {
		target = protocol.StrField(p, "reply_to_message_id")
	}
	if target != "" && target == protocol.EventMessageID(e) {
		return "背景"
	}
	return ""
}

// SyncMessages extracts displayable user/assistant messages from
// history events, oldest first.
func SyncMessages(events []map[string]any) []SyncMessage {
	var out []SyncMessage
	for _, e := range events {
		name, _ := e["event_name"].(string)
		var role string
		switch name {
		case "message.user":
			role = "user"
		case "message.assistant":
			role = "assistant"
			if status, _ := protocol.EventPayload(e)["status"].(string); status == "" &&
				EventSource(e) != "背景" {
				continue // still being written; a later sync gets it whole
			}
		case "delta.presentation":
			// Presentation events carry no text body (display_text
			// is just the label): images render as half-block art,
			// every other kind gets a title+link fallback so no
			// card is silently dropped (tombstones render nil).
			images := ParsePresentationImages(e)
			lines := PresentationFallbackLines(e)
			if len(images) == 0 && len(lines) == 0 {
				continue
			}
			out = append(out, SyncMessage{
				Seq: protocol.EventSeq(e), ID: protocol.EventMessageID(e), Role: "assistant",
				Source: EventSource(e), Images: images,
				PresentationLines: lines,
			})
			continue
		default:
			continue
		}
		text := EventText(e)
		atts := ParseHistoryAttachments(e)
		if strings.TrimSpace(text) == "" && len(atts) == 0 {
			continue
		}
		out = append(out, SyncMessage{
			Seq: protocol.EventSeq(e), ID: protocol.EventMessageID(e), Role: role,
			Source: EventSource(e), Text: text,
			Widgets: ParseEventWidgets(e), Attachments: atts,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// DedupeSync returns messages not in seen and marks them seen.
func DedupeSync(msgs []SyncMessage, seen map[string]bool) []SyncMessage {
	var out []SyncMessage
	for _, m := range msgs {
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	return out
}

// ViaHCMarker is the legacy origin tag for hc terminal messages.
// It is only sent when message_prefix is enabled; by default the
// TUI labels hc origin from the local fingerprint record instead
// (see hc_sent.go). Old history carrying it is still stripped.
const ViaHCMarker = "[via hc]"

// OutgoingMessage prepares a user message for the gateway. Plain
// text by default; with "message_prefix": true it restores the
// legacy [project: <path>] scope line (plus [via hc] for terminal
// messages).
func OutgoingMessage(text string, viaHC bool) string {
	if !config.MessagePrefix() {
		return text
	}
	prefix := "[project: " + config.CurrentProject() + "]\n"
	if viaHC {
		prefix += ViaHCMarker + "\n"
	}
	return prefix + text
}

// StripMessageMarkers removes the legacy machine prefixes
// ([project: ...] scope line, [via hc] origin line, in either
// order) from messages sent before plain-text became the default
// (or with message_prefix enabled), and reports whether the
// message arrived via hc.
func StripMessageMarkers(text string) (clean string, viaHC bool) {
	clean, viaHC, _ = StripMessageMarkersInfo(text)
	return clean, viaHC
}

// StripMessageMarkersInfo is StripMessageMarkers plus the number
// of injected AGENTS.md files stripped, for the one-line TUI
// indicator. Markers and the injection block are stripped in any
// interleaving: the block may precede or follow the legacy
// [project:] / [via hc] lines depending on which surface sent it.
func StripMessageMarkersInfo(text string) (clean string, viaHC bool, agentsFiles int) {
	clean, info := SanitizeDisplay(text, nil)
	return clean, info.ViaHC, info.AgentsFiles
}
