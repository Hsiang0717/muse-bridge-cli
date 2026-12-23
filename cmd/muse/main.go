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
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"muse/docs"
	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/protocol"
	"muse/internal/session"
	"muse/internal/terminal"
	"muse/internal/tui"
)

// buildVersion is stamped at build time:
// go build -ldflags "-X main.buildVersion=<semver|git-short-hash>"
// Unstamped dev builds keep "dev" so update-banner comparisons stay quiet.
var buildVersion = "dev"

// ensureLogin validates saved cookies; on failure opens the browser
// login flow (dedicated profile, auto-save). Returns true if logged in.
func ensureLogin() bool {
	if cookies, err := session.LoadCookiesOrErr(); err == nil {
		if _, err := protocol.FetchSessionInfo(protocol.ChromeHTTPClient(), cookies); err == nil {
			return true
		}
	}
	fmt.Println(i18n.T("需要登入：即將開啟瀏覽器，請在視窗裡登入 muse.ai，登入後會自動儲存。"))
	if err := protocol.BrowserLogin("", 5*time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, i18n.T("登入失敗:"), err)
		return false
	}
	return true
}

// --- wizard (double-click) ---

func cmdWizard(projectArg string) int {
	if projectArg != "" {
		path, err := config.SetProject(projectArg)
		if err != nil {
			fmt.Fprintln(os.Stderr, i18n.T("錯誤:"), err)
			pauseIfInteractive()
			return 1
		}
		fmt.Println(i18n.T("專案:"), path)
	}
	if !ensureLogin() {
		pauseIfInteractive()
		return 1
	}
	root := config.CurrentProject()
	info, err := mcp.EnsureFileMCPDaemon(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, i18n.T("file MCP daemon 啟動失敗:"), err)
		fmt.Println(i18n.T("（TUI 仍會開啟；可手動執行 muse serve）"))
	} else {
		fmt.Println(i18n.T("目前專案:"), info.Root)
		fmt.Println(i18n.T("file MCP daemon: 127.0.0.1:8765（token 在"), info.TokenPath+i18n.T("，不要貼到聊天裡）"))
		if info.ServeURL != "" {
			fmt.Println("Tailscale Serve:", info.ServeURL)
		}
	}
	fmt.Println(i18n.T("開啟聊天介面…（/project 切換專案，Ctrl+C 離開，離開後背景 file MCP daemon 繼續執行）"))
	sender := &session.GatewaySender{}
	defer sender.Close()
	if err := sender.Ensure(); err != nil {
		fmt.Println(i18n.T("連線失敗:"), err)
		pauseIfInteractive()
		return 1
	}
	if err := tui.Run(sender); err != nil {
		if errors.Is(err, tui.ErrRestartRequested) {
			// Release live gateway connection before replacing/supervising.
			sender.Close()
			return config.ReexecMuse(mcp.CurrentExePath(), nil)
		}
		if errors.Is(err, tui.ErrShutdownRequested) {
			sender.Close()
			return mcp.CmdShutdown(nil)
		}
		fmt.Println("error:", err)
		return 1
	}
	return 0
}

func pauseIfInteractive() {
	if config.IsTerminal(os.Stdin) {
		fmt.Println(i18n.T("按 Enter 關閉"))
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
}

// --- subcommands ---

func cmdServe(args []string) int {
	if len(args) > 0 {
		if _, err := config.SetProject(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T("錯誤:"), err)
			return 1
		}
	}
	info, err := mcp.StartFileMCP(config.CurrentProject())
	if err != nil {
		fmt.Fprintln(os.Stderr, i18n.T("錯誤:"), err)
		return 1
	}
	fmt.Println(i18n.T("目前專案:"), info.Root)
	fmt.Println(i18n.T("file MCP 監聽 127.0.0.1:8765，token 在"), info.TokenPath)
	if info.ServeURL != "" {
		fmt.Println("Tailscale Serve:", info.ServeURL)
	} else {
		fmt.Println(i18n.T("Tailscale Serve 未啟動（"), info.ServeErr+i18n.T("）；手動執行: tailscale serve --bg 8765"))
	}
	fmt.Println(i18n.T("按 Ctrl+C 或關閉此視窗即停止。"))
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sigCh:
		mcp.StopFileMCP()
	case <-mcp.FileMCPStopChan():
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
	if err := protocol.BrowserLogin(browserFlag, timeout); err != nil {
		fmt.Fprintln(os.Stderr, "login failed:", err)
		return 1
	}
	return 0
}

func cmdStatus() int {
	projects, current := config.ListProjects()
	fmt.Println(i18n.T("目前專案:"), current)
	for _, p := range projects {
		mark := " "
		if p.Path == current {
			mark = "*"
		}
		fmt.Printf(" %s %s\t%s\n", mark, p.Name, p.Path)
	}
	fmt.Println(i18n.T("version: CLI"), buildVersion)
	pr := mcp.ProbeFileMCPDetail("", mcp.ReadExistingAdminToken())
	if pr.Reachable && pr.Status.Version != "" {
		fmt.Printf("%s %s (pid %d)\n", i18n.T("version: daemon"), pr.Status.Version, pr.Status.PID)
	} else if pr.Reachable {
		fmt.Printf("%s (unknown, pid %d)\n", i18n.T("version: daemon"), pr.Status.PID)
	} else {
		fmt.Println(i18n.T("version: daemon (未連線)"))
	}
	if dv := mcp.DiskVersion(config.ExeDir()); dv != "" {
		fmt.Println(i18n.T("version: 磁碟上"), dv)
		if banner := mcp.UpdateBannerText(buildVersion, dv); banner != "" {
			fmt.Println(i18n.T("注意:"), banner)
		}
		if pr.Reachable && pr.Status.Version != "" && pr.Status.Version != dv {
			if banner := mcp.UpdateBannerText(pr.Status.Version, dv); banner != "" {
				fmt.Println(i18n.T("注意:"), banner)
			}
		}
	} else {
		fmt.Println(i18n.T("version: 磁碟上 (未記錄，muse update 後寫入)"))
	}
	cookies, err := session.LoadCookiesOrErr()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	info, err := protocol.FetchSessionInfo(protocol.ChromeHTTPClient(), cookies)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Println("auth: ok")
	fmt.Println("vm_id:", info.VMID)
	gw, _, err := session.Connect()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway: connect failed:", err)
		return 1
	}
	defer gw.Close()
	fmt.Println("gateway: connected (Noise XX)")
	if list, err := session.ListSessions(gw); err == nil {
		fmt.Println("sessions:", len(list))
	}
	if unread, err := gw.UnreadCount(); err == nil {
		fmt.Println("unread:", unread)
	}
	if pending, err := gw.FetchApprovals(); err == nil {
		fmt.Println("pending approvals:", len(pending))
	}
	return 0
}

func cmdSend(args []string) int {
	wait := 300 * time.Second
	sessionArg := ""
	var attachPaths []string
	var words []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--session" && i+1 < len(args) {
			sessionArg = args[i+1]
			i++
		} else if args[i] == "--attach" && i+1 < len(args) {
			attachPaths = append(attachPaths, args[i+1])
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
	if text == "" && len(attachPaths) == 0 {
		fmt.Fprintln(os.Stderr, `usage: muse send "message" [--wait seconds] [--session <name|main>] [--attach <file>]`)
		return 2
	}
	s := &session.GatewaySender{}
	sessionID := ""
	if sessionArg != "" {
		sess, err := s.ResolveSession(sessionArg, true)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		sessionID = sess.ID
		s.RegisterSessionBinding(sess, nil)
		fmt.Fprintln(os.Stderr, "session:", sess.Label())
	}
	var onPartial func(string)
	if wait > 0 {
		onPartial = func(partial string) {
			fmt.Fprintf(os.Stderr, "\r%s", lastLine(session.SanitizeStreamingText(partial)))
		}
	}
	reply, err := s.SendStreamWithAttachmentsIn(sessionID, text, attachPaths, wait, onPartial, nil)
	if wait > 0 {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if reply != "" {
			fmt.Println(session.SanitizeDisplayText(reply))
		}
		return 1
	}
	if wait > 0 {
		fmt.Println(session.SanitizeDisplayText(reply))
	} else {
		fmt.Println("sent (fire-and-forget)")
	}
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

func cmdPlaybook(args []string) int {
	agent := false
	showPath := false
	for _, a := range args {
		switch a {
		case "--agent", "agent":
			agent = true
		case "--path", "path":
			showPath = true
		case "-h", "--help":
			fmt.Println("usage: muse playbook [--agent] [--path]")
			return 0
		default:
			fmt.Fprintln(os.Stderr, "usage: muse playbook [--agent] [--path]")
			return 2
		}
	}
	if showPath {
		name := "playbook.md"
		if agent {
			name = "playbook-agent.md"
		}
		exeDir := filepath.Dir(mcp.CurrentExePath())
		candidates := []string{
			filepath.Join(exeDir, "docs", name),
			filepath.Join(exeDir, name),
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				fmt.Println(c)
				return 0
			}
		}
		fmt.Printf("embedded:docs/%s (run `muse playbook", name)
		if agent {
			fmt.Print(" --agent")
		}
		fmt.Println("`)")
		return 0
	}
	if agent {
		fmt.Print(docs.PlaybookAgentMD)
	} else {
		fmt.Print(docs.PlaybookMD)
	}
	return 0
}

func usage() {
	fmt.Println(i18n.T(`muse：個人 Muse 本機端，一個 exe 搞定

  muse [專案路徑]     登入檢查 + file MCP + 聊天介面（雙擊就是這個）
  muse terminal [--session <名稱|main>] [--project <路徑|名稱>]  Herdr hc 迴圈（預設與 TUI 共用專案 session；--project 隔離專案/worktree；--session 名稱 = sub-agent 實例）
  muse terminal restart [--name muse]  重啟 Herdr hc terminal 並等 READY
  muse serve [路徑]   只跑 file MCP（無介面）
  muse login          開瀏覽器登入，自動存 cookies
  muse status         登入、連線、專案狀態
  muse send "訊息" [--session <名稱|main>] [--attach <檔案>]  送出並印出回覆（預設主對話）
  muse version        顯示建置版本（git hash）
  muse update <新exe> [--restart-terminal]  安全換版（驗證、備份、失敗回滾；不動 cookies/config/token）
  muse shutdown [--name muse] [--timeout seconds] [--json]  優雅關閉 daemon、hc terminal 與背景任務（保留 autostart）
  muse autostart [on|off|status]  開機自啟 file MCP daemon（登入後自動上線）
  muse approvals <status|lint|diff|trust|reset|allow-dir>  管理本機授權閘門政策（trust 更新政策基準 hash，不同於 TUI /approvals unlock 解除執行期 panic_lock）
  muse debug <subscribe|history> [flags]  診斷上游訂閱與歷史事件結構（唯讀）
  muse playbook [--agent] [--path]  顯示內建操作手冊（或 agent 精簡版 / 隨附路徑）
  muse skills [list]  列出 Agent Skills（專案 .muse/skills、~/.muse/skills，相容 .claude/.agents）

聊天介面裡 /project 列出專案，/project <路徑|名稱> 切換專案；/help playbook 檢視完整手冊。`))
}

func cmdDebug(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Println("usage: muse debug <subscribe|history> [flags]")
		return 0
	}
	switch args[0] {
	case "subscribe":
		return protocol.CmdProbeSubscribe(args[1:], resolveProbeSession)
	case "history":
		return protocol.CmdProbeHistory(args[1:], resolveProbeSession)
	default:
		fmt.Fprintf(os.Stderr, "unknown debug subcommand: %s\n", args[0])
		fmt.Fprintln(os.Stderr, "usage: muse debug <subscribe|history> [flags]")
		return 2
	}
}

func resolveProbeSession(sessionArg string) (*protocol.Gateway, string, string, error) {
	s := &session.GatewaySender{}
	sid := sessionArg
	title := ""
	switch sessionArg {
	case "":
		sess, err := s.ResolveProjectSession()
		if err != nil {
			return nil, "", "", err
		}
		sid, title = sess.ID, sess.Title
	case "main":
		sid = ""
	}
	gw, _, err := s.Get()
	if err != nil {
		return nil, "", "", err
	}
	return gw, sid, title, nil
}

func main() {
	// Explicit composition root: sync build version and wire cross-package
	// callbacks without hidden init() side effects.
	config.BuildVersion = buildVersion
	mcp.WireConfigHooks()
	tui.WireSessionHooks()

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
		// Route `muse terminal restart` here before terminal.CmdTerminal to respect DAG
		// (internal/terminal does not depend on mcp update/restart helpers).
		if len(args) > 1 && args[1] == "restart" {
			os.Exit(mcp.CmdRestartTerminal(args[2:]))
		}
		os.Exit(terminal.CmdTerminal(args[1:], func() error {
			if !ensureLogin() {
				return errors.New("login failed")
			}
			return nil
		}))
	case "serve":
		os.Exit(cmdServe(args[1:]))
	case "version", "--version":
		fmt.Println("muse", buildVersion)
	case "update":
		os.Exit(mcp.CmdUpdate(args[1:]))
	case "shutdown":
		os.Exit(mcp.CmdShutdown(args[1:]))
	case "autostart":
		os.Exit(mcp.CmdAutostart(args[1:]))
	case "approvals":
		os.Exit(mcp.CmdApprovals(args[1:]))
	case "debug":
		os.Exit(cmdDebug(args[1:]))
	case "playbook":
		os.Exit(cmdPlaybook(args[1:]))
	case mcp.RestartHelperArg:
		os.Exit(mcp.CmdRestartHelper(args[1:]))
	case "skills":
		os.Exit(tui.CmdSkills(args[1:]))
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
