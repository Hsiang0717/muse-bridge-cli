// muse: one exe for personal Muse on this machine.
//
// Double-click (or `muse [project-path]`): log in if needed, start
// the file MCP + Tailscale Serve for the current project, then open
// the TUI chat on the real gateway core.
//
//	muse [path]        wizard + TUI (path adds/switches project)
//	muse terminal      Herdr hc loop (READY/REPLY markers)
//	muse serve [path]  file MCP only, headless
//	muse login         open browser, log in, auto-save cookies
//	muse status        auth + gateway + project summary
//	muse send "msg"    send to main chat, print reply
//	muse skills [list] list Agent Skills (.muse/skills etc.)
//
// In the TUI, /project lists projects, /project <path|name> switches;
// the file MCP root follows immediately. Config, cookies, token and
// browser profile live next to the exe, so install it in one fixed
// place and never copy it per project.
//
// Protocol understanding follows the muse-cli project (MIT); this is
// an independent Go implementation.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// buildVersion is stamped at build time:
// go build -ldflags "-X main.buildVersion=<git-short-hash>"
var buildVersion = "dev"

func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		wd, _ := os.Getwd()
		return wd
	}
	return filepath.Dir(exe)
}

func cookiesPath() string {
	if p := os.Getenv("MUSE_COOKIES"); p != "" {
		return p
	}
	if p := os.Getenv("MUSE_GO_COOKIES"); p != "" {
		return p
	}
	local := filepath.Join(exeDir(), "cookies.txt")
	if _, err := os.Stat(local); err == nil {
		return local
	}
	if home, err := os.UserHomeDir(); err == nil {
		legacy := filepath.Join(home, ".config", "muse-cli", "cookies.txt")
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return local
}

func loadCookiesOrErr() (string, error) {
	path := cookiesPath()
	cookies, err := loadCookiesFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("尚未登入（找不到 %s）；執行 muse login", path)
		}
		return "", err
	}
	return cookies, nil
}

// ensureLogin validates saved cookies; on failure opens the browser
// login flow (dedicated profile, auto-save). Returns true if logged in.
func ensureLogin() bool {
	if cookies, err := loadCookiesOrErr(); err == nil {
		if _, err := fetchSessionInfo(chromeHTTPClient(), cookies); err == nil {
			return true
		}
	}
	fmt.Println("需要登入：即將開啟瀏覽器，請在視窗裡登入 muse.ai，登入後會自動儲存。")
	if err := browserLogin("", 5*time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, "登入失敗:", err)
		return false
	}
	return true
}

func connect() (*gateway, config, error) {
	cfg := loadConfig()
	cookies, err := loadCookiesOrErr()
	if err != nil {
		return nil, cfg, err
	}
	gw, err := connectGateway(cookies, cfg.VMID)
	return gw, cfg, err
}

// --- wizard (double-click) ---

func cmdWizard(projectArg string) int {
	if projectArg != "" {
		path, err := setProject(projectArg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "錯誤:", err)
			pauseIfInteractive()
			return 1
		}
		fmt.Println("專案:", path)
	}
	if !ensureLogin() {
		pauseIfInteractive()
		return 1
	}
	root := currentProject()
	info, err := ensureFileMCPDaemon(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "file MCP daemon 啟動失敗:", err)
		fmt.Println("（TUI 仍會開啟；可手動執行 muse serve）")
	} else {
		fmt.Println("目前專案:", info.Root)
		fmt.Println("file MCP daemon: 127.0.0.1:8765（token 在", info.TokenPath+"，不要貼到聊天裡）")
		if info.ServeURL != "" {
			fmt.Println("Tailscale Serve:", info.ServeURL)
		}
	}
	fmt.Println("開啟聊天介面…（/project 切換專案，Ctrl+C 離開，離開後背景 file MCP daemon 繼續執行）")
	return runTUI()
}

func pauseIfInteractive() {
	if isTerminal(os.Stdin) {
		fmt.Println("按 Enter 關閉")
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// --- subcommands ---

func cmdServe(args []string) int {
	if len(args) > 0 {
		if _, err := setProject(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, "錯誤:", err)
			return 1
		}
	}
	info, err := startFileMCP(currentProject())
	if err != nil {
		fmt.Fprintln(os.Stderr, "錯誤:", err)
		return 1
	}
	fmt.Println("目前專案:", info.Root)
	fmt.Println("file MCP 監聽 127.0.0.1:8765，token 在", info.TokenPath)
	if info.ServeURL != "" {
		fmt.Println("Tailscale Serve:", info.ServeURL)
	} else {
		fmt.Println("Tailscale Serve 未啟動（", info.ServeErr+"）；手動執行: tailscale serve --bg 8765")
	}
	fmt.Println("按 Ctrl+C 或關閉此視窗即停止。")
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sigCh:
		stopFileMCP()
	case <-fileMCPStopChan():
	}
	return 0
}

func cmdLogin(args []string) int {
	browserFlag := ""
	timeout := 5 * time.Minute
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--browser" && i+1 < len(args):
			browserFlag = args[i+1]
			i++
		case args[i] == "--timeout" && i+1 < len(args):
			secs, err := strconv.Atoi(args[i+1])
			if err != nil || secs <= 0 {
				fmt.Fprintln(os.Stderr, "error: --timeout needs positive seconds")
				return 2
			}
			timeout = time.Duration(secs) * time.Second
			i++
		default:
			fmt.Fprintln(os.Stderr, "usage: muse login [--browser <path>] [--timeout seconds]")
			return 2
		}
	}
	if err := browserLogin(browserFlag, timeout); err != nil {
		fmt.Fprintln(os.Stderr, "login failed:", err)
		return 1
	}
	return 0
}

func cmdStatus() int {
	projects, current := listProjects()
	fmt.Println("目前專案:", current)
	for _, p := range projects {
		mark := " "
		if p.Path == current {
			mark = "*"
		}
		fmt.Printf(" %s %s\t%s\n", mark, p.Name, p.Path)
	}
	fmt.Println("version: 執行中", buildVersion)
	if dv := diskVersion(exeDir()); dv != "" {
		fmt.Println("version: 磁碟上", dv)
		if banner := updateBannerText(buildVersion, dv); banner != "" {
			fmt.Println("注意:", banner)
		}
	} else {
		fmt.Println("version: 磁碟上 (未記錄，muse update 後寫入)")
	}
	cookies, err := loadCookiesOrErr()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	info, err := fetchSessionInfo(chromeHTTPClient(), cookies)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Println("auth: ok")
	fmt.Println("vm_id:", info.VMID)
	gw, _, err := connect()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway: connect failed:", err)
		return 1
	}
	defer gw.close()
	fmt.Println("gateway: connected (Noise XX)")
	if sess, err := gw.callJSON("sessions.list", nil, 30*time.Second); err == nil {
		if list, ok := sess["sessions"].([]any); ok {
			fmt.Println("sessions:", len(list))
		}
	}
	if unread, err := gw.callJSON("chat.unread_count", nil, 30*time.Second); err == nil {
		fmt.Println("unread:", unread)
	}
	if pending, err := gw.fetchApprovals(); err == nil {
		fmt.Println("pending approvals:", len(pending))
	}
	return 0
}

func cmdSend(args []string) int {
	wait := 300 * time.Second
	sessionArg := ""
	var words []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--session" && i+1 < len(args) {
			sessionArg = args[i+1]
			i++
		} else if args[i] == "--wait" && i+1 < len(args) {
			secs, err := strconv.Atoi(args[i+1])
			if err != nil {
				fmt.Fprintln(os.Stderr, "error: --wait needs seconds")
				return 2
			}
			wait = time.Duration(secs) * time.Second
			i++
		} else {
			words = append(words, args[i])
		}
	}
	text := strings.TrimSpace(strings.Join(words, " "))
	if text == "" {
		fmt.Fprintln(os.Stderr, `usage: muse send "message" [--wait seconds] [--session <name|main>]`)
		return 2
	}
	s := &gatewaySender{}
	sessionID := ""
	if sessionArg != "" {
		sess, err := s.ResolveSession(sessionArg, true)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		sessionID = sess.ID
		s.registerSessionBinding(sess, nil)
		fmt.Fprintln(os.Stderr, "session:", sess.label())
	}
	reply, err := s.SendStreamIn(sessionID, text, func(partial string) {
		fmt.Fprintf(os.Stderr, "\r%s", lastLine(sanitizeStreamingText(partial)))
	}, nil)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if reply != "" {
			fmt.Println(sanitizeDisplayText(reply))
		}
		return 1
	}
	if wait > 0 {
		fmt.Println(sanitizeDisplayText(reply))
	} else {
		fmt.Println("sent (fire-and-forget)")
	}
	_ = wait
	return 0
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	line := lines[len(lines)-1]
	if len([]rune(line)) > 100 {
		line = string([]rune(line)[:100]) + "…"
	}
	return line
}

// --- terminal mode (Herdr hc) ---

// gatewaySender owns a gateway connection with one reconnect retry.
type gatewaySender struct {
	mu  sync.Mutex
	gw  *gateway
	cfg config
	rec sessionRecovery
	// Test hooks; nil in production (real gateway is used).
	sendFn        func(sessionID, text string, onPartial, onTool func(string)) (string, error)
	historyFn     func(sessionID string, limit int) ([]map[string]any, error)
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
	return syncMessages(events), nil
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
	if id, title, ok := projectSession(path); ok {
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
func (s *gatewaySender) sendOnce(sessionID, text string, onPartial, onTool func(string)) (string, error) {
	if s.sendFn != nil {
		return s.sendFn(sessionID, text, onPartial, onTool)
	}
	gw, cfg, err := s.get()
	if err != nil {
		return "", err
	}
	return gw.sendAndWaitIn(sessionID, cfg.NodeID, text, 600*time.Second, onPartial, onTool)
}

func (s *gatewaySender) SendStreamIn(sessionID, text string, onPartial func(string), onTool func(string)) (string, error) {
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
	reply, err := s.sendStreamRetry(sessionID, text, onPartial, onTool)
	if fingerprint != "" && (err == nil || reply != "") {
		// Mark the live id too: stale-session recovery may have
		// recreated the session under a new id mid-send.
		markAgentsInjected(sessionID, fingerprint)
		markAgentsInjected(s.liveSessionID(sessionID), fingerprint)
	}
	return reply, err
}

// sendStreamRetry is SendStreamIn's attempt logic: stale-session
// recovery and one reconnect retry.
func (s *gatewaySender) sendStreamRetry(sessionID, text string, onPartial func(string), onTool func(string)) (string, error) {
	reply, err := s.sendOnce(sessionID, text, onPartial, onTool)
	if err != nil && reply == "" && sessionID != "" && isSessionNotFound(err) {
		// Stale session id: the 404 hit the baseline history read,
		// so nothing was sent. Recreate the session under the same
		// title, persist it, and retry once on the live id. Covers
		// terminal (hc), TUI send, and CLI send alike.
		live, rerr := s.recoverStaleSession(sessionID)
		if rerr == nil {
			return s.sendOnce(live.ID, text, onPartial, onTool)
		}
		return reply, err
	}
	if err != nil && reply == "" && s.sendFn == nil {
		// One reconnect attempt: the tunnel may have dropped while idle.
		s.mu.Lock()
		failed := s.gw
		s.mu.Unlock()
		s.reset(failed)
		return s.sendOnce(sessionID, text, onPartial, onTool)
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
		fmt.Fprintln(os.Stderr, "file MCP daemon 未啟動:", err)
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
		fmt.Fprintln(os.Stderr, "session 解析失敗，改用主對話:", err)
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

func usage() {
	fmt.Println(`muse：個人 Muse 本機端，一個 exe 搞定

  muse [專案路徑]     登入檢查 + file MCP + 聊天介面（雙擊就是這個）
  muse terminal [--session <名稱|main>] [--project <路徑|名稱>]  Herdr hc 迴圈（預設與 TUI 共用專案 session；--project 隔離專案/worktree；--session 名稱 = sub-agent 實例）
  muse serve [路徑]   只跑 file MCP（無介面）
  muse login          開瀏覽器登入，自動存 cookies
  muse status         登入、連線、專案狀態
  muse send "訊息" [--session <名稱|main>]  送出並印出回覆（預設主對話）
  muse version        顯示建置版本（git hash）
  muse update <新exe> [--restart-terminal]  安全換版（驗證、備份、失敗回滾；不動 cookies/config/token）
  muse restart-terminal [--name muse]  重啟 Herdr hc terminal 並等 READY
  muse skills [list]  列出 Agent Skills（專案 .muse/skills、~/.muse/skills，相容 .claude/.agents）

聊天介面裡 /project 列出專案，/project <路徑|名稱> 切換專案。`)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(cmdWizard(""))
	}
	switch args[0] {
	case "login":
		os.Exit(cmdLogin(args[1:]))
	case "status":
		os.Exit(cmdStatus())
	case "send":
		os.Exit(cmdSend(args[1:]))
	case "terminal":
		os.Exit(cmdTerminal(args[1:]))
	case "serve":
		os.Exit(cmdServe(args[1:]))
	case "version", "--version":
		fmt.Println("muse", buildVersion)
	case "update":
		os.Exit(cmdUpdate(args[1:]))
	case "restart-terminal":
		os.Exit(cmdRestartTerminal(args[1:]))
	case "skills":
		os.Exit(cmdSkills(args[1:]))
	case "probe-subscribe":
		os.Exit(cmdProbeSubscribe(args[1:]))
	case "help", "-h", "--help":
		usage()
	default:
		// A path argument: add/switch project and open the wizard.
		if _, err := os.Stat(args[0]); err == nil {
			os.Exit(cmdWizard(args[0]))
		}
		fmt.Fprintln(os.Stderr, "unknown command:", args[0])
		usage()
		os.Exit(2)
	}
}
