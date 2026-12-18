package main

// Event-driven sync: one long-lived chat.subscribe stream replaces
// timed polling. Verified live 2026-12-18 (probe-subscribe):
// the default subscription (stream_scope=all) pushes
// sessions.updated for thread activity with payload.session_id,
// approvals.snapshot with payload.pending_approvals, plus
// agent.status / task.status / model_lock.updated. Delta text
// events only cover the main chat, so sessions.updated is the
// wake-up signal for side sessions: on wake, history is pulled
// once (event-triggered, not timed) and remains the source of
// truth for reply_to, option payloads and dedupe.

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// startEventsCmd launches the subscribe goroutine once. Events
// are delivered through progCell, like streaming partials.
func startEventsCmd(m tuiModel) tea.Cmd {
	return func() tea.Msg {
		if m.events != nil {
			m.events.start(m.sender)
		}
		return nil
	}
}

// gatewayEvent is one parsed chat.subscribe record the TUI acts on.
type gatewayEvent struct {
	name       string
	sessionID  string
	change     string
	pending    []approval
	hasPending bool
}

// parseGatewayEvent extracts the fields the TUI needs from one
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

// State-aware adaptive reconciliation constants.
const (
	syncWarmWindow       = 25 * time.Second
	syncWarmInterval     = 3 * time.Second
	syncActiveInterval   = 3 * time.Second
	syncIdleInterval     = 60 * time.Second
	syncFollowUpDelay    = 1500 * time.Millisecond
	syncErrorBaseBackoff = 5 * time.Second
	syncErrorMaxBackoff  = 60 * time.Second
	streamIdleTimeout    = 90 * time.Second
)

// syncReconcileState captures the TUI state needed to decide whether
// a safety-net history reconciliation should run on the current tick.
type syncReconcileState struct {
	Now            time.Time
	SessReady      bool
	Busy           bool
	InFlight       bool
	PendingPartial bool
	SyncErrCount   int
	LastSyncAt     time.Time
	LastActivityAt time.Time
	FollowUpAt     time.Time // one-shot post-event debounce when initial wake saw 0 new msgs
}

// reconcileInterval chooses the adaptive safety-net interval based
// on current turn/activity state rather than blind fixed polling:
//   - Error recovery: exponential backoff 5s -> 10s -> 20s -> 40s -> 60s
//   - Active/interrupted turn awaiting completion: 5s
//   - Warm window (recent event/send/audit activity within 30s): 8s
//   - Idle: 60s low-frequency safety net
func reconcileInterval(st syncReconcileState) time.Duration {
	if st.SyncErrCount > 0 {
		d := syncErrorBaseBackoff
		for i := 1; i < st.SyncErrCount && d < syncErrorMaxBackoff; i++ {
			d *= 2
		}
		if d > syncErrorMaxBackoff {
			d = syncErrorMaxBackoff
		}
		return d
	}
	if st.PendingPartial {
		return syncActiveInterval
	}
	if !st.LastActivityAt.IsZero() && st.Now.Sub(st.LastActivityAt) <= syncWarmWindow {
		return syncWarmInterval
	}
	return syncIdleInterval
}

// shouldReconcile reports whether a safety-net sync should fire now.
func shouldReconcile(st syncReconcileState) bool {
	if !st.SessReady || st.Busy || st.InFlight {
		return false
	}
	if !st.FollowUpAt.IsZero() && !st.Now.Before(st.FollowUpAt) {
		return true
	}
	if st.LastSyncAt.IsZero() {
		return false
	}
	return st.Now.Sub(st.LastSyncAt) >= reconcileInterval(st)
}

// eventWakeMsg is delivered to the TUI loop when the subscribe
// stream reports activity, or when it reconnects after a drop
// (reconnected=true means: catch up once, events may have been
// missed while disconnected).
type eventWakeMsg struct {
	ev          gatewayEvent
	reconnected bool
}

// subscribeSource owns the long-lived subscribe goroutine. Started
// once per TUI; reconnects with backoff forever. It never polls:
// between events it blocks on the stream channel.
type subscribeSource struct {
	once sync.Once
}

func (e *subscribeSource) start(s *gatewaySender) {
	e.once.Do(func() { go e.loop(s) })
}

func (e *subscribeSource) loop(s *gatewaySender) {
	backoff := time.Second
	connectedOnce := false
	for {
		gw, _, err := s.get()
		if err == nil {
			var ch chan serviceFrame
			ch, err = gw.openStream("chat.subscribe", map[string]any{
				"capabilities": []any{"chat_cancel", "delta_stream"},
			})
			if err == nil {
				if connectedOnce {
					e.deliver(eventWakeMsg{reconnected: true})
				}
				connectedOnce = true
				backoff = time.Second
				e.consume(gw, ch)
				gw.unregisterStream(ch)
			}
		}
		// Stream dropped or gateway unreachable (e.g. cloud 502
		// during a deploy): wait, then reconnect. The reconnect
		// wake-up above triggers one catch-up sync, so nothing
		// is lost and no retry spam reaches the conversation.
		time.Sleep(backoff)
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// consume forwards relevant events until the gateway dies, the
// stream is reset by the server, or the stream goes completely
// silent past streamIdleTimeout (half-open/silent drop watchdog).
func (e *subscribeSource) consume(gw *gateway, ch chan serviceFrame) {
	var buf []byte
	idle := time.NewTimer(streamIdleTimeout)
	defer idle.Stop()
	resetIdle := func() {
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(streamIdleTimeout)
	}
	for {
		select {
		case <-gw.done:
			return
		case <-idle.C:
			// Silent drop / half-open stream: exit so loop() reconnects
			// and emits a catch-up reconnected wake.
			return
		case sf := <-ch:
			resetIdle()
			if sf.reset != nil {
				return
			}
			var data []byte
			if sf.response != nil {
				data = sf.response.body
			} else if sf.chunk != nil {
				data = sf.chunk.data
			}
			if len(data) == 0 {
				continue
			}
			buf = append(buf, data...)
			for {
				i := bytes.IndexByte(buf, '\n')
				if i < 0 {
					break
				}
				line := buf[:i]
				buf = buf[i+1:]
				if ge, ok := parseGatewayEvent(line); ok {
					e.deliver(eventWakeMsg{ev: ge})
				}
			}
		}
	}
}

func (e *subscribeSource) deliver(msg eventWakeMsg) {
	if prog := progCell.Load(); prog != nil {
		prog.Send(msg)
	}
}
