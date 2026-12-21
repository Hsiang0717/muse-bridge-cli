package main

// Herdr (hc) terminal mode: line/multiline protocol loop with immediate
// <<<MUSE-RECEIVED #N>>> acknowledgements, <<<MUSE-REPLY-BEGIN/END>>>
// framing, <<<MUSE-READY>>> turn boundary, and OSC 7501 status reports.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// runTerminal is the hc-friendly loop. Protocol (stable):
//   - prints <<<MUSE-READY>>> when ready for a message
//   - one line = one message; <<<BEGIN>>> ... <<<SEND>>> = multiline
//   - prints <<<MUSE-RECEIVED #N>>> as soon as a complete message is
//     read, even while an earlier reply is still being generated, so
//     the sender can tell "queued" from "never arrived" and does not
//     resend (which would duplicate the message)
//   - reply wrapped in <<<MUSE-REPLY-BEGIN>>> / <<<MUSE-REPLY-END>>>
//   - then <<<MUSE-READY>>> again
//
// Messages are processed strictly in arrival order; ones that arrive
// while busy queue up behind the current reply.
//
// Partial text is NOT printed in terminal mode; hc wait/read must see
// exactly one complete reply between the markers.
type terminalSender interface {
	Send(text string) (string, error)
}

// sessionTerminalSender binds terminal mode to one session.
type sessionTerminalSender struct {
	s         *gatewaySender
	sessionID string
}

func (t sessionTerminalSender) Send(text string) (string, error) {
	return t.s.SendIn(t.sessionID, text)
}

func runTerminal(in io.Reader, out io.Writer, s terminalSender) {
	// The reader goroutine acknowledges each complete message the
	// moment it arrives; the main loop generates replies one at a
	// time. All output goes through one mutex, and a reply block is
	// written in a single locked chunk, so an ack can never land
	// inside the REPLY markers.
	var mu sync.Mutex
	print := func(text string) {
		mu.Lock()
		fmt.Fprint(out, text)
		mu.Unlock()
	}
	// OSC 7501 status for Herdr native tracking; only on a real
	// terminal so piped protocol output stays clean. The sequence
	// is zero-width and never lands inside the REPLY markers.
	report := func(state string) {
		if f, ok := out.(*os.File); ok && isTerminal(f) {
			print(osc7501Sequence(state, ""))
		}
	}
	report("idle")
	print("<<<MUSE-READY>>>\n")

	type queued struct{ text string }
	msgs := make(chan queued, 64)
	go func() {
		defer close(msgs)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		var multi []string
		inMulti := false
		seq := 0
		for scanner.Scan() {
			line := scanner.Text()
			var msg string
			switch {
			case inMulti && strings.TrimSpace(line) == "<<<SEND>>>":
				msg = strings.Join(multi, "\n")
				multi, inMulti = nil, false
			case inMulti:
				multi = append(multi, line)
				continue
			case strings.TrimSpace(line) == "<<<BEGIN>>>":
				inMulti = true
				continue
			default:
				msg = line
			}
			if strings.TrimSpace(msg) != "" {
				seq++
				print(fmt.Sprintf("<<<MUSE-RECEIVED #%d>>>\n", seq))
			}
			msgs <- queued{text: msg}
		}
		if err := scanner.Err(); err != nil {
			print("<<<MUSE-ERROR>>> input: " + err.Error() + "\n")
		}
	}()

	for q := range msgs {
		if strings.TrimSpace(q.text) == "" {
			print("<<<MUSE-READY>>>\n")
			continue
		}
		// Plain text: the session is already bound to the project
		// (file MCP root follows it), so no [project: ...] prefix.
		// Record a local fingerprint so the TUI can label this
		// message's origin （hc） without a marker in the body.
		recordHCSent(q.text)
		report("working")
		reply, err := s.Send(outgoingMessage(q.text, true))
		var b strings.Builder
		b.WriteString("<<<MUSE-REPLY-BEGIN>>>\n")
		if err != nil {
			b.WriteString("error: " + sanitizeDisplayText(err.Error()) + "\n")
		} else {
			// Sanitized body: widget tokens / internal markers
			// never leak to other agents, and a marker inside
			// the reply cannot break the REPLY framing.
			b.WriteString(sanitizeDisplayText(reply) + "\n")
		}
		b.WriteString("<<<MUSE-REPLY-END>>>\n<<<MUSE-READY>>>\n")
		print(b.String())
		if err != nil {
			report("error")
		} else {
			report("done")
		}
	}
}

func cmdTerminal(args []string) int {
	sessionArg := ""
	projectArg := ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--session" && i+1 < len(args):
			sessionArg = args[i+1]
			i++
		case args[i] == "--project" && i+1 < len(args):
			projectArg = args[i+1]
			i++
		default:
			fmt.Fprintln(os.Stderr, "usage: muse terminal [--session <name|main>] [--project <path|name>]")
			return 2
		}
	}
	if !ensureLogin() {
		return 1
	}
	projPath := currentProject()
	if projectArg != "" {
		resolved, err := resolveOrRegisterProject(projectArg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		projPath = resolved
	}
	// Ensure the background file MCP daemon is running so Muse can
	// operate projects while other agents talk through hc, without
	// binding :8765 inside the terminal process or clobbering the
	// daemon's default root when --project is specified.
	if _, err := ensureFileMCPDaemonNoSync(projPath); err != nil {
		fmt.Fprintln(os.Stderr, tr("file MCP daemon 未啟動:"), err)
	}
	s := &gatewaySender{agentsProject: projPath}
	if err := s.ensure(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	// Default: the project's default agent instance — the same
	// session the TUI shows, so hc traffic is visible live.
	// --session <name> runs a separate sub-agent instance (use hc
	// name muse-<name>); --session main opts into the main chat.
	// --project <path|name> binds this terminal worker to a distinct
	// project/worktree without affecting global currentProject.
	var sess session
	var err error
	if sessionArg != "" {
		sess, err = s.ResolveSession(sessionArg, true)
	} else if projectArg != "" {
		sess, err = s.resolveProjectSessionFor(projPath)
	} else {
		sess, err = s.resolveTerminalSession()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, tr("session 解析失敗，改用主對話:"), err)
		sess = session{Title: "main"}
	}
	// Explicit --session: remember the title so a mid-run 404 can
	// recreate it; the default project session is already registered
	// (with persistence) by resolveTerminalSession / resolveProjectSessionFor.
	if sessionArg != "" {
		s.registerSessionBinding(sess, nil)
	}
	if projectArg != "" {
		fmt.Fprintln(os.Stderr, "project:", projPath)
	}
	fmt.Fprintln(os.Stderr, "session:", sess.label())
	runTerminal(os.Stdin, os.Stdout, sessionTerminalSender{s: s, sessionID: sess.ID})
	return 0
}
