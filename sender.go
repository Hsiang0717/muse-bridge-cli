package main

// gatewaySender owns a long-lived gateway connection shared across
// TUI, Herdr terminal, and CLI commands: lazy connect, one reconnect
// retry, stale-session (404) recovery, and per-session AGENTS.md
// standing-instruction injection.

import (
	"os"
	"sync"
	"time"
)

// gatewaySender owns a gateway connection with one reconnect retry.
type gatewaySender struct {
	mu  sync.Mutex
	gw  *gateway
	cfg config
	rec sessionRecovery
	// Test hooks; nil in production (real gateway is used).
	sendFn        func(sessionID, text string, onPartial, onTool func(string)) (string, error)
	sendItemsFn   func(sessionID, text string, attachPaths []string, onPartial, onTool func(string)) (string, error)
	cancelFn      func(sessionID string) (bool, error)
	historyFn     func(sessionID string, limit int) ([]map[string]any, error)
	mediaFn       func(path string) ([]byte, error)
	ensureNamedFn func(title string) (session, error)
	startFn       func(title string) (session, error)
	// AGENTS.md discovery roots; empty = current project / home.
	agentsProject string
	agentsHome    string
}

// get returns the live gateway, connecting if needed. Safe for
// concurrent use by TUI goroutines (chat, approvals, sync).
func (s *gatewaySender) get() (*gateway, config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gw != nil {
		select {
		case <-s.gw.done:
			s.gw = nil
		default:
			return s.gw, s.cfg, nil
		}
	}
	gw, cfg, err := connect()
	if err != nil {
		return nil, config{}, err
	}
	s.gw, s.cfg = gw, cfg
	return s.gw, s.cfg, nil
}

func (s *gatewaySender) reset(failed *gateway) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gw != nil && s.gw == failed {
		s.gw.close()
		s.gw = nil
	}
}

func (s *gatewaySender) ensure() error {
	_, _, err := s.get()
	return err
}

func (s *gatewaySender) Send(text string) (string, error) {
	return s.SendStream(text, nil, nil)
}

// sessionID is the session this sender talks to ("" = main chat).
func (s *gatewaySender) SendIn(sessionID, text string) (string, error) {
	return s.SendStreamIn(sessionID, text, nil, nil)
}

func (s *gatewaySender) ListSessions() ([]session, error) {
	gw, _, err := s.get()
	if err != nil {
		return nil, err
	}
	return gw.listSessions()
}

func (s *gatewaySender) StartSession(title string) (session, error) {
	return s.startSession(title)
}

func (s *gatewaySender) startSession(title string) (session, error) {
	if s.startFn != nil {
		return s.startFn(title)
	}
	gw, _, err := s.get()
	if err != nil {
		return session{}, err
	}
	return gw.startSession(title)
}

func (s *gatewaySender) EnsureNamedSession(title string) (session, error) {
	return s.ensureNamedSession(title)
}

func (s *gatewaySender) ensureNamedSession(title string) (session, error) {
	if s.ensureNamedFn != nil {
		return s.ensureNamedFn(title)
	}
	gw, _, err := s.get()
	if err != nil {
		return session{}, err
	}
	return gw.ensureNamedSession(title)
}

func (s *gatewaySender) ResolveSession(arg string, create bool) (session, error) {
	gw, _, err := s.get()
	if err != nil {
		return session{}, err
	}
	return gw.resolveSessionArg(arg, create)
}

// historyEvents reads raw history events (test hook aware).
func (s *gatewaySender) historyEvents(sessionID string, limit int) ([]map[string]any, error) {
	if s.historyFn != nil {
		return s.historyFn(sessionID, limit)
	}
	gw, _, err := s.get()
	if err != nil {
		return nil, err
	}
	return gw.historyIn(sessionID, limit)
}

// HistoryMessages returns displayable messages of one session. A
// stale session id (404) is recovered and the read retried once, so
// TUI init/switch and event sync self-heal.
func (s *gatewaySender) HistoryMessages(sessionID string, limit int) ([]syncMessage, error) {
	sessionID = s.liveSessionID(sessionID)
	events, err := s.historyEvents(sessionID, limit)
	if err != nil && sessionID != "" && isSessionNotFound(err) {
		live, rerr := s.recoverStaleSession(sessionID)
		if rerr != nil {
			return nil, err
		}
		events, err = s.historyEvents(live.ID, limit)
	}
	if err != nil {
		return nil, err
	}
	msgs := syncMessages(events)
	// Fetch/render presentation images here, on the sync
	// goroutine, so the TUI update loop never blocks on media.
	s.prepareImageLines(msgs)
	return msgs, nil
}

// resolveProjectSession returns the current project's default agent
// instance session (shared by TUI and hc terminal), creating and
// binding the default named one on first use.
func (s *gatewaySender) resolveProjectSession() (session, error) {
	return s.resolveProjectSessionFor(currentProject())
}

// resolveProjectSessionFor returns the default agent instance session
// for a specific project path without touching global currentProject().
func (s *gatewaySender) resolveProjectSessionFor(path string) (session, error) {
	if id, title, ok := freshProjectSession(path); ok {
		// Validate the persisted id once; a stale one is replaced
		// (and re-persisted) before the first send can 404 on it.
		return s.validateStoredSession(
			session{ID: id, Title: title, IsThread: true},
			func(ns session) { setProjectSession(path, ns) }), nil
	}
	sess, err := s.EnsureNamedSession(defaultProjectSessionTitle(path))
	if err != nil {
		return session{}, err
	}
	setProjectSession(path, sess)
	s.registerSessionBinding(sess, func(ns session) { setProjectSession(path, ns) })
	return sess, nil
}

// resolveTerminalSession resolves the session for hc terminal mode:
// the project's default agent instance, the SAME session the TUI
// shows. A session is an agent instance, not a channel — other
// agents' hc messages land in the conversation the user is looking
// at. Extra instances are explicit: terminal --session <name>
// (suggested hc name muse-<name>), /session new <name> in the TUI.
func (s *gatewaySender) resolveTerminalSession() (session, error) {
	return s.resolveProjectSession()
}

func (s *gatewaySender) SendStream(text string, onPartial func(string), onTool func(string)) (string, error) {
	return s.SendStreamIn("", text, onPartial, onTool)
}

// sendOnce performs one send attempt (test hook aware).
func (s *gatewaySender) sendOnce(sessionID, text string, attachPaths []string, wait time.Duration, onPartial, onTool func(string)) (string, error) {
	if len(attachPaths) > 0 && s.sendItemsFn != nil {
		return s.sendItemsFn(sessionID, text, attachPaths, onPartial, onTool)
	}
	if len(attachPaths) == 0 && s.sendFn != nil {
		return s.sendFn(sessionID, text, onPartial, onTool)
	}
	gw, cfg, err := s.get()
	if err != nil {
		return "", err
	}
	if len(attachPaths) > 0 {
		return gw.sendAndWaitItemsIn(sessionID, cfg.NodeID, text, attachPaths, wait, onPartial, onTool)
	}
	return gw.sendAndWaitIn(sessionID, cfg.NodeID, text, wait, onPartial, onTool)
}

func (s *gatewaySender) SendStreamIn(sessionID, text string, onPartial func(string), onTool func(string)) (string, error) {
	return s.SendStreamInWithWait(sessionID, text, 600*time.Second, onPartial, onTool)
}

// SendFireAndForgetIn sends text into sessionID without waiting for the
// assistant reply (wait <= 0). Used by the local job harness to wake the
// cloud Muse Agent on terminal job events without blocking the daemon.
func (s *gatewaySender) SendFireAndForgetIn(sessionID, text string) error {
	_, err := s.SendStreamInWithWait(sessionID, text, 0, nil, nil)
	return err
}

func (s *gatewaySender) SendStreamInWithWait(sessionID, text string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	return s.SendStreamWithAttachmentsIn(sessionID, text, nil, wait, onPartial, onTool)
}

func (s *gatewaySender) SendStreamWithAttachmentsIn(sessionID, text string, attachPaths []string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	sessionID = s.liveSessionID(sessionID)
	// AGENTS.md standing instructions: prepend once per session
	// (fingerprint-tracked; file edits or /agents reload re-inject).
	project := s.agentsProject
	if project == "" {
		project = currentProject()
	}
	home := s.agentsHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	block, fingerprint := agentsInjection(sessionID, project, home, text)
	if block != "" {
		text = block + "\n" + text
	}
	reply, err := s.sendStreamRetry(sessionID, text, attachPaths, wait, onPartial, onTool)
	if fingerprint != "" && (err == nil || reply != "") {
		// Mark the live id too: stale-session recovery may have
		// recreated the session under a new id mid-send.
		markAgentsInjected(sessionID, fingerprint)
		markAgentsInjected(s.liveSessionID(sessionID), fingerprint)
	}
	return reply, err
}

// sendStreamRetry is SendStreamWithAttachmentsIn's attempt logic:
// stale-session recovery and one reconnect retry.
func (s *gatewaySender) sendStreamRetry(sessionID, text string, attachPaths []string, wait time.Duration, onPartial, onTool func(string)) (string, error) {
	reply, err := s.sendOnce(sessionID, text, attachPaths, wait, onPartial, onTool)
	if err != nil && reply == "" && sessionID != "" && isSessionNotFound(err) {
		// Stale session id: the 404 hit the baseline history read,
		// so nothing was sent. Recreate the session under the same
		// title, persist it, and retry once on the live id. Covers
		// terminal (hc), TUI send, and CLI send alike.
		live, rerr := s.recoverStaleSession(sessionID)
		if rerr == nil {
			return s.sendOnce(live.ID, text, attachPaths, wait, onPartial, onTool)
		}
		return reply, err
	}
	if err != nil && reply == "" && s.sendFn == nil && s.sendItemsFn == nil {
		// One reconnect attempt: the tunnel may have dropped while idle.
		s.mu.Lock()
		failed := s.gw
		s.mu.Unlock()
		s.reset(failed)
		return s.sendOnce(sessionID, text, attachPaths, wait, onPartial, onTool)
	}
	return reply, err
}

func (s *gatewaySender) Approvals() ([]approval, error) {
	gw, _, err := s.get()
	if err != nil {
		return nil, err
	}
	return gw.fetchApprovals()
}

func (s *gatewaySender) Decide(a approval, opt approvalOption) error {
	gw, _, err := s.get()
	if err != nil {
		return err
	}
	return gw.decideApproval(a, opt)
}

// CancelChat requests cancellation of an active generation turn on the cloud
// gateway ("" cancels the main chat). Returns whether the server reported an
// active run as cancelled.
func (s *gatewaySender) CancelChat(sessionID string) (bool, error) {
	sessionID = s.liveSessionID(sessionID)
	if s.cancelFn != nil {
		return s.cancelFn(sessionID)
	}
	gw, _, err := s.get()
	if err != nil {
		return false, err
	}
	return gw.cancelChat(sessionID)
}
