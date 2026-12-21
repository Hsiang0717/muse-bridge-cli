package tui

// Event-driven sync: long-lived chat.subscribe streams replace
// timed polling. Verified live 2026-12-18 (probe-subscribe):
// the default subscription (stream_scope=all) pushes
// sessions.updated for thread activity with payload.session_id,
// approvals.snapshot with payload.pending_approvals, plus
// agent.status / task.status / model_lock.updated for the main
// chat. Verified live 2026-12-21: that default subscription
// never pushes task/agent updates for side sessions, so a
// second subscription scoped with session_id follows the viewed
// session and delivers its task.status (active_subagent_count),
// agent.status (activity_code) and delta events. On wake,
// history is pulled once (event-triggered, not timed) and
// remains the source of truth for reply_to, option payloads
// and dedupe.

import (
	"bytes"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/protocol"
	"muse/internal/session"
)

// startEventsCmd launches both subscribe goroutines once.
// Events are delivered through progCell, like streaming partials.
func startEventsCmd(m tuiModel) tea.Cmd {
	return func() tea.Msg {
		if m.events != nil {
			m.events.start(m.sender)
		}
		if m.scopedEvents != nil {
			m.scopedEvents.setSession(m.sess.ID)
			m.scopedEvents.start(m.sender)
		}
		return nil
	}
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
	ev          protocol.GatewayEvent
	reconnected bool
}

// subscribeSource owns the long-lived subscribe goroutine. Started
// once per TUI; reconnects with backoff forever. It never polls:
// between events it blocks on the stream channel.
type subscribeSource struct {
	once sync.Once
}

func (e *subscribeSource) start(s *session.GatewaySender) {
	e.once.Do(func() { go e.loop(s) })
}

func (e *subscribeSource) loop(s *session.GatewaySender) {
	backoff := time.Second
	connectedOnce := false
	for {
		gw, _, err := s.Get()
		if err == nil {
			var ch chan protocol.ServiceFrame
			ch, err = gw.OpenChatSubscribe()
			if err == nil {
				if connectedOnce {
					e.deliver(eventWakeMsg{reconnected: true})
				}
				connectedOnce = true
				backoff = time.Second
				consumeSubscribe(gw, ch, nil)
				gw.UnregisterStream(ch)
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

// consumeSubscribe forwards relevant events until the gateway
// dies, the stream is reset by the server, the stream goes
// completely silent past streamIdleTimeout (half-open/silent
// drop watchdog), or restart fires (scoped subscription moving
// to another session; reported by the true return).
func consumeSubscribe(gw *protocol.Gateway, ch chan protocol.ServiceFrame, restart <-chan struct{}) bool {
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
		case <-restart:
			return true
		case <-gw.Done():
			return false
		case <-idle.C:
			// Silent drop / half-open stream: exit so loop() reconnects
			// and emits a catch-up reconnected wake.
			return false
		case sf := <-ch:
			resetIdle()
			if sf.Reset != nil {
				return false
			}
			var data []byte
			if sf.Response != nil {
				data = sf.Response.Body
			} else if sf.Chunk != nil {
				data = sf.Chunk.Data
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
				if ge, ok := protocol.ParseGatewayEvent(line); ok {
					deliverEventWake(eventWakeMsg{ev: ge})
				}
			}
		}
	}
}

func (e *subscribeSource) deliver(msg eventWakeMsg) {
	deliverEventWake(msg)
}

func deliverEventWake(msg eventWakeMsg) {
	if prog := progCell.Load(); prog != nil {
		prog.Send(msg)
	}
}

// scopedSubscribeSource owns the session-scoped subscription:
// task.status / agent.status / delta for the viewed session,
// which the global subscription never pushes for side sessions
// (verified live 2026-12-21). setSession moves it on session
// switch; the main chat (empty id) needs no scoped stream
// because the global subscription already covers it, so the
// goroutine idles until a side session is viewed.
type scopedSubscribeSource struct {
	once      sync.Once
	mu        sync.Mutex
	sessionID string
	restart   chan struct{}
}

func newScopedSubscribeSource() *scopedSubscribeSource {
	return &scopedSubscribeSource{restart: make(chan struct{}, 1)}
}

// setSession retargets the scoped subscription. Safe to call
// from the TUI loop on every session init/switch; a no-op when
// the session did not change.
func (e *scopedSubscribeSource) setSession(id string) {
	e.mu.Lock()
	if e.sessionID == id {
		e.mu.Unlock()
		return
	}
	e.sessionID = id
	e.mu.Unlock()
	select {
	case e.restart <- struct{}{}:
	default:
	}
}

func (e *scopedSubscribeSource) current() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sessionID
}

func (e *scopedSubscribeSource) start(s *session.GatewaySender) {
	e.once.Do(func() { go e.loop(s) })
}

func (e *scopedSubscribeSource) loop(s *session.GatewaySender) {
	backoff := time.Second
	for {
		id := e.current()
		if id == "" {
			<-e.restart
			continue
		}
		gw, _, err := s.Get()
		if err == nil {
			var ch chan protocol.ServiceFrame
			ch, err = gw.OpenChatSubscribeSession(id)
			if err == nil {
				backoff = time.Second
				// Drop a stale restart signal queued while the
				// stream was opening; current() already holds
				// the latest session, and a real switch after
				// this point signals again.
				select {
				case <-e.restart:
				default:
				}
				if e.current() != id {
					gw.UnregisterStream(ch)
					continue
				}
				restarted := consumeSubscribe(gw, ch, e.restart)
				gw.UnregisterStream(ch)
				if restarted {
					continue
				}
			}
		}
		select {
		case <-e.restart:
			backoff = time.Second
		case <-time.After(backoff):
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}
}
