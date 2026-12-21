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
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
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

// museHomeDir returns ~/.muse (or $MUSE_HOME when set) where Muse stores
// its config, credentials, token, logs, browser profile, and MUSE.md.
func museHomeDir() string {
	if p := strings.TrimSpace(os.Getenv("MUSE_HOME")); p != "" {
		return filepath.Clean(p)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".muse")
	}
	return exeDir()
}

func ensureMuseHomeDir() string {
	dir := museHomeDir()
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func cookiesPath() string {
	if p := os.Getenv("MUSE_COOKIES"); p != "" {
		return p
	}
	return filepath.Join(museHomeDir(), "cookies.txt")
}

func loadCookiesOrErr() (string, error) {
	path := cookiesPath()
	cookies, err := loadCookiesFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf(tr("尚未登入（找不到 %s）；執行 muse login"), path)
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
	fmt.Println(tr("需要登入：即將開啟瀏覽器，請在視窗裡登入 muse.ai，登入後會自動儲存。"))
	if err := browserLogin("", 5*time.Minute); err != nil {
		fmt.Fprintln(os.Stderr, tr("登入失敗:"), err)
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
			fmt.Fprintln(os.Stderr, tr("錯誤:"), err)
			pauseIfInteractive()
			return 1
		}
		fmt.Println(tr("專案:"), path)
	}
	if !ensureLogin() {
		pauseIfInteractive()
		return 1
	}
	root := currentProject()
	info, err := ensureFileMCPDaemon(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, tr("file MCP daemon 啟動失敗:"), err)
		fmt.Println(tr("（TUI 仍會開啟；可手動執行 muse serve）"))
	} else {
		fmt.Println(tr("目前專案:"), info.Root)
		fmt.Println(tr("file MCP daemon: 127.0.0.1:8765（token 在"), info.TokenPath+tr("，不要貼到聊天裡）"))
		if info.ServeURL != "" {
			fmt.Println("Tailscale Serve:", info.ServeURL)
		}
	}
	fmt.Println(tr("開啟聊天介面…（/project 切換專案，Ctrl+C 離開，離開後背景 file MCP daemon 繼續執行）"))
	return runTUI()
}

func pauseIfInteractive() {
	if isTerminal(os.Stdin) {
		fmt.Println(tr("按 Enter 關閉"))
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
			fmt.Fprintln(os.Stderr, tr("錯誤:"), err)
			return 1
		}
	}
	info, err := startFileMCP(currentProject())
	if err != nil {
		fmt.Fprintln(os.Stderr, tr("錯誤:"), err)
		return 1
	}
	fmt.Println(tr("目前專案:"), info.Root)
	fmt.Println(tr("file MCP 監聽 127.0.0.1:8765，token 在"), info.TokenPath)
	if info.ServeURL != "" {
		fmt.Println("Tailscale Serve:", info.ServeURL)
	} else {
		fmt.Println(tr("Tailscale Serve 未啟動（"), info.ServeErr+tr("）；手動執行: tailscale serve --bg 8765"))
	}
	fmt.Println(tr("按 Ctrl+C 或關閉此視窗即停止。"))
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
	fmt.Println(tr("目前專案:"), current)
	for _, p := range projects {
		mark := " "
		if p.Path == current {
			mark = "*"
		}
		fmt.Printf(" %s %s\t%s\n", mark, p.Name, p.Path)
	}
	fmt.Println(tr("version: 執行中"), buildVersion)
	if dv := diskVersion(exeDir()); dv != "" {
		fmt.Println(tr("version: 磁碟上"), dv)
		if banner := updateBannerText(buildVersion, dv); banner != "" {
			fmt.Println(tr("注意:"), banner)
		}
	} else {
		fmt.Println(tr("version: 磁碟上 (未記錄，muse update 後寫入)"))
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
	if list, err := gw.listSessions(); err == nil {
		fmt.Println("sessions:", len(list))
	}
	if unread, err := gw.unreadCount(); err == nil {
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
	var onPartial func(string)
	if wait > 0 {
		onPartial = func(partial string) {
			fmt.Fprintf(os.Stderr, "\r%s", lastLine(sanitizeStreamingText(partial)))
		}
	}
	reply, err := s.SendStreamWithAttachmentsIn(sessionID, text, attachPaths, wait, onPartial, nil)
	if wait > 0 {
		fmt.Fprintln(os.Stderr)
	}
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

func usage() {
	fmt.Println(tr(`muse：個人 Muse 本機端，一個 exe 搞定

  muse [專案路徑]     登入檢查 + file MCP + 聊天介面（雙擊就是這個）
  muse terminal [--session <名稱|main>] [--project <路徑|名稱>]  Herdr hc 迴圈（預設與 TUI 共用專案 session；--project 隔離專案/worktree；--session 名稱 = sub-agent 實例）
  muse serve [路徑]   只跑 file MCP（無介面）
  muse login          開瀏覽器登入，自動存 cookies
  muse status         登入、連線、專案狀態
  muse send "訊息" [--session <名稱|main>] [--attach <檔案>]  送出並印出回覆（預設主對話）
  muse version        顯示建置版本（git hash）
  muse update <新exe> [--restart-terminal]  安全換版（驗證、備份、失敗回滾；不動 cookies/config/token）
  muse restart-terminal [--name muse]  重啟 Herdr hc terminal 並等 READY
  muse autostart [on|off|status]  開機自啟 file MCP daemon（登入後自動上線）
  muse skills [list]  列出 Agent Skills（專案 .muse/skills、~/.muse/skills，相容 .claude/.agents）

聊天介面裡 /project 列出專案，/project <路徑|名稱> 切換專案。`))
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
	case "autostart":
		os.Exit(cmdAutostart(args[1:]))
	case restartHelperArg:
		os.Exit(cmdRestartHelper(args[1:]))
	case "skills":
		os.Exit(cmdSkills(args[1:]))
	case "probe-subscribe":
		os.Exit(cmdProbeSubscribe(args[1:]))
	case "probe-history":
		os.Exit(cmdProbeHistory(args[1:]))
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
