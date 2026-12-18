package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The exact live failure: baseline history read 404s on a stale
// persisted session id.
func stale404() error {
	return fmt.Errorf("baseline history read failed, not sending: %w",
		&gatewayError{404, `{"ok":false,"error":{"code":"not_found","message":"session not found"}}`})
}

func TestIsSessionNotFound(t *testing.T) {
	if !isSessionNotFound(stale404()) {
		t.Fatal("live 404 shape not detected")
	}
	if isSessionNotFound(&gatewayError{500, "boom"}) {
		t.Fatal("500 must not count")
	}
	if isSessionNotFound(&gatewayError{404, `{"error":"route not found"}`}) {
		t.Fatal("unrelated 404 must not count")
	}
	if isSessionNotFound(nil) || isSessionNotFound(fmt.Errorf("timeout")) {
		t.Fatal("nil/timeout must not count")
	}
}

// mockRecoverySender: "stale-id" 404s everywhere; ensureNamed by title
// yields "live-id", which works.
func mockRecoverySender() *gatewaySender {
	s := &gatewaySender{}
	s.ensureNamedFn = func(title string) (session, error) {
		return session{ID: "live-id", Title: title, IsThread: true}, nil
	}
	s.startFn = func(title string) (session, error) {
		return session{ID: "fresh-id", Title: title, IsThread: true}, nil
	}
	return s
}

func withTempConfig(t *testing.T, dir string) {
	t.Helper()
	old := cfgVal
	cfgVal = &config{NodeID: "test", Current: dir}
	t.Cleanup(func() {
		cfgVal = old
		os.Remove(filepath.Join(exeDir(), "muse-config.json"))
	})
}

// Terminal/TUI/CLI send path: first attempt 404s, session recreated
// under the same title, persisted, retry succeeds; a second send
// with the old id goes straight to the live id (no second recovery).
func TestSendRecoversStaleSession(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	setHerdrSession(session{ID: "stale-id", Title: "herdr: proj", IsThread: true})

	s := mockRecoverySender()
	var attempts []string
	s.sendFn = func(sessionID, text string, _, _ func(string)) (string, error) {
		attempts = append(attempts, sessionID)
		if sessionID == "stale-id" {
			return "", stale404()
		}
		return "ok:" + sessionID, nil
	}
	s.registerSessionBinding(session{ID: "stale-id", Title: "herdr: proj", IsThread: true},
		func(ns session) { setHerdrSession(ns) })

	reply, err := s.SendIn("stale-id", "hello")
	if err != nil || reply != "ok:live-id" {
		t.Fatalf("send after recovery: %q %v", reply, err)
	}
	if id, title, ok := herdrSession(); !ok || id != "live-id" || title != "herdr: proj" {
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
	setProjectSession(dir, session{ID: "stale-id", Title: "muse: proj", IsThread: true})

	s := mockRecoverySender()
	s.historyFn = func(sessionID string, limit int) ([]map[string]any, error) {
		if sessionID == "stale-id" {
			return nil, &gatewayError{404, `{"ok":false,"error":{"code":"not_found","message":"session not found"}}`}
		}
		return []map[string]any{histEvent(1, "message.user", "hi", "")}, nil
	}
	msgs, err := s.HistoryMessages("stale-id", 30)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "hi" {
		t.Fatalf("history after recovery: %+v %v", msgs, err)
	}
	if id, title, ok := projectSession(dir); !ok || id != "live-id" || title != "muse: proj" {
		t.Fatalf("persisted project session: %q %q %v", id, title, ok)
	}
}

// Startup validation: stored (legacy herdr) id 404s on the probe,
// so resolveTerminalSession returns the recreated session immediately.
func TestResolveTerminalSessionValidatesStored(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	setHerdrSession(session{ID: "stale-id", Title: "herdr: proj", IsThread: true})

	s := mockRecoverySender()
	s.historyFn = func(sessionID string, limit int) ([]map[string]any, error) {
		if sessionID == "stale-id" {
			return nil, stale404()
		}
		return nil, nil
	}
	sess, err := s.resolveTerminalSession()
	if err != nil || sess.ID != "live-id" || sess.Title != "herdr: proj" {
		t.Fatalf("resolved: %+v %v", sess, err)
	}
	if id, _, ok := herdrSession(); !ok || id != "live-id" {
		t.Fatalf("persisted: %q %v", id, ok)
	}
}

// Transient probe failure must not destroy a possibly-valid session.
func TestValidateKeepsSessionOnTransientError(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	setHerdrSession(session{ID: "maybe-id", Title: "herdr: proj", IsThread: true})

	s := mockRecoverySender()
	s.historyFn = func(sessionID string, limit int) ([]map[string]any, error) {
		return nil, &gatewayError{503, "warming up"}
	}
	sess, err := s.resolveTerminalSession()
	if err != nil || sess.ID != "maybe-id" {
		t.Fatalf("transient probe must keep session: %+v %v", sess, err)
	}
	if id, _, _ := herdrSession(); id != "maybe-id" {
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
	s.ensureNamedFn = func(title string) (session, error) {
		created++
		return session{ID: "live-id", Title: title}, nil
	}
	s.sendFn = func(sessionID, text string, _, _ func(string)) (string, error) {
		return "", stale404()
	}
	if _, err := s.SendIn("", "hi"); !isSessionNotFound(err) {
		t.Fatalf("main chat error must pass through: %v", err)
	}
	s.sendFn = func(sessionID, text string, _, _ func(string)) (string, error) {
		return "", &gatewayError{500, "boom"}
	}
	if _, err := s.SendIn("some-id", "hi"); err == nil {
		t.Fatal("500 must pass through")
	}
	if created != 0 {
		t.Fatalf("no session should be created, got %d", created)
	}
}
