package main

// Stale session recovery. A session_id persisted in muse-config.json
// can go stale (session deleted, account state changed); the gateway
// then answers chat.history / chat.stream with
//   404 {"ok":false,"error":{"code":"not_found","message":"session not found"}}
// and every send fails at the baseline history read. Recovery: clear
// the stored id, re-resolve the session by its title (ensureNamed
// finds the live one or creates + renames a new one), persist the new
// id, remember old->new so callers still holding the old id (terminal
// loop, TUI model) transparently land on the new session, and retry
// the failed operation once. The 404 surfaces at the baseline history
// read, before anything is sent, so the retry cannot duplicate a
// message.

import (
	"errors"
	"strings"
	"sync"
)

// isSessionNotFound reports whether err is the gateway's
// session-not-found 404, however deeply wrapped.
func isSessionNotFound(err error) bool {
	if err == nil {
		return false
	}
	var ge *gatewayError
	if errors.As(err, &ge) {
		p := strings.ToLower(ge.payload)
		if strings.Contains(p, "session not found") {
			return true
		}
		// {"code":"not_found",...} with a session mention, or a bare
		// 404 from a session-scoped call (callers only ask when a
		// session_id was supplied).
		if ge.status == 404 && (strings.Contains(p, "not_found") || strings.Contains(p, "session")) {
			return true
		}
	}
	return strings.Contains(strings.ToLower(err.Error()), "session not found")
}

type sessionBinding struct {
	title   string
	persist func(session) // may be nil
}

// sessionRecovery is embedded in gatewaySender.
type sessionRecovery struct {
	mu       sync.Mutex
	remap    map[string]session        // stale id -> live session
	bindings map[string]sessionBinding // known id -> title/persist
}

// registerSessionBinding records a session's title and how to persist
// a replacement, so recovery can recreate it under the same name.
func (s *gatewaySender) registerSessionBinding(sess session, persist func(session)) {
	if sess.ID == "" {
		return
	}
	s.rec.mu.Lock()
	defer s.rec.mu.Unlock()
	if s.rec.bindings == nil {
		s.rec.bindings = map[string]sessionBinding{}
	}
	s.rec.bindings[sess.ID] = sessionBinding{title: sess.Title, persist: persist}
}

// liveSessionID follows the stale->live remap ("" = main chat passes
// through untouched).
func (s *gatewaySender) liveSessionID(id string) string {
	if id == "" {
		return ""
	}
	s.rec.mu.Lock()
	defer s.rec.mu.Unlock()
	if live, ok := s.rec.remap[id]; ok {
		return live.ID
	}
	return id
}

// recoverStaleSession replaces a dead session id with a live session
// of the same title, clearing and re-persisting config bindings.
// Concurrent callers (TUI send + event sync) share one recovery.
func (s *gatewaySender) recoverStaleSession(oldID string) (session, error) {
	s.rec.mu.Lock()
	if live, ok := s.rec.remap[oldID]; ok {
		s.rec.mu.Unlock()
		return live, nil
	}
	binding := s.rec.bindings[oldID]
	s.rec.mu.Unlock()

	// Config bindings (project / herdr) are the durable record; they
	// also supply title + persist when nothing was registered.
	cfgTitle, cfgPersist, cfgFound := sessionConfigBinding(oldID)
	title := binding.title
	if title == "" {
		title = cfgTitle
	}
	if title == "" {
		title = defaultProjectSessionTitle(currentProject())
	}
	// Clear the stale id first so a crash mid-recovery does not keep
	// resurrecting it; the new id is persisted below.
	if cfgFound {
		clearSessionConfigBinding(oldID)
	}

	live, err := s.ensureNamedSession(title)
	if err != nil {
		return session{}, err
	}
	if live.ID == oldID {
		// Listed under the title yet history 404s: force a fresh one.
		live, err = s.startSession(title)
		if err != nil {
			return session{}, err
		}
	}
	if binding.persist != nil {
		binding.persist(live)
	}
	if cfgPersist != nil {
		cfgPersist(live)
	}

	s.rec.mu.Lock()
	if s.rec.remap == nil {
		s.rec.remap = map[string]session{}
	}
	if s.rec.bindings == nil {
		s.rec.bindings = map[string]sessionBinding{}
	}
	s.rec.remap[oldID] = live
	s.rec.bindings[live.ID] = sessionBinding{title: live.Title, persist: binding.persist}
	s.rec.mu.Unlock()
	return live, nil
}

// validateStoredSession probes a persisted session id once at startup
// (one history read). A 404 recovers immediately; any other error is
// treated as transient and the stored session is kept — the send /
// history paths still recover if it later proves stale.
func (s *gatewaySender) validateStoredSession(sess session, persist func(session)) session {
	if sess.ID == "" {
		return sess
	}
	s.registerSessionBinding(sess, persist)
	if _, err := s.historyEvents(sess.ID, 1); err != nil && isSessionNotFound(err) {
		if live, rerr := s.recoverStaleSession(sess.ID); rerr == nil {
			return live
		}
	}
	return sess
}
