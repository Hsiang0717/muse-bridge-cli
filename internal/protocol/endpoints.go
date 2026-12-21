package protocol

// Single source of truth for reverse-engineered Muse web/gateway endpoints,
// route table, and wire-level subscribe event parsing. When upstream Muse
// changes URLs, route paths, capabilities, or event names, updates stay
// isolated to this protocol layer without touching TUI, MCP, or job harness.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	MuseWebOrigin    = "https://muse.ai"
	MuseWebURL       = MuseWebOrigin + "/"
	MuseCookieDomain = "muse.ai"
	MuseVMHostSuffix = ".metaaivm.com"

	GatewayHost      = "hatch.metaaivm.com"
	HatchAppID       = "hatch-web"
	GatewayNoisePath = "/v1/noise"

	APIAuthCheckURL  = MuseWebOrigin + "/api/auth/check"
	APIHatchTokenURL = MuseWebOrigin + "/api/hatch/token"
	APISessionURL    = MuseWebOrigin + "/api/session"
	APIVMWakeURL     = MuseWebOrigin + "/api/hatch/vm/wake"
)

var chatSubscribeCapabilities = []any{"chat_cancel", "delta_stream"}

// Only the routes this core uses, from the web client's route table.
var routes = map[string]route{
	"chat.history":           {"chat.history", "GET", "/chat/history", serviceDaemon},
	"chat.stream":            {"chat.stream", "POST", "/chat/stream", serviceDaemon},
	"sessions.list":          {"sessions.list", "GET", "/api/session/list", serviceDaemon},
	"session.start":          {"session.start", "POST", "/session/start", serviceDaemon},
	"session.rename":         {"session.rename", "POST", "/session/rename", serviceDaemon},
	"identity":               {"identity", "GET", "/identity", serviceDaemon},
	"chat.unread_count":      {"chat.unread_count", "GET", "/chat/unread-count", serviceDaemon},
	"chat.subscribe":         {"chat.subscribe", "POST", "/chat/subscribe", serviceDaemon},
	"chat.cancel":            {"chat.cancel", "POST", "/chat/cancel", serviceDaemon},
	"fs.write":               {"fs.write", "POST", "/fs/write", serviceDaemon},
	"egress.approvals":       {"egress.approvals", "GET", "/approvals", serviceSentinel},
	"egress.approval.decide": {"egress.approval.decide", "POST", "/approvals/{approval_id}/decide", serviceSentinel},
}

func IsMuseCookieHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == MuseCookieDomain || h == "."+MuseCookieDomain
}

// FetchMediaRaw downloads one presentation media file through the
// gateway tunnel. The payload variants.original URL points at the VM
// host (<vm>.metaaivm.com/media/raw/<workspace path>), which does not
// resolve publicly; replaying its path as a daemon GET returns the raw
// bytes. Verified live 2026-12-20 (probe-history --fetch-media:
// 6606 bytes, sha256 identical to the workspace file).
func (g *Gateway) FetchMediaRaw(path string) ([]byte, error) {
	if !strings.HasPrefix(path, "/media/raw/") {
		return nil, fmt.Errorf("refusing non-media path %q", path)
	}
	return g.callRoute(route{"media.raw", http.MethodGet, path, serviceDaemon}, "media.raw", nil, 30*time.Second)
}

func (g *Gateway) OpenChatSubscribe() (chan ServiceFrame, error) {
	return g.OpenChatSubscribeSession("")
}

// OpenChatSubscribeSession scopes the subscription to one session.
// Verified live 2026-12-21 (probe-subscribe with/without
// --with-session-id while a subagent ran in the project session):
// a capabilities-only subscription snapshots the main chat
// (agent.status online, task.status pending_init count 0) and
// never pushes task/agent updates for side sessions; adding
// session_id delivers that session's task.status
// (active_subagent_count), agent.status (activity_code
// waiting_for_subagents/working/responding/online) and delta
// events. The TUI therefore runs both: global for cross-session
// wake-ups/approvals, scoped for the viewed session's activity.
func (g *Gateway) OpenChatSubscribeSession(sessionID string) (chan ServiceFrame, error) {
	params := map[string]any{
		"capabilities": chatSubscribeCapabilities,
	}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	return g.OpenStream("chat.subscribe", params)
}

func (g *Gateway) UnreadCount() (map[string]any, error) {
	return g.CallJSON("chat.unread_count", nil, 30*time.Second)
}

func (g *Gateway) CancelChat(sessionID string) (bool, error) {
	params := map[string]any{}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	d, err := g.CallJSON("chat.cancel", params, 10*time.Second)
	if err != nil {
		return false, err
	}
	cancelled, _ := d["cancelled"].(bool)
	return cancelled, nil
}

// GatewayEvent is one parsed chat.subscribe record consumed by the TUI and
// active-turn stream waiter.
type GatewayEvent struct {
	Name          string
	SessionID     string
	Change        string
	Pending       []Approval
	HasPending    bool
	StatusOnly    bool   // true for non-wake status updates (agent.status, model_lock.updated, non-terminal task.status)
	RemoteStatus  string // normalized status token (e.g. "running", "thinking", "idle", "completed")
	RemoteDetail  string // optional short detail/activity label
	HasModelLock  bool
	ModelLocked   bool
	ModelLockInfo string
	// ActiveSubagents is task.status payload.active_subagent_count
	// (verified live 2026-12-21); HasSubagentCount distinguishes a
	// real 0 from events that carry no count.
	ActiveSubagents  int
	HasSubagentCount bool
}

// EventSeq extracts the integer sequence number from a raw event map.
func EventSeq(e map[string]any) int64 {
	if v, ok := e["seq"].(float64); ok {
		return int64(v)
	}
	return 0
}

// EventPayload extracts the nested payload map from a raw event map.
func EventPayload(e map[string]any) map[string]any {
	if p, ok := e["payload"].(map[string]any); ok {
		return p
	}
	return map[string]any{}
}

// StrField extracts a string field from a JSON map.
func StrField(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// BoolField extracts a bool field from a JSON map.
func BoolField(m map[string]any, k string) bool {
	b, _ := m[k].(bool)
	return b
}

// FirstStringField returns the first non-empty trimmed string among keys.
func FirstStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}

// EventMessageID returns the message_id of an event, falling back to seq:<n>.
func EventMessageID(e map[string]any) string {
	p := EventPayload(e)
	if id := StrField(p, "message_id"); id != "" {
		return id
	}
	if id := StrField(e, "message_id"); id != "" {
		return id
	}
	return fmt.Sprintf("seq:%d", EventSeq(e))
}

// ParseGatewayEvent extracts the fields upper layers act on from one
// ndjson subscribe record. ok=false for records we ignore.
func ParseGatewayEvent(line []byte) (GatewayEvent, bool) {
	var ev map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err != nil {
		return GatewayEvent{}, false
	}
	name := FirstStringField(ev, "event", "type", "event_name")
	p := EventPayload(ev)
	ge := GatewayEvent{Name: name}
	ge.SessionID, _ = p["session_id"].(string)
	ge.Change, _ = p["change"].(string)
	switch {
	case name == "sessions.updated":
		if sess, ok := p["session"].(map[string]any); ok {
			ge.RemoteStatus = strings.ToLower(FirstStringField(sess, "status", "state"))
			ge.RemoteDetail = FirstStringField(sess, "activity_text", "detail")
		}
		return ge, true
	case strings.HasPrefix(name, "approvals."):
		ge.Pending = ParseApprovals(p, time.Now().UnixMilli())
		ge.HasPending = true
		return ge, true
	case strings.HasPrefix(name, "chat."):
		// Wake on message/completion events (main chat and threads),
		// skipping high-frequency typing/delta chatter.
		switch name {
		case "chat.delta", "chat.typing", "chat.cancel":
			return GatewayEvent{}, false
		}
		return ge, true
	case name == "task.status":
		// Verified live 2026-12-21 (probe-subscribe): payload is
		// {status, active_subagent_count, task_id, root_agent_id,
		// is_thread, session_id}; idle status is "pending_init".
		// There is no title/label detail field.
		st := strings.ToLower(FirstStringField(p, "status", "state"))
		detail := FirstStringField(p, "activity_text")
		if n, ok := p["active_subagent_count"].(float64); ok {
			ge.ActiveSubagents = int(n)
			ge.HasSubagentCount = true
		}
		switch st {
		case "done", "completed", "finished", "failed", "error", "cancelled", "canceled":
			ge.RemoteStatus = st
			ge.RemoteDetail = detail
			return ge, true
		}
		if st != "" || detail != "" || ge.HasSubagentCount {
			ge.StatusOnly = true
			ge.RemoteStatus = st
			ge.RemoteDetail = detail
			return ge, true
		}
	case name == "agent.status":
		// Verified live 2026-12-21 (probe-subscribe): payload is
		// {activity_code, activity_text, agent_id, is_thread,
		// session_id}; idle activity_code is "online". There is
		// no status/tool_name field; older guesses stay as
		// fallbacks only.
		st := strings.ToLower(FirstStringField(p, "activity_code", "status", "state", "phase", "activity"))
		detail := FirstStringField(p, "activity_text", "detail", "message")
		if agentMap, ok := p["agent"].(map[string]any); ok {
			if st == "" {
				st = strings.ToLower(FirstStringField(agentMap, "activity_code", "status", "state", "phase", "activity"))
			}
			if detail == "" {
				detail = FirstStringField(agentMap, "activity_text", "detail", "message")
			}
		}
		if st == "" {
			if b, ok := p["busy"].(bool); ok {
				if b {
					st = "working"
				} else {
					st = "idle"
				}
			} else if b, ok := p["active"].(bool); ok {
				if b {
					st = "working"
				} else {
					st = "idle"
				}
			}
		}
		if st == "" && detail == "" {
			return GatewayEvent{}, false
		}
		ge.StatusOnly = true
		ge.RemoteStatus = st
		ge.RemoteDetail = detail
		return ge, true
	case name == "model_lock.updated":
		locked, ok := p["locked"].(bool)
		if !ok {
			locked, ok = p["is_locked"].(bool)
		}
		if !ok {
			return GatewayEvent{}, false
		}
		// Verified live 2026-12-21: payload is {locked, version}
		// only; no model/reason text exists to show.
		ge.StatusOnly = true
		ge.HasModelLock = true
		ge.ModelLocked = locked
		return ge, true
	}
	return GatewayEvent{}, false
}
