package tui

import (
	"strings"
	"testing"
	"time"

	"muse/internal/protocol"
	"muse/internal/session"
)

// Shapes captured live by probe-subscribe on 2026-12-18.
func TestParseGatewayEventSessionsUpdated(t *testing.T) {
	line := []byte(`{"event":"sessions.updated","payload":{"change":"activity","session_id":"42e467b9-bd97-4f39-9607-00561222d0ab","session":{"is_thread":true,"status":"running"}},"seq":4760,"type":"event"}`)
	ge, ok := protocol.ParseGatewayEvent(line)
	if !ok || ge.Name != "sessions.updated" || ge.Change != "activity" ||
		ge.SessionID != "42e467b9-bd97-4f39-9607-00561222d0ab" {
		t.Fatalf("got %+v ok=%v", ge, ok)
	}
}

func TestParseGatewayEventApprovalsSnapshot(t *testing.T) {
	line := []byte(`{"event":"approvals.snapshot","payload":{"pending_approvals":[{"approval_id":"a1","status":"pending","display":{"action_label":"Do thing"}}]},"type":"event"}`)
	ge, ok := protocol.ParseGatewayEvent(line)
	if !ok || !ge.HasPending || len(ge.Pending) != 1 || ge.Pending[0].ID != "a1" {
		t.Fatalf("got %+v ok=%v", ge, ok)
	}
}

func TestParseGatewayEventIgnoresOthers(t *testing.T) {
	for _, line := range []string{
		`{"event":"agent.status","payload":{"session_id":"x"},"type":"event"}`,
		`{"event":"model_lock.updated","payload":{},"type":"event"}`,
		`{"event":"chat.cancel","payload":{"session_id":"x"},"type":"event"}`,
		`not json`,
	} {
		if _, ok := protocol.ParseGatewayEvent([]byte(line)); ok {
			t.Fatalf("should ignore %s", line)
		}
	}
}

func TestParseGatewayEventStatusOnlyEvents(t *testing.T) {
	// Shapes verified live 2026-12-21 (probe-subscribe).
	ge, ok := protocol.ParseGatewayEvent([]byte(`{"event":"agent.status","payload":{"activity_code":"online","activity_text":"online","agent_id":"a1","is_thread":true,"session_id":"s1"},"seq":1,"ts_ms":1,"type":"event"}`))
	if !ok || !ge.StatusOnly || ge.SessionID != "s1" || ge.RemoteStatus != "online" || ge.RemoteDetail != "online" {
		t.Fatalf("unexpected agent.status: %+v ok=%v", ge, ok)
	}
	if _, active := formatRemoteActivity(ge.RemoteStatus, ge.RemoteDetail); active {
		t.Fatalf("online activity_code must be inactive")
	}
	ge, ok = protocol.ParseGatewayEvent([]byte(`{"event":"model_lock.updated","payload":{"locked":true,"version":3},"seq":2,"ts_ms":1,"type":"event"}`))
	if !ok || !ge.StatusOnly || !ge.HasModelLock || !ge.ModelLocked || ge.ModelLockInfo != "" {
		t.Fatalf("unexpected model_lock.updated: %+v ok=%v", ge, ok)
	}
	ge, ok = protocol.ParseGatewayEvent([]byte(`{"event":"task.status","payload":{"active_subagent_count":2,"agent_id":"a1","is_thread":true,"root_agent_id":"a0","session_id":"s1","status":"running","task_id":"t1"},"seq":3,"ts_ms":1,"type":"event"}`))
	if !ok || !ge.StatusOnly || ge.RemoteStatus != "running" || !ge.HasSubagentCount || ge.ActiveSubagents != 2 {
		t.Fatalf("unexpected in-progress task.status: %+v ok=%v", ge, ok)
	}
	ge, ok = protocol.ParseGatewayEvent([]byte(`{"event":"task.status","payload":{"active_subagent_count":0,"session_id":"s1","status":"pending_init"},"type":"event"}`))
	if !ok || !ge.StatusOnly || !ge.HasSubagentCount || ge.ActiveSubagents != 0 {
		t.Fatalf("unexpected idle task.status: %+v ok=%v", ge, ok)
	}
	if _, active := formatRemoteActivity(ge.RemoteStatus, ge.RemoteDetail); active {
		t.Fatalf("pending_init must be inactive")
	}
}

func TestEventWakeCoalescesAndFilters(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.sess = session.Session{ID: "sess-1", Title: "muse: x"}
	m.sessReady = true

	// Activity in another session: no sync.
	next, cmd := m.update(eventWakeMsg{ev: protocol.GatewayEvent{Name: "sessions.updated", SessionID: "other"}})
	m = next.(tuiModel)
	if cmd != nil || m.syncInFlight {
		t.Fatal("other-session event must not sync")
	}

	// Activity in current session: one sync starts.
	next, cmd = m.update(eventWakeMsg{ev: protocol.GatewayEvent{Name: "sessions.updated", SessionID: "sess-1"}})
	m = next.(tuiModel)
	if cmd == nil || !m.syncInFlight {
		t.Fatal("current-session event must start sync")
	}

	// Burst while in flight: coalesced into one pending sync.
	next, cmd = m.update(eventWakeMsg{ev: protocol.GatewayEvent{Name: "sessions.updated", SessionID: "sess-1"}})
	m = next.(tuiModel)
	if cmd != nil || !m.syncPending {
		t.Fatal("burst must coalesce to pending")
	}

	// Sync completion drains the pending wake exactly once.
	next, cmd = m.update(syncMsg{sessionID: "sess-1"})
	m = next.(tuiModel)
	if cmd == nil || !m.syncInFlight || m.syncPending {
		t.Fatal("pending wake must start one more sync")
	}
}

func TestSyncErrorIsNoticeNotConversation(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.sess = session.Session{ID: "sess-1"}
	m.sessReady = true
	before := len(m.lines)
	next, _ := m.update(syncMsg{sessionID: "sess-1", err: errTest502})
	m = next.(tuiModel)
	if len(m.lines) != before {
		t.Fatal("sync error must not append conversation lines")
	}
	if m.notice == "" {
		t.Fatal("sync error should show a transient notice")
	}
}

var errTest502 = &protocol.GatewayError{Status: 502, Payload: "service unavailable"}

func TestParseGatewayEventChatAndTaskCompletion(t *testing.T) {
	for _, line := range []string{
		`{"event":"chat.done","payload":{"session_id":"s1"},"type":"event"}`,
		`{"event":"chat.message","payload":{},"type":"event"}`,
		`{"event":"task.status","payload":{"session_id":"s1","status":"completed"},"type":"event"}`,
		`{"event":"task.status","payload":{"session_id":"s1","status":"failed"},"type":"event"}`,
	} {
		ge, ok := protocol.ParseGatewayEvent([]byte(line))
		if !ok || ge.StatusOnly {
			t.Fatalf("expected wake (statusOnly=false) for %s, got %+v ok=%v", line, ge, ok)
		}
	}
	for _, line := range []string{
		`{"event":"chat.delta","payload":{"text":"hi"},"type":"event"}`,
		`{"event":"chat.typing","payload":{},"type":"event"}`,
		`{"event":"chat.cancel","payload":{},"type":"event"}`,
	} {
		if _, ok := protocol.ParseGatewayEvent([]byte(line)); ok {
			t.Fatalf("should ignore chatter %s", line)
		}
	}
	ge, ok := protocol.ParseGatewayEvent([]byte(`{"event":"task.status","payload":{"status":"running"},"type":"event"}`))
	if !ok || !ge.StatusOnly || ge.RemoteStatus != "running" {
		t.Fatalf("expected statusOnly for running task.status, got %+v ok=%v", ge, ok)
	}
}

func TestRemoteActivityStatusDoesNotTriggerSync(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.sess = session.Session{ID: "sess-1", Title: "muse: x"}
	m.sessReady = true

	// Other session agent.status is ignored.
	next, cmd := m.update(eventWakeMsg{ev: protocol.GatewayEvent{
		Name: "agent.status", SessionID: "other", StatusOnly: true, RemoteStatus: "thinking",
	}})
	m = next.(tuiModel)
	if cmd != nil || m.remoteActivity != "" || m.syncPending {
		t.Fatalf("other-session status should be ignored: cmd=%v remote=%q pending=%v", cmd, m.remoteActivity, m.syncPending)
	}

	// Current session status updates label without firing sync or marking syncPending.
	next, cmd = m.update(eventWakeMsg{ev: protocol.GatewayEvent{
		Name: "agent.status", SessionID: "sess-1", StatusOnly: true, RemoteStatus: "thinking", RemoteDetail: "檢查測試",
	}})
	m = next.(tuiModel)
	if cmd != nil || m.syncInFlight || m.syncPending {
		t.Fatalf("statusOnly event must not trigger sync: cmd=%v inFlight=%v pending=%v", cmd, m.syncInFlight, m.syncPending)
	}
	if got := m.buildStatusText(); !strings.Contains(got, "雲端思考中：檢查測試") {
		t.Fatalf("status text missing remote activity: %q", got)
	}

	// model_lock.updated sets lock indicator without sync.
	next, cmd = m.update(eventWakeMsg{ev: protocol.GatewayEvent{
		Name: "model_lock.updated", StatusOnly: true, HasModelLock: true, ModelLocked: true,
	}})
	m = next.(tuiModel)
	if cmd != nil || !m.modelLocked || !strings.Contains(m.buildStatusText(), "模型鎖定") {
		t.Fatalf("model_lock not reflected: cmd=%v locked=%v status=%q", cmd, m.modelLocked, m.buildStatusText())
	}

	// task.status subagent count reaches the status bar and clears at 0.
	next, cmd = m.update(eventWakeMsg{ev: protocol.GatewayEvent{
		Name: "task.status", SessionID: "sess-1", StatusOnly: true,
		RemoteStatus: "running", HasSubagentCount: true, ActiveSubagents: 2,
	}})
	m = next.(tuiModel)
	if cmd != nil || m.activeSubagents != 2 || !strings.Contains(m.buildStatusText(), "subagent 2") {
		t.Fatalf("subagent count not reflected: cmd=%v count=%d status=%q", cmd, m.activeSubagents, m.buildStatusText())
	}
	next, _ = m.update(eventWakeMsg{ev: protocol.GatewayEvent{
		Name: "task.status", SessionID: "sess-1", StatusOnly: true,
		RemoteStatus: "pending_init", HasSubagentCount: true, ActiveSubagents: 0,
	}})
	m = next.(tuiModel)
	if m.activeSubagents != 0 || strings.Contains(m.buildStatusText(), "subagent") {
		t.Fatalf("subagent count should clear: count=%d status=%q", m.activeSubagents, m.buildStatusText())
	}

	// Idle status clears remoteActivity.
	next, _ = m.update(eventWakeMsg{ev: protocol.GatewayEvent{
		Name: "agent.status", SessionID: "sess-1", StatusOnly: true, RemoteStatus: "idle",
	}})
	m = next.(tuiModel)
	if m.remoteActivity != "" {
		t.Fatalf("idle status should clear remoteActivity, got %q", m.remoteActivity)
	}

	// Stale remoteActivity expires past TTL.
	m.remoteActivity = "雲端處理中"
	m.remoteActivityAt = time.Now().Add(-remoteActivityTTL - time.Second)
	if strings.Contains(m.buildStatusText(), "雲端處理中") {
		t.Fatalf("expired remoteActivity should not render: %q", m.buildStatusText())
	}
}

func TestAdaptiveReconcileIntervals(t *testing.T) {
	now := time.Date(2026, 12, 18, 16, 40, 0, 0, time.UTC)

	// Idle -> 60s
	idle := syncReconcileState{
		Now: now, SessReady: true,
		LastSyncAt:     now.Add(-59 * time.Second),
		LastActivityAt: now.Add(-2 * time.Minute),
	}
	if got := reconcileInterval(idle); got != syncIdleInterval {
		t.Fatalf("idle interval = %v, want %v", got, syncIdleInterval)
	}
	if shouldReconcile(idle) {
		t.Fatal("should not reconcile idle at 59s")
	}
	idle.LastSyncAt = now.Add(-60 * time.Second)
	if !shouldReconcile(idle) {
		t.Fatal("should reconcile idle at 60s")
	}

	// Warm (recent activity within 25s) -> 3s
	warm := syncReconcileState{
		Now: now, SessReady: true,
		LastSyncAt:     now.Add(-syncWarmInterval),
		LastActivityAt: now.Add(-10 * time.Second),
	}
	if got := reconcileInterval(warm); got != syncWarmInterval {
		t.Fatalf("warm interval = %v, want %v", got, syncWarmInterval)
	}
	if !shouldReconcile(warm) {
		t.Fatal("should reconcile warm at syncWarmInterval")
	}

	// PendingPartial (interrupted turn) -> 3s
	active := syncReconcileState{
		Now: now, SessReady: true, PendingPartial: true,
		LastSyncAt: now.Add(-syncActiveInterval),
	}
	if got := reconcileInterval(active); got != syncActiveInterval {
		t.Fatalf("active interval = %v, want %v", got, syncActiveInterval)
	}
	if !shouldReconcile(active) {
		t.Fatal("should reconcile pendingPartial at syncActiveInterval")
	}

	// Error exponential backoff: 5s, 10s, 20s, 40s, 60s (capped)
	wantBackoffs := []time.Duration{
		5 * time.Second, 10 * time.Second, 20 * time.Second,
		40 * time.Second, 60 * time.Second, 60 * time.Second,
	}
	for i, want := range wantBackoffs {
		got := reconcileInterval(syncReconcileState{Now: now, SyncErrCount: i + 1})
		if got != want {
			t.Fatalf("errCount=%d interval = %v, want %v", i+1, got, want)
		}
	}

	// Never reconcile while busy or already in flight.
	busy := warm
	busy.Busy = true
	if shouldReconcile(busy) {
		t.Fatal("must not reconcile while busy")
	}
	inFlight := warm
	inFlight.InFlight = true
	if shouldReconcile(inFlight) {
		t.Fatal("must not reconcile while in-flight")
	}

	// Scheduled follow-up debounce triggers on time even if LastSyncAt is recent.
	followUp := syncReconcileState{
		Now: now, SessReady: true,
		LastSyncAt: now.Add(-2 * time.Second),
		FollowUpAt: now,
	}
	if !shouldReconcile(followUp) {
		t.Fatal("follow-up debounce should fire when due")
	}
}

func TestEventWakeZeroNewMsgsSchedulesSingleFollowUp(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.sess = session.Session{ID: "sess-1", Title: "muse: x"}
	m.sessReady = true

	// Event wake starts sync with syncFromEvent=true.
	next, cmd := m.update(eventWakeMsg{ev: protocol.GatewayEvent{Name: "sessions.updated", SessionID: "sess-1"}})
	m = next.(tuiModel)
	if cmd == nil || !m.syncFromEvent {
		t.Fatal("event wake should start event-triggered sync")
	}

	// Sync returns 0 new messages -> schedules one follow-up check.
	next, _ = m.update(syncMsg{sessionID: "sess-1"})
	m = next.(tuiModel)
	if m.syncFollowUpAt.IsZero() {
		t.Fatal("0-msg event sync should schedule a one-shot follow-up")
	}

	// Simulate follow-up firing (non-event sync) and also returning 0 msgs:
	// must NOT schedule another follow-up (no infinite loop).
	m.syncFollowUpAt = time.Time{}
	m.syncInFlight = true
	m.syncFromEvent = false
	next, _ = m.update(syncMsg{sessionID: "sess-1"})
	m = next.(tuiModel)
	if !m.syncFollowUpAt.IsZero() {
		t.Fatal("non-event follow-up must not reschedule infinitely")
	}
}

func TestSyncErrorIncrementsAndResetsBackoff(t *testing.T) {
	m := initialTUIModel(&session.GatewaySender{})
	m.sess = session.Session{ID: "sess-1"}
	m.sessReady = true

	next, _ := m.update(syncMsg{sessionID: "sess-1", err: errTest502})
	m = next.(tuiModel)
	if m.syncErrCount != 1 {
		t.Fatalf("syncErrCount = %d, want 1", m.syncErrCount)
	}
	next, _ = m.update(syncMsg{sessionID: "sess-1", err: errTest502})
	m = next.(tuiModel)
	if m.syncErrCount != 2 {
		t.Fatalf("syncErrCount = %d, want 2", m.syncErrCount)
	}
	next, _ = m.update(syncMsg{sessionID: "sess-1"})
	m = next.(tuiModel)
	if m.syncErrCount != 0 {
		t.Fatalf("syncErrCount = %d after recovery, want 0", m.syncErrCount)
	}
}

// Scoped subscription retargeting: verified live 2026-12-21 that
// side-session task/agent events only arrive on a subscription
// carrying session_id, so setSession must signal a restart on
// change and stay quiet when the session did not change.
func TestScopedSubscribeSetSessionSignalsOnChange(t *testing.T) {
	e := newScopedSubscribeSource()
	e.setSession("")
	select {
	case <-e.restart:
		t.Fatal("unchanged session must not signal restart")
	default:
	}
	e.setSession("sess-1")
	if e.current() != "sess-1" {
		t.Fatalf("current = %q, want sess-1", e.current())
	}
	select {
	case <-e.restart:
	default:
		t.Fatal("session change must signal restart")
	}
	e.setSession("sess-1")
	select {
	case <-e.restart:
		t.Fatal("same session must not signal restart")
	default:
	}
	e.setSession("")
	select {
	case <-e.restart:
	default:
		t.Fatal("switching back to main must signal restart")
	}
}

func TestFormatRemoteActivityVerifiedCodes(t *testing.T) {
	// activity_code values captured live 2026-12-21 on the
	// session-scoped subscription.
	cases := []struct{ status, detail, want string }{
		{"waiting_for_subagents", "", "等待 subagent"},
		{"responding", "is responding", "雲端回覆中：is responding"},
		{"working", "is working", "雲端處理中：is working"},
	}
	for _, c := range cases {
		label, active := formatRemoteActivity(c.status, c.detail)
		if !active || label != c.want {
			t.Fatalf("formatRemoteActivity(%q,%q) = %q,%v want %q,true", c.status, c.detail, label, active, c.want)
		}
	}
}
