package main

// Single source of truth for reverse-engineered Muse web/gateway endpoints,
// route table, and wire-level subscribe event parsing. When upstream Muse
// changes URLs, route paths, capabilities, or event names, updates stay
// isolated to this protocol layer without touching TUI, MCP, or job harness.

import (
	"bytes"
	"encoding/json"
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
	"egress.approvals":       {"egress.approvals", "GET", "/approvals", serviceSentinel},
	"egress.approval.decide": {"egress.approval.decide", "POST", "/approvals/{approval_id}/decide", serviceSentinel},
}

func isMuseCookieHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == museCookieDomain || h == "."+museCookieDomain
}

func (g *gateway) openChatSubscribe() (chan serviceFrame, error) {
	return g.openStream("chat.subscribe", map[string]any{
		"capabilities": chatSubscribeCapabilities,
	})
}

func (g *gateway) unreadCount() (map[string]any, error) {
	return g.callJSON("chat.unread_count", nil, 30*time.Second)
}

// gatewayEvent is one parsed chat.subscribe record consumed by the TUI and
// active-turn stream waiter.
type gatewayEvent struct {
	name       string
	sessionID  string
	change     string
	pending    []approval
	hasPending bool
}

// parseGatewayEvent extracts the fields upper layers act on from one
// ndjson subscribe record. ok=false for records we ignore.
func parseGatewayEvent(line []byte) (gatewayEvent, bool) {
	var ev map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err != nil {
		return gatewayEvent{}, false
	}
	name := ""
	for _, k := range []string{"event", "type", "event_name"} {
		if v, ok := ev[k].(string); ok && v != "" {
			name = v
			break
		}
	}
	p := eventPayload(ev)
	ge := gatewayEvent{name: name}
	ge.sessionID, _ = p["session_id"].(string)
	ge.change, _ = p["change"].(string)
	switch {
	case name == "sessions.updated":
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
		st, _ := p["status"].(string)
		switch strings.ToLower(st) {
		case "done", "completed", "finished", "failed", "error", "cancelled", "canceled":
			return ge, true
		}
	}
	return gatewayEvent{}, false
}
