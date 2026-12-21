package session

import (
	"fmt"
	"testing"

	"muse/internal/config"
	"muse/internal/protocol"
)

// The exact live failure: baseline history read 404s on a stale
// persisted session id.
func stale404() error {
	return fmt.Errorf("baseline history read failed, not sending: %w",
		&protocol.GatewayError{Status: 404, Payload: `{"ok":false,"error":{"code":"not_found","message":"session not found"}}`})
}

func TestIsSessionNotFound(t *testing.T) {
	if !IsSessionNotFound(stale404()) {
		t.Fatal("live 404 shape not detected")
	}
	if IsSessionNotFound(&protocol.GatewayError{Status: 500, Payload: "boom"}) {
		t.Fatal("500 must not count")
	}
	if IsSessionNotFound(&protocol.GatewayError{Status: 404, Payload: `{"error":"route not found"}`}) {
		t.Fatal("unrelated 404 must not count")
	}
	if IsSessionNotFound(nil) || IsSessionNotFound(fmt.Errorf("timeout")) {
		t.Fatal("nil/timeout must not count")
	}
}

// mockRecoverySender: "stale-id" 404s everywhere; ensureNamed by title
// yields "live-id", which works.
func mockRecoverySender() *GatewaySender {
	s := &GatewaySender{}
	s.EnsureNamedFn = func(title string) (Session, error) {
		return Session{ID: "live-id", Title: title, IsThread: true}, nil
	}
	s.StartFn = func(title string) (Session, error) {
		return Session{ID: "fresh-id", Title: title, IsThread: true}, nil
	}
	return s
}

// Terminal/TUI/CLI send path: first attempt 404s, session recreated
// under the same title, persisted, retry succeeds; a second send
// with the old id goes straight to the live id (no second recovery).
func TestSendRecoversStaleSession(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	config.SetHerdrSession(config.SessionBinding{ID: "stale-id", Title: "herdr: proj", IsThread: true})

	s := mockRecoverySender()
	var attempts []string
	s.SendFn = func(sessionID, text string, _, _ func(string)) (string, error) {
		attempts = append(attempts, sessionID)
		if sessionID == "stale-id" {
			return "", stale404()
		}
		return "ok:" + sessionID, nil
	}
	s.RegisterSessionBinding(Session{ID: "stale-id", Title: "herdr: proj", IsThread: true},
		func(ns Session) {
			config.SetHerdrSession(config.SessionBinding{ID: ns.ID, Title: ns.Title, IsThread: ns.IsThread})
		})

	reply, err := s.SendIn("stale-id", "hello")
	if err != nil || reply != "ok:live-id" {
		t.Fatalf("send after recovery: %q %v", reply, err)
	}
	if id, title, ok := config.HerdrSession(); !ok || id != "live-id" || title != "herdr: proj" {
		t.Fatalf("persisted herdr session: %q %q %v", id, title, ok)
	}
	// Caller still holding the stale id (terminal loop) is remapped.
	reply, err = s.SendIn("stale-id", "again")
	if err != nil || reply != "ok:live-id" {
		t.Fatalf("second send: %q %v", reply, err)
	}
	want := []string{"stale-id", "live-id", "live-id"}
	if fmt.Sprint(attempts) != fmt.Sprint(want) {
		t.Fatalf("attempts %v want %v", attempts, want)
	}
}

// Sync poll / history path recovers the same way, and clears +
// re-persists the project binding from config alone (no registered
// binding needed).
func TestHistoryRecoversStaleSession(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	config.SetProjectSession(dir, config.SessionBinding{ID: "stale-id", Title: "muse: proj", IsThread: true})

	s := mockRecoverySender()
	s.HistoryFn = func(sessionID string, limit int) ([]map[string]any, error) {
		if sessionID == "stale-id" {
			return nil, &protocol.GatewayError{Status: 404, Payload: `{"ok":false,"error":{"code":"not_found","message":"session not found"}}`}
		}
		return []map[string]any{histEvent(1, "message.user", "hi", "")}, nil
	}
	msgs, err := s.HistoryMessages("stale-id", 30)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "hi" {
		t.Fatalf("history after recovery: %+v %v", msgs, err)
	}
	if id, title, ok := config.ProjectSession(dir); !ok || id != "live-id" || title != "muse: proj" {
		t.Fatalf("persisted project session: %q %q %v", id, title, ok)
	}
}

// Startup validation: stored (legacy herdr) id 404s on the probe,
// so ResolveTerminalSession returns the recreated session immediately.
func TestResolveTerminalSessionValidatesStored(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	config.SetHerdrSession(config.SessionBinding{ID: "stale-id", Title: "herdr: proj", IsThread: true})

	s := mockRecoverySender()
	s.HistoryFn = func(sessionID string, limit int) ([]map[string]any, error) {
		if sessionID == "stale-id" {
			return nil, stale404()
		}
		return nil, nil
	}
	sess, err := s.ResolveTerminalSession()
	if err != nil || sess.ID != "live-id" || sess.Title != "herdr: proj" {
		t.Fatalf("resolved: %+v %v", sess, err)
	}
	if id, _, ok := config.HerdrSession(); !ok || id != "live-id" {
		t.Fatalf("persisted: %q %v", id, ok)
	}
}

// Transient probe failure must not destroy a possibly-valid session.
func TestValidateKeepsSessionOnTransientError(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	config.SetHerdrSession(config.SessionBinding{ID: "maybe-id", Title: "herdr: proj", IsThread: true})

	s := mockRecoverySender()
	s.HistoryFn = func(sessionID string, limit int) ([]map[string]any, error) {
		return nil, &protocol.GatewayError{Status: 503, Payload: "warming up"}
	}
	sess, err := s.ResolveTerminalSession()
	if err != nil || sess.ID != "maybe-id" {
		t.Fatalf("transient probe must keep session: %+v %v", sess, err)
	}
	if id, _, _ := config.HerdrSession(); id != "maybe-id" {
		t.Fatalf("config must be untouched: %q", id)
	}
}

// Main chat ("") never triggers recovery; non-404 send errors pass
// through without recreating anything.
func TestNoRecoveryForMainOrOtherErrors(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	s := mockRecoverySender()
	created := 0
	s.EnsureNamedFn = func(title string) (Session, error) {
		created++
		return Session{ID: "live-id", Title: title}, nil
	}
	s.SendFn = func(sessionID, text string, _, _ func(string)) (string, error) {
		return "", stale404()
	}
	if _, err := s.SendIn("", "hi"); !IsSessionNotFound(err) {
		t.Fatalf("main chat error must pass through: %v", err)
	}
	s.SendFn = func(sessionID, text string, _, _ func(string)) (string, error) {
		return "", &protocol.GatewayError{Status: 500, Payload: "boom"}
	}
	if _, err := s.SendIn("some-id", "hi"); err == nil {
		t.Fatal("500 must pass through")
	}
	if created != 0 {
		t.Fatalf("no session should be created, got %d", created)
	}
}
