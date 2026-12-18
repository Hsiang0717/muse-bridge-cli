package main

// TUI chrome and layout helpers: rotating placeholder hints, welcome
// card, two-line header, ANSI-aware truncation/wrapping/frame fitting,
// and the ? shortcut guide. Completion logic lives in tui_completion.go
// and Herdr status detection lives in tui_hc.go.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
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
func placeholderFor(busy bool, pendingApprovals int, sessReady bool, tick int) string {
	switch {
	case pendingApprovals > 0:
		return "有核准請求待處理，按 F2 開啟"
	case busy:
		return "Muse 回覆中…（Esc 中斷）"
	case !sessReady:
		return "連接 session 中…"
	default:
		if tick < 0 {
			tick = 0
		}
		return placeholderHints[(tick/3)%len(placeholderHints)]
	}
}

// --- welcome / header text ---

func projectDisplayName(path string) string {
	if path == "" {
		return "(未設定)"
	}
	return filepath.Base(path)
}

func welcomeHCLine(hc hcStatus) string {
	return cardBarStyle.Render("┃ ") + subtleStyle.Render("Herdr    ") +
		renderStatusDot(hc.Found) + " " + statusStyle.Render("Herdr/"+hc.text(true))
}

// welcomeLines is the startup block: where am I, which session, is
// file MCP up, can other agents reach Muse via hc, and how to get
// help. Shown on startup, /clear, and session/project switches.
func welcomeLines(sess session, sessReady bool, hc hcStatus) []string {
	proj := currentProject()
	sessText := sess.label()
	if !sessReady {
		sessText = "連接中…（預設 " + defaultProjectSessionTitle(proj) + "）"
	} else if sess.ID != "" {
		sessText += "（agent 實例；專案預設與 hc 共用，不汙染主對話）"
	}
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	agentsLine := agentsWelcomeText(proj, home)
	mcpOK := getFileMCPState().Running
	bar := cardBarStyle.Render("┃ ")

	lines := []string{
		brandBadgeStyle.Render("✦ Muse") + subtleStyle.Render("  personal agent · 雲端個人代理"),
		bar + subtleStyle.Render("專案     ") + accentStyle.Render(projectDisplayName(proj)) + statusStyle.Render("（"+proj+"）"),
		bar + subtleStyle.Render("Session  ") + renderStatusDot(sessReady) + " " + statusStyle.Render(sessText),
		bar + subtleStyle.Render("MCP      ") + renderStatusDot(mcpOK) + " " + statusStyle.Render(fileMCPStatusText(true)),
		welcomeHCLine(hc),
		bar + subtleStyle.Render("協作     ") + statusStyle.Render("其他 agent 呼叫 Muse: hc send muse \"...\"（訊息會出現在這個 session，標示 （hc））"),
		bar + subtleStyle.Render("終端     ") + subtleStyle.Render(fmt.Sprintf("hc run --bg --name muse %s terminal", exe)),
	}
	if agentsLine != "" {
		lines = append(lines, bar+subtleStyle.Render("規範     ")+statusStyle.Render(agentsLine))
	}
	quickBar := "  " +
		renderKeyHint("/", "查看指令") + subtleStyle.Render(" · ") +
		renderKeyHint("@", "附加檔案") + subtleStyle.Render(" · ") +
		renderKeyHint("!", "本機指令") + subtleStyle.Render(" · ") +
		renderKeyHint("?", "快捷鍵") + subtleStyle.Render(" · ") +
		renderKeyHint("/help", "說明")
	return append(lines, quickBar, "")
}

// headerLines is the always-visible two-line status header.
// Line 1: ✦ Muse · 專案 <name> · Session <label> — the session label
// is budgeted first so it is never the part that gets chopped; the
// project name ellipsizes instead. Line 2: file MCP · hc · path,
// with the path middle-ellipsized to the remaining width.
func headerLines(sess session, sessReady bool, hc hcStatus, width int) []string {
	proj := currentProject()
	sessText := sess.label()
	if !sessReady {
		sessText = "連接中…"
	}
	if width <= 0 {
		width = 80
	}
	mcpOK := getFileMCPState().Running
	badge := brandBadgeStyle.Render("✦ Muse")
	sep := subtleStyle.Render(" · ")
	sessSeg := sep + renderStatusDot(sessReady) + " " + statusStyle.Render("Session: "+sessText)

	// Line 2: semantic status dots + shortened path.
	mcpText := fileMCPStatusText(false)
	hcText := hc.text(false)
	prefix := "  " + renderStatusDot(mcpOK) + " " + statusStyle.Render(mcpText) +
		sep + renderStatusDot(hc.Found) + " " + statusStyle.Render(hcText) + sep
	line2 := prefix + subtleStyle.Render(
		shortenPath(proj, max(width-lipgloss.Width(prefix), 8)))

	// Line 1: budget project name after badge + session segment.
	projPrefix := sep + statusStyle.Render("專案: ")
	projBudget := width - lipgloss.Width(badge) - lipgloss.Width(projPrefix) - lipgloss.Width(sessSeg)
	projName := projectDisplayName(proj)
	if projBudget < 4 {
		// Very narrow: keep Muse badge + session, drop the project name.
		line1 := badge + sessSeg
		return []string{truncateLine(line1, width), truncateLine(line2, width)}
	}
	if lipgloss.Width(projName) > projBudget {
		projName = truncateLine(projName, projBudget)
	}
	line1 := badge + projPrefix + accentStyle.Render(projName) + sessSeg

	// On wide terminals, right-align a compact theme/live indicator.
	rightPill := subtleStyle.Render("theme:" + currentThemeName)
	if rem := width - lipgloss.Width(line1) - lipgloss.Width(rightPill); rem >= 3 {
		line1 += strings.Repeat(" ", rem) + rightPill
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

// shortcutLines is the ? overlay content.
func shortcutLines() []string {
	return []string{
		brandBadgeStyle.Render("✦ 快捷鍵指南") + subtleStyle.Render("  ↑↓/PgUp/PgDn 捲動 · Esc 或 ? 關閉"),
		"",
		sectionHeadStyle.Render("▸ 輸入與編輯"),
		shortcutRow("Enter", "送出訊息 / 補完選取項（回覆中送出 = 排入佇列）"),
		shortcutRow("Ctrl+J", "多行輸入換行（Alt+Enter 亦可；Enter 送出整段）"),
		shortcutRow("Ctrl+R", "搜尋輸入歷史（打字篩選，↑↓/Ctrl+R 找，PgUp/PgDn 跳，Enter 選取）"),
		shortcutRow("Ctrl+G", "用外部編輯器（$EDITOR）編輯草稿"),
		shortcutRow("!", "本機指令模式：提示符號變 !，Enter 在專案目錄執行（Esc 或刪掉 ! 離開）"),
		"",
		sectionHeadStyle.Render("▸ 選單與工作區"),
		shortcutRow("/", "指令選單（↑↓ 選擇，→ 進子選單，Tab 填入，Enter 確認，Esc 返回/關閉）"),
		shortcutRow("Ctrl+P", "指令面板"),
		shortcutRow("子選單", "/project /session /theme /skills /agents /bell /attach（打字篩選，←/Esc 回上層）"),
		shortcutRow("@", "附加檔案選單（模糊搜尋專案檔案）"),
		shortcutRow("?", "開關這個快捷鍵說明（輸入框空白時）"),
		"",
		sectionHeadStyle.Render("▸ 捲動與選取"),
		shortcutRow("↑ / ↓", "輸入歷史（選單開啟時改為選單導航）"),
		shortcutRow("滑鼠滾輪", "捲動對話（Shift+滾輪更快；選單開啟時滾輪選取）"),
		shortcutRow("PgUp / PgDn", "捲動對話"),
		shortcutRow("Home / End", "回到頂部 / 回到底部（輸入框空白或有新訊息時）"),
		shortcutRow("點卷軸", "跳到該位置；點輸入框聚焦；點 ↓ 新訊息回到底部"),
		shortcutRow("滑鼠拖曳", "選取文字（反白顯示，放開自動複製；點一下清除）"),
		shortcutRow("Ctrl+C", "複製選取文字（無選取時離開）"),
		shortcutRow("Ctrl+Shift+C", "複製選取文字"),
		shortcutRow("Shift+方向鍵", "擴大/縮小選取範圍"),
		shortcutRow("Shift+拖曳", "終端機原生選取（仍可用）"),
		"",
		sectionHeadStyle.Render("▸ 核准與中斷"),
		shortcutRow("Esc", "清除選取 · 關閉選單/說明 · 中斷回覆 · 清除輸入"),
		shortcutRow("F2", "重開核准選單"),
		shortcutRow("←/→/↑/↓/Tab", "核准選項移動，數字鍵直選（核准選單開啟時）"),
		"",
		sectionHeadStyle.Render("▸ 常用指令與進階功能"),
		statusStyle.Render("  指令: /help /project /session /status /attach /history /search /export /copy /theme /bell /agents /skills /skill /clear /restart /quit"),
		statusStyle.Render("  主題: /theme " + strings.Join(tuiThemeOrder, " | ")),
		statusStyle.Render("  自訂指令: <專案>/.muse/commands/<名稱>.md（$ARGUMENTS 代入參數）"),
		statusStyle.Render("  Session = agent 實例: 專案預設與 hc 共用 · /session new <名稱> 開 sub-agent · /session default 回專案 agent"),
		statusStyle.Render("  AGENTS.md: 專案 AGENTS.md/.agents/AGENTS.md/CLAUDE.md 常駐指令，/agents 查看、/agents reload 重新注入"),
		statusStyle.Render("  Agent Skills: /skills 列出 · /skill <名稱> [參數] 或 /<skill名稱> 呼叫（.muse/skills/<名稱>/SKILL.md）"),
		subtleStyle.Render("  按 Esc 或 ? 關閉"),
	}
}
