package protocol

// Typed upstream chat event decoding and RPC helpers. All chat.* and fs.write
// RPC route names and raw map[string]any event field lookups live here.

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

const (
	EventMessageUser       = "message.user"
	EventMessageAssistant  = "message.assistant"
	EventDeltaPresentation = "delta.presentation"
)

// DeltaEvent is one parsed live record from chat.subscribe.
type DeltaEvent struct {
	Kind string // "append", "done", "tool", or ""
	Text string // chunk for append, full text for done, label for tool
}

// EventText extracts display text from a raw history event map.
func EventText(e map[string]any) string {
	p := EventPayload(e)
	if t, ok := p["display_text"].(string); ok && t != "" {
		return t
	}
	if t, ok := p["content"].(string); ok {
		return t
	}
	return ""
}

func isSelfReferentialReply(e map[string]any) bool {
	p := EventPayload(e)
	target := StrField(e, "reply_to_message_id")
	if target == "" {
		target = StrField(p, "reply_to_message_id")
	}
	return target != "" && target == EventMessageID(e)
}

// IsProactiveAssistantEvent reports whether an assistant history event is a
// proactive background push (self-referential reply_to_message_id).
func IsProactiveAssistantEvent(e map[string]any) bool {
	if e["event_name"] != EventMessageAssistant {
		return false
	}
	return isSelfReferentialReply(e)
}

// IsReplyEvent reports whether a history event is a genuine assistant reply
// after the baseline seq. Proactive pushes point reply_to_message_id at
// themselves; a reply still being written has no status yet.
func IsReplyEvent(e map[string]any, baseline int64) bool {
	if e["event_name"] != EventMessageAssistant {
		return false
	}
	if EventSeq(e) <= baseline {
		return false
	}
	if isSelfReferentialReply(e) {
		return false
	}
	if EventText(e) == "" {
		return false
	}
	if status, _ := EventPayload(e)["status"].(string); status == "" {
		return false // still being written
	}
	return true
}

// PartialReplyText returns in-progress assistant text after baseline, for
// display only. Final acceptance still requires IsReplyEvent.
func PartialReplyText(events []map[string]any, baseline int64) string {
	best := ""
	for _, e := range events {
		if e["event_name"] != EventMessageAssistant || EventSeq(e) <= baseline {
			continue
		}
		if isSelfReferentialReply(e) {
			continue
		}
		if t := EventText(e); len(t) > len(best) {
			best = t
		}
	}
	return best
}

// ParseDelta extracts displayable content from one ndjson record.
// Shapes per protocol notes: delta.text_append carries message_seq +
// text chunks; delta.message_done carries the full transcript. Field
// names vary, so read defensively and ignore anything unrecognized.
func ParseDelta(line []byte) DeltaEvent {
	var ev map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err != nil {
		return DeltaEvent{}
	}
	name := FirstStringField(ev, "event", "type", "event_name")
	p := EventPayload(ev)
	textOf := func(m map[string]any) string {
		for _, k := range []string{"text", "content", "display_text", "transcript", "delta"} {
			if t, ok := m[k].(string); ok && t != "" {
				return t
			}
		}
		return ""
	}
	switch {
	case strings.Contains(name, "text_append") || strings.Contains(name, "text_delta"):
		if t := textOf(p); t != "" {
			return DeltaEvent{Kind: "append", Text: t}
		}
		if t := textOf(ev); t != "" {
			return DeltaEvent{Kind: "append", Text: t}
		}
	case strings.Contains(name, "message_done") || strings.Contains(name, "message_complete"):
		if t := textOf(p); t != "" {
			return DeltaEvent{Kind: "done", Text: t}
		}
		if t := textOf(ev); t != "" {
			return DeltaEvent{Kind: "done", Text: t}
		}
	case strings.Contains(name, "tool") || strings.Contains(name, "activity"):
		label := ""
		for _, k := range []string{"activity_text", "tool_name", "name", "display_text", "text"} {
			if t, ok := p[k].(string); ok && t != "" {
				label = t
				break
			}
		}
		if label != "" {
			return DeltaEvent{Kind: "tool", Text: label}
		}
	}
	return DeltaEvent{}
}

// FetchChatHistory reads one session's raw history events ordered by seq.
// sessionID "" addresses the main chat.
func (g *Gateway) FetchChatHistory(sessionID string, limit int) ([]map[string]any, error) {
	params := map[string]any{"limit": limit}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	d, err := g.CallJSON("chat.history", params, 30*time.Second)
	if err != nil {
		return nil, err
	}
	raw, _ := d["chat_events"].([]any)
	events := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if e, ok := item.(map[string]any); ok {
			events = append(events, e)
		}
	}
	sort.Slice(events, func(i, j int) bool { return EventSeq(events[i]) < EventSeq(events[j]) })
	return events, nil
}

// OpenChatStream sends one chat turn via chat.stream and returns its echo
// stream channel.
func (g *Gateway) OpenChatStream(sessionID, nodeID string, items []map[string]any) (chan ServiceFrame, error) {
	params := map[string]any{
		"items":        items,
		"node_id":      nodeID,
		"capabilities": map[string]any{},
	}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	return g.OpenStream("chat.stream", params)
}

// WriteFSChunk uploads one chunk via fs.write.
func (g *Gateway) WriteFSChunk(params map[string]any) error {
	_, err := g.CallJSON("fs.write", params, 60*time.Second)
	return err
}
