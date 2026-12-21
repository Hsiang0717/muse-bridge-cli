package session

// GatewaySender owns a long-lived gateway connection shared across
// TUI, Herdr terminal, and CLI commands: lazy connect, one reconnect
// retry, stale-session (404) recovery, and per-session AGENTS.md
// standing-instruction injection.

import (
	"fmt"
	"os"
	"sync"
	"time"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/protocol"
)

// OnPrepareImageLines is an optional callback invoked by HistoryMessages on
// the sync goroutine to fetch/render presentation images (wired by the TUI
// layer so internal/session remains free of Lip Gloss / Bubble Tea).
var OnPrepareImageLines func(s *GatewaySender, msgs []SyncMessage)

func LoadCookiesOrErr() (string, error) {
	path := config.CookiesPath()
	cookies, err := protocol.LoadCookiesFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf(i18n.T("尚未登入（找不到 %s）；執行 muse login"), path)
		}
		return "", err
	}
	return cookies, nil
}

func Connect() (*protocol.Gateway, config.Config, error) {
	cfg := config.LoadConfig()
	cookies, err := LoadCookiesOrErr()
	if err != nil {
		return nil, cfg, err
	}
	gw, err := protocol.ConnectGateway(cookies, cfg.VMID)
	return gw, cfg, err
}

// GatewaySender owns a gateway connection with one reconnect retry.
type GatewaySender struct {
	mu  sync.Mutex
	gw  *protocol.Gateway
	cfg config.Config
	rec sessionRecovery
	// Test hooks; nil in production (real gateway is used).
	SendFn        func(sessionID, text string, onPartial, onTool func(string)) (string, error)
	SendItemsFn   func(sessionID, text string, attachPaths []string, onPartial, onTool func(string)) (string, error)
	CancelFn      func(sessionID string) (bool, error)
	HistoryFn     func(sessionID string, limit int) ([]map[string]any, error)
	MediaFn       func(path string) ([]byte, error)
	EnsureNamedFn func(title string) (Session, error)
	StartFn       func(title string) (Session, error)
	// AGENTS.md discovery roots; empty = current project / home.
	AgentsProject string
	AgentsHome    string
}

// Get returns the live gateway, connecting if needed. Safe for
// concurrent use by TUI goroutines (chat, approvals, sync).
func (s *GatewaySender) Get() (*protocol.Gateway, config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gw != nil {
		select {
		case <-s.gw.Done():
			s.gw = nil
		default:
			return s.gw, s.cfg, nil
		}
	}
	gw, cfg, err := Connect()
	if err != nil {
		return nil, config.Config{}, err
	}
	s.gw, s.cfg = gw, cfg
	return s.gw, s.cfg, nil
}

func (s *GatewaySender) Reset(failed *protocol.Gateway) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gw != nil && s.gw == failed {
		s.gw.Close()
		s.gw = nil
	}
}

// Close closes the active gateway connection, if any.
func (s *GatewaySender) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gw != nil {
		s.gw.Close()
		s.gw = nil
	}
}

func (s *GatewaySender) Ensure() error {
	_, _, err := s.Get()
	return err
}

func (s *GatewaySender) Send(text string) (string, error) {
	return s.SendStream(text, nil, nil)
}

// SendIn sends into sessionID ("" = main chat).
func (s *GatewaySender) SendIn(sessionID, text string) (string, error) {
	return s.SendStreamIn(sessionID, text, nil, nil)
}

func (s *GatewaySender) ListSessions() ([]Session, error) {
	gw, _, err := s.Get()
	if err != nil {
		return nil, err
	}
	return ListSessions(gw)
}

func (s *GatewaySender) StartSession(title string) (Session, error) {
	if s.StartFn != nil {
		return s.StartFn(title)
	}
	gw, _, err := s.Get()
	if err != nil {
		return Session{}, err
	}
	return StartSession(gw, title)
}

func (s *GatewaySender) EnsureNamedSession(title string) (Session, error) {
	if s.EnsureNamedFn != nil {
		return s.EnsureNamedFn(title)
	}
	gw, _, err := s.Get()
	if err != nil {
		return Session{}, err
	}
	return EnsureNamedSession(gw, title)
}

func (s *GatewaySender) ResolveSession(arg string, create bool) (Session, error) {
	gw, _, err := s.Get()
	if err != nil {
		return Session{}, err
	}
	return ResolveSessionArg(gw, arg, create)
}

// historyEvents reads raw history events (test hook aware).
func (s *GatewaySender) historyEvents(sessionID string, limit int) ([]map[string]any, error) {
	if s.HistoryFn != nil {
		return s.HistoryFn(sessionID, limit)
	}
	gw, _, err := s.Get()
	if err != nil {
		return nil, err
	}
	return HistoryIn(gw, sessionID, limit)
}

// FetchMedia downloads one media path through the gateway tunnel
// (test hook aware).
func (s *GatewaySender) FetchMedia(path string) ([]byte, error) {
	if s.MediaFn != nil {
		return s.MediaFn(path)
	}
	gw, _, err := s.Get()
	if err != nil {
		return nil, err
	}
	return gw.FetchMediaRaw(path)
}

// HistoryMessages returns displayable messages of one session. A
// stale session id (404) is recovered and the read retried once, so
// TUI init/switch and event sync self-heal.
func (s *GatewaySender) HistoryMessages(sessionID string, limit int) ([]SyncMessage, error) {
	sessionID = s.LiveSessionID(sessionID)
	events, err := s.historyEvents(sessionID, limit)
	if err != nil && sessionID != "" && IsSessionNotFound(err) {
		live, rerr := s.RecoverStaleSession(sessionID)
		if rerr != nil {
			return nil, err
		}
		events, err = s.historyEvents(live.ID, limit)
	}
	if err != nil {
		return nil, err
	}
	msgs := SyncMessages(events)
	// Fetch/render presentation images here, on the sync
	// goroutine, so the TUI update loop never blocks on media.
	if OnPrepareImageLines != nil {
		OnPrepareImageLines(s, msgs)
	}
	return msgs, nil
}

// ResolveProjectSession returns the current project's default agent
// instance session (shared by TUI and hc terminal), creating and
// binding the default named one on first use.
func (s *GatewaySender) ResolveProjectSession() (Session, error) {
	return s.ResolveProjectSessionFor(config.CurrentProject())
}

// ResolveProjectSessionFor returns the default agent instance session
// for a specific project path without touching global CurrentProject().
func (s *GatewaySender) ResolveProjectSessionFor(path string) (Session, error) {
	persist := func(ns Session) {
		config.SetProjectSession(path, config.SessionBinding{ID: ns.ID, Title: ns.Title, IsThread: ns.IsThread})
	}
	if id, title, ok := config.FreshProjectSession(path); ok {
		// Validate the persisted id once; a stale one is replaced
		// (and re-persisted) before the first send can 404 on it.
		return s.ValidateStoredSession(
			Session{ID: id, Title: title, IsThread: true},
			persist), nil
	}
	sess, err := s.EnsureNamedSession(config.DefaultProjectSessionTitle(path))
	if err != nil {
		return Session{}, err
	}
	persist(sess)
	s.RegisterSessionBinding(sess, persist)
	return sess, nil
}

// ResolveTerminalSession resolves the session for hc terminal mode:
// the project's default agent instance, the SAME session the TUI
// shows. A session is an agent instance, not a channel — other
// agents' hc messages land in the conversation the user is looking
// at. Extra instances are explicit: terminal --session <name>
// (suggested hc name muse-<name>), /session new <name> in the TUI.
func (s *GatewaySender) ResolveTerminalSession() (Session, error) {
	return s.ResolveProjectSession()
}

func (s *GatewaySender) SendStream(text string, onPartial func(string), onTool func(string)) (string, error) {
	return s.SendStreamIn("", text, onPartial, onTool)
}

// sendOnce performs one send attempt (test hook aware).
func (s *GatewaySender) sendOnce(sessionID, text string, attachPaths []string, wait time.Duration, onPartial, onTool func(string)) (string, error) {
	if len(attachPaths) > 0 && s.SendItemsFn != nil {
		return s.SendItemsFn(sessionID, text, attachPaths, onPartial, onTool)
	}
	if len(attachPaths) == 0 && s.SendFn != nil {
		return s.SendFn(sessionID, text, onPartial, onTool)
	}
	gw, cfg, err := s.Get()
	if err != nil {
		return "", err
	}
	if len(attachPaths) > 0 {
		return SendAndWaitItemsIn(gw, sessionID, cfg.NodeID, text, attachPaths, wait, onPartial, onTool)
	}
	return SendAndWaitIn(gw, sessionID, cfg.NodeID, text, wait, onPartial, onTool)
}

func (s *GatewaySender) SendStreamIn(sessionID, text string, onPartial func(string), onTool func(string)) (string, error) {
	return s.SendStreamInWithWait(sessionID, text, 600*time.Second, onPartial, onTool)
}

// SendFireAndForgetIn sends text into sessionID without waiting for the
// assistant reply (wait <= 0). Used by the local job harness to wake the
// cloud Muse Agent on terminal job events without blocking the daemon.
func (s *GatewaySender) SendFireAndForgetIn(sessionID, text string) error {
	_, err := s.SendStreamInWithWait(sessionID, text, 0, nil, nil)
	return err
}

func (s *GatewaySender) SendStreamInWithWait(sessionID, text string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	return s.SendStreamWithAttachmentsIn(sessionID, text, nil, wait, onPartial, onTool)
}

func (s *GatewaySender) SendStreamWithAttachmentsIn(sessionID, text string, attachPaths []string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	sessionID = s.LiveSessionID(sessionID)
	// AGENTS.md standing instructions: prepend once per session
	// (fingerprint-tracked; file edits or /agents reload re-inject).
	project := s.AgentsProject
	if project == "" {
		project = config.CurrentProject()
	}
	home := s.AgentsHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	block, fingerprint := AgentsInjection(sessionID, project, home, text)
	if block != "" {
		text = block + "\n" + text
	}
	reply, err := s.sendStreamRetry(sessionID, text, attachPaths, wait, onPartial, onTool)
	if fingerprint != "" && (err == nil || reply != "") {
		// Mark the live id too: stale-session recovery may have
		// recreated the session under a new id mid-send.
		MarkAgentsInjected(sessionID, fingerprint)
		MarkAgentsInjected(s.LiveSessionID(sessionID), fingerprint)
	}
	return reply, err
}

// sendStreamRetry is SendStreamWithAttachmentsIn's attempt logic:
// stale-session recovery and one reconnect retry.
func (s *GatewaySender) sendStreamRetry(sessionID, text string, attachPaths []string, wait time.Duration, onPartial, onTool func(string)) (string, error) {
	reply, err := s.sendOnce(sessionID, text, attachPaths, wait, onPartial, onTool)
	if err != nil && reply == "" && sessionID != "" && IsSessionNotFound(err) {
		// Stale session id: the 404 hit the baseline history read,
		// so nothing was sent. Recreate the session under the same
		// title, persist it, and retry once on the live id. Covers
		// terminal (hc), TUI send, and CLI send alike.
		live, rerr := s.RecoverStaleSession(sessionID)
		if rerr == nil {
			return s.sendOnce(live.ID, text, attachPaths, wait, onPartial, onTool)
		}
		return reply, err
	}
	if err != nil && reply == "" && s.SendFn == nil && s.SendItemsFn == nil {
		// One reconnect attempt: the tunnel may have dropped while idle.
		s.mu.Lock()
		failed := s.gw
		s.mu.Unlock()
		s.Reset(failed)
		return s.sendOnce(sessionID, text, attachPaths, wait, onPartial, onTool)
	}
	return reply, err
}

func (s *GatewaySender) Approvals() ([]protocol.Approval, error) {
	gw, _, err := s.Get()
	if err != nil {
		return nil, err
	}
	return gw.FetchApprovals()
}

func (s *GatewaySender) Decide(a protocol.Approval, opt protocol.ApprovalOption) error {
	gw, _, err := s.Get()
	if err != nil {
		return err
	}
	return gw.DecideApproval(a, opt)
}

// CancelChat requests cancellation of an active generation turn on the cloud
// gateway ("" cancels the main chat). Returns whether the server reported an
// active run as cancelled.
func (s *GatewaySender) CancelChat(sessionID string) (bool, error) {
	sessionID = s.LiveSessionID(sessionID)
	if s.CancelFn != nil {
		return s.CancelFn(sessionID)
	}
	gw, _, err := s.Get()
	if err != nil {
		return false, err
	}
	return gw.CancelChat(sessionID)
}
