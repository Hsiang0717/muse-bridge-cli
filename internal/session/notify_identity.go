package session

// Session identity injection for job notify routing.
//
// The file MCP carries no caller identity: every Muse session shares
// one connector and token, so when a background job finishes the
// daemon cannot tell which session dispatched it. Without an explicit
// notify_session the completion event falls back to the project
// default session, which is wrong for any other session (observed
// live 2026-12-20: jobs dispatched from the "searching" session woke
// the project default instead).
//
// The fix is to tell each session who it is at resident-instruction
// injection time, when muse.exe knows the target session id, and to
// instruct it to pass that id back as notify_session on muse.exec
// (every exec is job-managed). The raw id resolves exactly in
// defaultNotify, so no title ambiguity. The main chat uses the literal "main".

import (
	"fmt"
	"strings"
)

const (
	sessionIdentityOpen  = "<muse-session-identity>"
	sessionIdentityClose = "</muse-session-identity>"
	// sessionIdentityVersion is mixed into the agents fingerprint so
	// sessions injected before this block existed re-inject once.
	sessionIdentityVersion = "notify-identity-v1"
)

// NotifySessionValue is the notify_session value a session should
// pass for its own jobs.
func NotifySessionValue(sessionID string) string {
	if strings.TrimSpace(sessionID) == "" {
		return "main"
	}
	return sessionID
}

// SessionIdentityBlock renders the identity declaration appended to
// the resident-instruction injection.
func SessionIdentityBlock(sessionID string) string {
	return fmt.Sprintf("%s\n"+
		"你目前所在的 Muse session 的 notify_session 值是 %q。"+
		"經本機 file MCP 執行 muse.exec 時（所有 exec 皆為 job 管理，可能背景執行或 auto-detach），"+
		"請帶 notify_session: %q，完成事件才會回到這個 session；"+
		"不帶的話事件會送到專案預設 session，不一定是你。\n%s\n",
		sessionIdentityOpen, NotifySessionValue(sessionID),
		NotifySessionValue(sessionID), sessionIdentityClose)
}

// StripSessionIdentityBlocks removes identity blocks from a history
// message so the TUI does not render them. An unclosed block is cut
// to the end of the text.
func StripSessionIdentityBlocks(text string) string {
	rest := text
	for {
		start := strings.Index(rest, sessionIdentityOpen)
		if start < 0 {
			break
		}
		end := strings.Index(rest[start:], sessionIdentityClose)
		if end < 0 {
			rest = rest[:start]
			break
		}
		rest = rest[:start] + rest[start+end+len(sessionIdentityClose):]
	}
	return rest
}

// NotifyWarningFor returns the synchronous warning recorded on a job
// whose notify target will not necessarily be the dispatching
// session. Empty when notify is off or a target was given.
func NotifyWarningFor(notify bool, notifySession string) string {
	if notify && strings.TrimSpace(notifySession) == "" {
		return "notify_session not set: completion event goes to the project default session, not necessarily the dispatching session"
	}
	return ""
}
