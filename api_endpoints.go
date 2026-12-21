package main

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
	museWebOrigin    = "https://muse.ai"
	museWebURL       = museWebOrigin + "/"
	museCookieDomain = "muse.ai"
	museVMHostSuffix = ".metaaivm.com"

	gatewayHost      = "hatch.metaaivm.com"
	hatchAppID       = "hatch-web"
	gatewayNoisePath = "/v1/noise"

	apiAuthCheckURL  = museWebOrigin + "/api/auth/check"
	apiHatchTokenURL = museWebOrigin + "/api/hatch/token"
	apiSessionURL    = museWebOrigin + "/api/session"
	apiVMWakeURL     = museWebOrigin + "/api/hatch/vm/wake"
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

func isMuseCookieHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == museCookieDomain || h == "."+museCookieDomain
}

// fetchMediaRaw downloads one presentation media file through the
// gateway tunnel. The payload variants.original URL points at the VM
// host (<vm>.metaaivm.com/media/raw/<workspace path>), which does not
// resolve publicly; replaying its path as a daemon GET returns the raw
// bytes. Verified live 2026-12-20 (probe-history --fetch-media:
// 6606 bytes, sha256 identical to the workspace file).
func (g *gateway) fetchMediaRaw(path string) ([]byte, error) {
	if !strings.HasPrefix(path, "/media/raw/") {
		return nil, fmt.Errorf("refusing non-media path %q", path)
	}
	return g.callRoute(route{"media.raw", http.MethodGet, path, serviceDaemon}, "media.raw", nil, 30*time.Second)
}

func (g *gateway) openChatSubscribe() (chan serviceFrame, error) {
	return g.openChatSubscribeSession("")
}

// openChatSubscribeSession scopes the subscription to one session.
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
func (g *gateway) openChatSubscribeSession(sessionID string) (chan serviceFrame, error) {
	params := map[string]any{
		"capabilities": chatSubscribeCapabilities,
	}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	return g.openStream("chat.subscribe", params)
}

func (g *gateway) unreadCount() (map[string]any, error) {
	return g.callJSON("chat.unread_count", nil, 30*time.Second)
}

func (g *gateway) cancelChat(sessionID string) (bool, error) {
	params := map[string]any{}
	if sessionID != "" {
		params["session_id"] = sessionID
	}
	d, err := g.callJSON("chat.cancel", params, 10*time.Second)
	if err != nil {
		return false, err
	}
	cancelled, _ := d["cancelled"].(bool)
	return cancelled, nil
}

// gatewayEvent is one parsed chat.subscribe record consumed by the TUI and
// active-turn stream waiter.
type gatewayEvent struct {
	name          string
	sessionID     string
	change        string
	pending       []approval
	hasPending    bool
	statusOnly    bool   // true for non-wake status updates (agent.status, model_lock.updated, non-terminal task.status)
	remoteStatus  string // normalized status token (e.g. "running", "thinking", "idle", "completed")
	remoteDetail  string // optional short detail/activity label
	hasModelLock  bool
	modelLocked   bool
	modelLockInfo string
	// activeSubagents is task.status payload.active_subagent_count
	// (verified live 2026-12-21); hasSubagentCount distinguishes a
	// real 0 from events that carry no count.
	activeSubagents  int
	hasSubagentCount bool
}

func firstStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}

// parseGatewayEvent extracts the fields upper layers act on from one
// ndjson subscribe record. ok=false for records we ignore.
func parseGatewayEvent(line []byte) (gatewayEvent, bool) {
	var ev map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err != nil {
		return gatewayEvent{}, false
	}
	name := firstStringField(ev, "event", "type", "event_name")
	p := eventPayload(ev)
	ge := gatewayEvent{name: name}
	ge.sessionID, _ = p["session_id"].(string)
	ge.change, _ = p["change"].(string)
	switch {
	case name == "sessions.updated":
		if sess, ok := p["session"].(map[string]any); ok {
			ge.remoteStatus = strings.ToLower(firstStringField(sess, "status", "state"))
			ge.remoteDetail = firstStringField(sess, "activity_text", "detail")
		}
		return ge, true
	case strings.HasPrefix(name, "approvals."):
		ge.pending = parseApprovals(p, time.Now().UnixMilli())
		ge.hasPending = true
		return ge, true
	case strings.HasPrefix(name, "chat."):
		// Wake on message/completion events (main chat and threads),
		// skipping high-frequency typing/delta chatter.
		switch name {
		case "chat.delta", "chat.typing", "chat.cancel":
			return gatewayEvent{}, false
		}
		return ge, true
	case name == "task.status":
		// Verified live 2026-12-21 (probe-subscribe): payload is
		// {status, active_subagent_count, task_id, root_agent_id,
		// is_thread, session_id}; idle status is "pending_init".
		// There is no title/label detail field.
		st := strings.ToLower(firstStringField(p, "status", "state"))
		detail := firstStringField(p, "activity_text")
		if n, ok := p["active_subagent_count"].(float64); ok {
			ge.activeSubagents = int(n)
			ge.hasSubagentCount = true
		}
		switch st {
		case "done", "completed", "finished", "failed", "error", "cancelled", "canceled":
			ge.remoteStatus = st
			ge.remoteDetail = detail
			return ge, true
		}
		if st != "" || detail != "" || ge.hasSubagentCount {
			ge.statusOnly = true
			ge.remoteStatus = st
			ge.remoteDetail = detail
			return ge, true
		}
	case name == "agent.status":
		// Verified live 2026-12-21 (probe-subscribe): payload is
		// {activity_code, activity_text, agent_id, is_thread,
		// session_id}; idle activity_code is "online". There is
		// no status/tool_name field; older guesses stay as
		// fallbacks only.
		st := strings.ToLower(firstStringField(p, "activity_code", "status", "state", "phase", "activity"))
		detail := firstStringField(p, "activity_text", "detail", "message")
		if agentMap, ok := p["agent"].(map[string]any); ok {
			if st == "" {
				st = strings.ToLower(firstStringField(agentMap, "activity_code", "status", "state", "phase", "activity"))
			}
			if detail == "" {
				detail = firstStringField(agentMap, "activity_text", "detail", "message")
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
			return gatewayEvent{}, false
		}
		ge.statusOnly = true
		ge.remoteStatus = st
		ge.remoteDetail = detail
		return ge, true
	case name == "model_lock.updated":
		locked, ok := p["locked"].(bool)
		if !ok {
			locked, ok = p["is_locked"].(bool)
		}
		if !ok {
			return gatewayEvent{}, false
		}
		// Verified live 2026-12-21: payload is {locked, version}
		// only; no model/reason text exists to show.
		ge.statusOnly = true
		ge.hasModelLock = true
		ge.modelLocked = locked
		return ge, true
	}
	return gatewayEvent{}, false
}
