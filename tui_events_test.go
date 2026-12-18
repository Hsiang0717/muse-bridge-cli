package main

import "testing"

// Shapes captured live by probe-subscribe on 2026-12-18.
func TestParseGatewayEventSessionsUpdated(t *testing.T) {
	line := []byte(`{"event":"sessions.updated","payload":{"change":"activity","session_id":"42e467b9-bd97-4f39-9607-00561222d0ab","session":{"is_thread":true,"status":"running"}},"seq":4760,"type":"event"}`)
	ge, ok := parseGatewayEvent(line)
	if !ok || ge.name != "sessions.updated" || ge.change != "activity" ||
		ge.sessionID != "42e467b9-bd97-4f39-9607-00561222d0ab" {
		t.Fatalf("got %+v ok=%v", ge, ok)
	}
}

func TestParseGatewayEventApprovalsSnapshot(t *testing.T) {
	line := []byte(`{"event":"approvals.snapshot","payload":{"pending_approvals":[{"approval_id":"a1","status":"pending","display":{"action_label":"Do thing"}}]},"type":"event"}`)
	ge, ok := parseGatewayEvent(line)
	if !ok || !ge.hasPending || len(ge.pending) != 1 || ge.pending[0].ID != "a1" {
		t.Fatalf("got %+v ok=%v", ge, ok)
	}
}

func TestParseGatewayEventIgnoresOthers(t *testing.T) {
	for _, line := range []string{
		`{"event":"agent.status","payload":{"session_id":"x"},"type":"event"}`,
		`{"event":"model_lock.updated","payload":{"locked":false},"type":"event"}`,
		`not json`,
	} {
		if _, ok := parseGatewayEvent([]byte(line)); ok {
			t.Fatalf("should ignore %s", line)
		}
	}
}

func TestEventWakeCoalescesAndFilters(t *testing.T) {
	m := initialTUIModel(&gatewaySender{})
	m.sess = session{ID: "sess-1", Title: "muse: x"}
	m.sessReady = true

	// Activity in another session: no sync.
	next, cmd := m.update(eventWakeMsg{ev: gatewayEvent{name: "sessions.updated", sessionID: "other"}})
	m = next.(tuiModel)
	if cmd != nil || m.syncInFlight {
		t.Fatal("other-session event must not sync")
	}

	// Activity in current session: one sync starts.
	next, cmd = m.update(eventWakeMsg{ev: gatewayEvent{name: "sessions.updated", sessionID: "sess-1"}})
	m = next.(tuiModel)
	if cmd == nil || !m.syncInFlight {
		t.Fatal("current-session event must start sync")
	}

	// Burst while in flight: coalesced into one pending sync.
	next, cmd = m.update(eventWakeMsg{ev: gatewayEvent{name: "sessions.updated", sessionID: "sess-1"}})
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
	m := initialTUIModel(&gatewaySender{})
	m.sess = session{ID: "sess-1"}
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

var errTest502 = &gatewayError{502, "service unavailable"}
