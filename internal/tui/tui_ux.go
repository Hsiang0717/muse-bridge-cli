package tui

// TUI chrome and layout helpers: rotating placeholder hints, welcome
// card, two-line header, ANSI-aware truncation/wrapping/frame fitting,
// and the ? shortcut guide. Completion logic lives in tui_completion.go
// and Herdr status detection lives in tui_hc.go.

import (
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

// --- placeholder hints ---

var placeholderHints = []string{
	"輸入訊息，或 / 查看指令",
	"@檔案 附加檔案，例如 @README.md",
	"/project 切換專案",
	"/session new <名稱> 開 sub-agent 實例",
	"/skills 查看 Agent Skills",
	"? 查看快捷鍵",
	"直接問 Muse，或請它改這個專案的程式",
}

// placeholderFor picks contextual hints first (busy, approval,
// connecting), otherwise rotates through placeholderHints.
func placeholderFor(busy bool, pendingApprovals, pendingLocalApprovals int, sessReady bool, tick int) string {
	switch {
	case pendingApprovals > 0:
		return i18n.T("有核准請求待處理，按 F2 開啟")
	case pendingLocalApprovals > 0:
		return i18n.Tf("%d 個本機授權待處理，按 F3 開啟", pendingLocalApprovals)
	case busy:
		return i18n.T("Muse 回覆中…（Esc 中斷）")
	case !sessReady:
		return i18n.T("連接 session 中…")
	default:
		if tick < 0 {
			tick = 0
		}
		return i18n.T(placeholderHints[(tick/3)%len(placeholderHints)])
	}
}

// --- welcome / header text ---

func projectDisplayName(path string) string {
	if path == "" {
		return i18n.T("(未設定)")
	}
	return filepath.Base(path)
}

// displaySourceLabel converts a gateway message source or
// client_app_id into a user-facing badge, suppressing opaque
// internal transport tags such as "runtime", "gateway", or "server".
func displaySourceLabel(source string) string {
	clean := strings.TrimSpace(session.SanitizeDisplayText(source))
	if clean == "" {
		return ""
	}
	if clean == "背景" {
		return i18n.T("背景")
	}
	lower := strings.ToLower(clean)
	switch lower {
	case "runtime", "gateway", "server", "agent", "api", "system", "default", "unknown", "chat":
		return ""
	}
	// Verified live 2026-12-21: web sends client_app_id
	// "hatch-web"; the Android app sends a numeric app id
	// (e.g. "4331325740476680") with no other platform field,
	// so an all-digits id is the mobile App badge. Never show
	// the raw id.
	allDigits := true
	for _, r := range clean {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	switch {
	case allDigits:
		return i18n.T("role.source.app")
	case strings.Contains(lower, "web"):
		return i18n.T("role.source.web")
	case strings.Contains(lower, "ios"),
		strings.Contains(lower, "android"),
		strings.Contains(lower, "mobile"),
		strings.Contains(lower, "app"):
		return i18n.T("role.source.app")
	default:
		return clean
	}
}

func welcomeHCLine(hc session.HCStatus) string {
	return cardBarStyle.Render("┃ ") + subtleStyle.Render("Herdr    ") +
		renderStatusDot(hc.Found) + " " + statusStyle.Render("Herdr/"+hc.Text(true))
}

// welcomeLines is the startup hero block: responsive gradient ASCII
// wordmark + workspace/session/MCP/Herdr status card + quick keys.
// Shown on startup, /clear, and session/project switches.
func welcomeLines(sess session.Session, sessReady bool, hc session.HCStatus) []string {
	return renderWelcomeHero(sess, sessReady, hc, 80)
}

// welcomeLinesForWidth builds the startup hero sized to the active
// reading column width so wide terminals center the logo and card.
func welcomeLinesForWidth(sess session.Session, sessReady bool, hc session.HCStatus, width int) []string {
	return renderWelcomeHero(sess, sessReady, hc, width)
}

// headerLines is the always-visible two-line Editorial Studio header.
// Line 1: ✦ MUSE pill · 專案 <name> · Session <label> (+ right theme pill).
// The session label is budgeted first so it is never the part chopped;
// the project name ellipsizes instead. Line 2: MCP · Herdr · path.
func headerLines(sess session.Session, sessReady bool, hc session.HCStatus, width int) []string {
	return headerLinesWithMeta(sess, sessReady, hc, width, gitStatus{}, "")
}

// headerLinesWithMeta extends headerLines with optional git branch/dirty
// and approval lock/pause pills right-aligned on wide terminals.
func headerLinesWithMeta(sess session.Session, sessReady bool, hc session.HCStatus, width int, git gitStatus, approvalModeLabel string) []string {
	proj := config.CurrentProject()
	sessText := sess.Label()
	if !sessReady {
		sessText = i18n.T("header.connecting")
	}
	if width <= 0 {
		width = 80
	}
	mcpOK := mcp.GetFileMCPState().Running
	badge := brandBadgeStyle.Render("✦ MUSE")
	sep := subtleStyle.Render(" · ")
	sessSeg := sep + renderStatusDot(sessReady) + " " + statusStyle.Render(i18n.T("header.session")+sessText)

	// Line 2: semantic telemetry strip + shortened path.
	mcpText := mcp.FileMCPStatusText(false)
	hcText := hc.Text(false)
	prefix := "  " + renderStatusDot(mcpOK) + " " + statusStyle.Render(mcpText) +
		sep + renderStatusDot(hc.Found) + " " + statusStyle.Render(hcText) + sep
	line2 := prefix + subtleStyle.Render(
		shortenPath(proj, max(width-lipgloss.Width(prefix), 8)))

	// Line 1: budget project name after badge + session segment.
	projPrefix := sep + subtleStyle.Render(i18n.T("header.project"))
	projBudget := width - lipgloss.Width(badge) - lipgloss.Width(projPrefix) - lipgloss.Width(sessSeg)
	projName := projectDisplayName(proj)
	if projBudget < 4 {
		line1 := badge + sessSeg
		return []string{truncateLine(line1, width), truncateLine(line2, width)}
	}
	if lipgloss.Width(projName) > projBudget {
		projName = truncateLine(projName, projBudget)
	}
	line1 := badge + projPrefix + accentStyle.Render(projName) + sessSeg

	// On wide terminals, right-align compact pills prioritizing approval
	// lock/pause badge + git branch/dirty pill, then theme:<name>.
	var pills []string
	if approvalModeLabel != "" {
		pills = append(pills, warnStyle.Render(approvalModeLabel))
	}
	if gb := git.badge(); gb != "" {
		pills = append(pills, pillMutedStyle.Render(gb))
	}
	themePill := pillMutedStyle.Render("theme:" + currentThemeName)

	withTheme := append(append([]string(nil), pills...), themePill)
	right := strings.Join(withTheme, " ")
	if rem := width - lipgloss.Width(line1) - lipgloss.Width(right); rem >= 3 {
		line1 += strings.Repeat(" ", rem) + right
	} else if len(pills) > 0 {
		if right = strings.Join(pills, " "); width-lipgloss.Width(line1)-lipgloss.Width(right) >= 3 {
			line1 += strings.Repeat(" ", width-lipgloss.Width(line1)-lipgloss.Width(right)) + right
		} else if len(pills) > 1 {
			if rem := width - lipgloss.Width(line1) - lipgloss.Width(pills[0]); rem >= 3 {
				line1 += strings.Repeat(" ", rem) + pills[0]
			}
		}
	}
	return []string{truncateLine(line1, width), truncateLine(line2, width)}
}

// truncateLine caps a rendered line to width cells, ANSI-aware,
// marking the cut with an ellipsis so truncated paths/status are
// visibly incomplete rather than silently chopped.
func truncateLine(s string, width int) string {
	if width <= 0 {
		return s
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}
	return ansi.Truncate(s, width, "…")
}

// shortenPath middle-ellipsizes a long path to max cells, keeping
// the drive/root and the final components (the identifying parts).
func shortenPath(path string, maxCells int) string {
	if maxCells <= 0 || lipgloss.Width(path) <= maxCells {
		return path
	}
	sep := "/"
	if strings.Contains(path, "\\") {
		sep = "\\"
	}
	parts := strings.Split(path, sep)
	// Keep head + as many tail parts as fit: C:\…\parent\name
	for tail := len(parts) - 1; tail >= 1; tail-- {
		cand := parts[0] + sep + "…" + sep + strings.Join(parts[len(parts)-tail:], sep)
		if lipgloss.Width(cand) <= maxCells {
			return cand
		}
	}
	return truncateLine(path, maxCells)
}

// wrapLine wraps one rendered line to width cells, ANSI-aware,
// breaking long CJK runs and long words. Trailing padding (e.g.
// glamour's full-width background fill) is trimmed first so it
// does not produce blank continuation lines.
func wrapLine(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	s = expandTabs(s)
	s = strings.TrimRight(s, " ")
	if lipgloss.Width(s) <= width {
		return []string{s}
	}
	return strings.Split(ansi.Wrap(s, width, " -/\\"), "\n")
}

// fitFrame forces the rendered frame to exactly height lines, each
// at most width cells. A frame taller/wider than the terminal makes
// the terminal wrap/scroll, which leaves stale lines on screen
// (duplicate placeholder/header rows). Overflow is absorbed from
// the top of the conversation body (index 2), never from the
// header, input, or footer; short frames pad the body area.
func fitFrame(parts []string, width, height int) string {
	var lines []string
	for _, part := range parts {
		for _, l := range strings.Split(part, "\n") {
			lines = append(lines, truncateLine(expandTabs(l), width))
		}
	}
	if height <= 0 {
		return strings.Join(lines, "\n")
	}
	if len(lines) > height {
		excess := len(lines) - height
		// Drop excess from the body (after the 2 header lines),
		// keeping the newest body lines and the bottom chrome.
		drop := min(excess, max(len(lines)-5, 0))
		if drop > 0 {
			lines = append(lines[:2], lines[2+drop:]...)
		}
		if len(lines) > height {
			lines = lines[len(lines)-height:]
		}
	}
	for len(lines) < height {
		// Pad just above the divider/input chrome at the bottom.
		at := max(len(lines)-3, 2)
		lines = append(lines[:at], append([]string{""}, lines[at:]...)...)
	}
	return strings.Join(lines, "\n")
}

func shortcutRow(key, desc string) string {
	const keyCol = 14
	pad := ""
	if kw := lipgloss.Width(key); kw < keyCol {
		pad = strings.Repeat(" ", keyCol-kw)
	}
	return "  " + keycapStyle.Render(key) + pad + "  " + statusStyle.Render(desc)
}

// shortcutLines is the ? / F1 overlay content using default keybindings.
func shortcutLines() []string {
	return shortcutLinesFor(defaultKeybindings())
}

// shortcutLinesFor renders the ? / F1 overlay reflecting active keybindings.
func shortcutLinesFor(kb keybindingsConfig) []string {
	return []string{
		brandBadgeStyle.Render(i18n.T("✦ 快捷鍵指南")) + subtleStyle.Render(i18n.T("  ↑↓/j/k/PgUp/PgDn/Space 捲動 · g/G 首尾 · Esc/q/?/F1 關閉")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ 輸入與編輯")),
		shortcutRow("Enter", i18n.T("送出訊息 / 補完選取項（回覆中送出 = 排入佇列）")),
		shortcutRow(kb.display("newline"), i18n.T("多行輸入換行（Ctrl+J / Alt+Enter 亦可；Enter 送出整段）")),
		shortcutRow(kb.display("expand_paste"), i18n.T("展開游標最近的摺疊貼上區塊（paste chip）")),
		shortcutRow(kb.display("draft_stash"), i18n.T("kb.draft_stash")),
		shortcutRow("Ctrl+A / E", i18n.T("移到行首 / 行尾")),
		shortcutRow("Alt+B / F", i18n.T("向左 / 向右移動一個詞彙（Ctrl+←/→ 亦可）")),
		shortcutRow("Ctrl+U/K/W", i18n.T("刪到行首 / 刪到行尾 / 刪左側一個詞彙")),
		shortcutRow(kb.display("history_search"), i18n.T("搜尋輸入歷史（打字篩選，↑↓/Ctrl+R 找，PgUp/PgDn 跳，Enter 選取）")),
		shortcutRow(kb.display("external_editor"), i18n.T("用外部編輯器（$EDITOR）編輯草稿")),
		shortcutRow("!", i18n.T("本機指令模式：提示符號變 !，Enter 在專案目錄執行（Esc 或刪掉 ! 離開）")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ 選單與工作區")),
		shortcutRow("/", i18n.T("指令選單（↑↓/Ctrl+P/N 選擇，→ 進子選單，Tab 填入，Enter 確認，←/Esc 返回）")),
		shortcutRow(kb.display("command_palette"), i18n.T("指令面板（開啟全部 slash 指令）")),
		shortcutRow("@", i18n.T("附加檔案選單（模糊搜尋專案檔案，← 回上層目錄）")),
		shortcutRow(kb.display("sidebar_toggle"), i18n.T("開關右側即時狀態欄（寬螢幕 >= 116 欄；或輸入 /settings sidebar）")),
		shortcutRow(kb.display("jobs_manager"), i18n.T("開關 /jobs 背景任務管理面板")),
		shortcutRow(kb.display("help_shortcuts")+" / ?", i18n.T("開關快捷鍵說明（? 僅限輸入框空白時）")),
		shortcutRow(i18n.T("子選單"), i18n.T("/project /session /settings /help /export /approvals /jobs /skills /agents（打字篩選，←/Esc 回上層）")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ 捲動與選取")),
		shortcutRow("↑ / ↓", i18n.T("移動多行游標或輸入歷史（選單開啟時改為選單導航）")),
		shortcutRow("PgUp / PgDn", i18n.T("對話半頁捲動")),
		shortcutRow("Home / End", i18n.T("回到頂部 / 底端（Ctrl+Home/End 強制捲動）")),
		shortcutRow(i18n.T("滑鼠滾輪"), i18n.T("捲動對話（Shift+滾輪更快；選單開啟時滾輪選取）")),
		shortcutRow(i18n.T("點卷軸"), i18n.T("跳到該位置；點輸入框聚焦；點 ↓ 新訊息回到底部")),
		shortcutRow(i18n.T("滑鼠拖曳"), i18n.T("選取文字（反白顯示，放開自動複製；點一下清除）")),
		shortcutRow("Ctrl+C", i18n.T("複製選取文字（無選取時離開）")),
		shortcutRow("Ctrl+Shift+C", i18n.T("複製選取文字")),
		shortcutRow(i18n.T("Shift+方向鍵"), i18n.T("擴大/縮小選取範圍")),
		shortcutRow(i18n.T("Shift+拖曳"), i18n.T("終端機原生選取（仍可用）")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ 核准與中斷")),
		shortcutRow("Esc", i18n.T("逐層返回：確認 → 細節/更多 → 浮層/選單 · 中斷回覆 · 退出 ! · 收回佇列 · 清草稿")),
		shortcutRow(kb.display("approval_cloud"), i18n.T("重開官方雲端核准選單（付款／帳密／對外連線）")),
		shortcutRow(kb.display("approval_local"), i18n.T("重開本機授權選單／無待辦時開狀態面板")),
		shortcutRow("[/] · PgUp/Dn", i18n.T("多筆核准切換（F2/F3 皆支援，切換時重設選項與防誤按鎖）")),
		shortcutRow("Shift+↑ / ↓", i18n.T("kb.approval_bg_scroll")),
		shortcutRow("←/→/Tab/1-9", i18n.T("核准選項移動與直選（Home/End 首尾，i/d 展開官方細節，M 本機更多選項）")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ /jobs 任務管理（F4）")),
		shortcutRow("Tab / ← / →", i18n.T("切換清單與日誌欄（h 回清單，Enter/l 進日誌）")),
		shortcutRow("↑↓/j/k/g/G", i18n.T("移動或捲動；Space/PgDn 翻頁；f 篩選清單/切換追尾")),
		shortcutRow("i / z / r", i18n.T("詳情 / 放大 / 重新整理")),
		shortcutRow("/ · n/N · x/K", i18n.T("搜尋日誌 · 上/下筆結果 · 強制停止任務 · q/F4/Esc 關閉")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ /approvals 設定編輯器")),
		shortcutRow("Tab / 1-3", i18n.T("切換分頁（Categories / Dirs / Tools）")),
		shortcutRow("h/j/k/l", i18n.T("移動游標／調整欄位值；Enter/Space 循環選項")),
		shortcutRow("a / d / r", i18n.T("Dirs 新增/刪除目錄 · Tools 重設覆寫（衝突時載入最新）")),
		shortcutRow("Ctrl+S / s", i18n.T("預覽差異並儲存（Esc 有未儲存保護）")),
		"",
		sectionHeadStyle.Render(i18n.T("▸ 常用指令與進階功能")),
		statusStyle.Render(i18n.T("  指令: /help /project /session /status /settings /jobs /approvals /diff /search /export /agents /skills /clear /restart /shutdown /quit")),
		statusStyle.Render(i18n.T("  主題: /settings theme ") + strings.Join(tuiThemeOrder, " | ")),
		statusStyle.Render(i18n.T("  匯出與複製: /export [路徑|copy] · 附件: @ 檔案 · 歷史: Ctrl+R · 手冊: /help playbook")),
		statusStyle.Render(i18n.T("  自訂指令: <專案>/.muse/commands/<名稱>.md（$ARGUMENTS 代入參數）")),
		statusStyle.Render(i18n.T("  Session = agent 實例: 專案預設與 hc 共用 · /session new <名稱> 開 sub-agent · /session default 回專案 agent")),
		statusStyle.Render(i18n.T("  AGENTS.md: 專案 AGENTS.md/.agents/AGENTS.md/CLAUDE.md 常駐指令，/agents 查看、/agents reload 重新注入")),
		statusStyle.Render(i18n.T("  Agent Skills: /skills 列出 · /skills <名稱> [參數] 或 /<skill名稱> 呼叫（.muse/skills/<名稱>/SKILL.md）")),
		subtleStyle.Render(i18n.T("  按 Esc / q / ? / F1 關閉")),
	}
}
