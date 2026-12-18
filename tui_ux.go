package main

// TUI UX helpers modeled on mainstream code-agent CLIs (Claude Code,
// Codex, OpenCode): always-visible project/session/file-MCP/hc
// status, a welcome block, rotating placeholder hints, slash-command
// and @file completion menus, and a ? shortcut overlay. Pure helpers
// live here so filtering/state logic is unit-testable without a TTY.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// --- slash commands (single source for menu + /help) ---

type slashCommand struct {
	Name string // without leading /
	Desc string
	Args string // argument hint, "" if none
}

var slashCommands = []slashCommand{
	{"help", "顯示指令與快捷鍵說明", ""},
	{"project", "列出或切換專案（工作範圍）", "[路徑|名稱]"},
	{"session", "agent 實例：列出/切換檢視/new 開 sub-agent/default 回專案 agent", "[list|new 名稱|名稱|default|main]"},
	{"status", "顯示專案、session、file MCP、hc 狀態", ""},
	{"attach", "附加檔案（路徑隨訊息送出）", "<路徑>"},
	{"history", "顯示輸入歷史", ""},
	{"search", "搜尋目前畫面內容", "<關鍵字>"},
	{"export", "匯出對話為 Markdown 檔", "[路徑]"},
	{"copy", "複製上一則回覆到剪貼簿", ""},
	{"theme", "切換深色/淺色主題", "[dark|light]"},
	{"diff", "檢視近期檔案修改 diff（預設摺疊，expand/collapse 切換）", "[expand|collapse]"},
	{"bell", "回覆完成鈴聲開關", "[on|off]"},
	{"agents", "顯示 AGENTS.md 常駐指令（reload 重新注入）", "[reload]"},
	{"skills", "列出 Agent Skills（選單選了直接呼叫）", "[名稱]"},
	{"skill", "呼叫 Agent Skill", "<名稱> [參數]"},
	{"clear", "清除畫面", ""},
	{"restart", "就地重啟 TUI（套用新版並保留草稿）", ""},
	{"quit", "離開 Muse", ""},
}

func (c slashCommand) insertText() string {
	if c.Args != "" {
		return "/" + c.Name + " "
	}
	return "/" + c.Name
}

// allSlashCommands lists built-ins plus custom commands
// (.muse/commands/*.md) and, when skills are given, discovered
// Agent Skills as /<skill-name> (see skills.go).
func allSlashCommands(skills []agentSkill) []slashCommand {
	cmds := append([]slashCommand(nil), slashCommands...)
	skillNames := map[string]bool{}
	for _, sk := range skills {
		skillNames[sk.Name] = true
	}
	for _, cc := range loadCustomCommands(currentProject()) {
		if skillNames[strings.ToLower(cc.Name)] {
			continue // skill wins the /<name> slot
		}
		args := ""
		if cc.HasArgs {
			args = "[參數]"
		}
		cmds = append(cmds, slashCommand{Name: cc.Name, Desc: cc.Desc, Args: args})
	}
	cmds = append(cmds, skillSlashCommands(skills)...)
	return cmds
}

// filterSlashCommands ranks prefix matches first, then substring,
// then fuzzy subsequence. Empty query lists everything.
func filterSlashCommands(query string) []slashCommand {
	return filterSlashCommandsWithSkills(query, nil)
}

func filterSlashCommandsWithSkills(query string, skills []agentSkill) []slashCommand {
	all := allSlashCommands(skills)
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return all
	}
	type scored struct {
		cmd   slashCommand
		score int
	}
	var out []scored
	for _, c := range all {
		name := strings.ToLower(c.Name)
		switch {
		case strings.HasPrefix(name, q):
			out = append(out, scored{c, 0})
		case strings.Contains(name, q):
			out = append(out, scored{c, 1})
		case fuzzyMatch(q, name):
			out = append(out, scored{c, 2})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score < out[j].score })
	cmds := make([]slashCommand, len(out))
	for i, s := range out {
		cmds[i] = s.cmd
	}
	return cmds
}

// fuzzyMatch reports whether every rune of query appears in target
// in order (case-insensitive).
func fuzzyMatch(query, target string) bool {
	q := []rune(strings.ToLower(query))
	if len(q) == 0 {
		return true
	}
	i := 0
	for _, r := range strings.ToLower(target) {
		if r == q[i] {
			i++
			if i == len(q) {
				return true
			}
		}
	}
	return false
}

// fuzzyScore ranks a path against a query: lower is better.
// Basename prefix beats path prefix beats substring beats fuzzy.
func fuzzyScore(query, path string) (int, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return 4, true
	}
	p := strings.ToLower(filepath.ToSlash(path))
	base := p
	if i := strings.LastIndex(p, "/"); i >= 0 {
		base = p[i+1:]
	}
	switch {
	case strings.HasPrefix(base, q):
		return 0, true
	case strings.HasPrefix(p, q):
		return 1, true
	case strings.Contains(base, q):
		return 2, true
	case strings.Contains(p, q):
		return 3, true
	case fuzzyMatch(q, p):
		return 4, true
	}
	return 0, false
}

// --- @file completion ---

type projectFile struct {
	Path string // slash-separated, relative to project root
	Dir  bool
}

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true,
	".hg": true, ".svn": true, "__pycache__": true,
	"muse-go-profile": true, ".idea": true, ".vscode": true,
}

// listProjectFiles walks the project (bounded) for @ completion.
// Heavy directories are skipped; results are sorted dirs-first by
// path so the menu is stable.
func listProjectFiles(root string, limit int) []projectFile {
	if limit <= 0 {
		limit = 5000
	}
	var out []projectFile
	filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == root {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		depth := strings.Count(rel, string(filepath.Separator)) + 1
		if d.IsDir() {
			if skipDirs[d.Name()] || depth > 6 {
				return filepath.SkipDir
			}
			out = append(out, projectFile{Path: filepath.ToSlash(rel) + "/", Dir: true})
		} else {
			out = append(out, projectFile{Path: filepath.ToSlash(rel)})
		}
		if len(out) >= limit {
			return filepath.SkipAll
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// filterProjectFiles returns the best matches for a query, capped.
func filterProjectFiles(files []projectFile, query string, limit int) []projectFile {
	if limit <= 0 {
		limit = 50
	}
	type scored struct {
		f     projectFile
		score int
	}
	var out []scored
	for _, f := range files {
		if score, ok := fuzzyScore(query, f.Path); ok {
			out = append(out, scored{f, score})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score < out[j].score
		}
		if out[i].f.Dir != out[j].f.Dir {
			return out[i].f.Dir
		}
		return len(out[i].f.Path) < len(out[j].f.Path)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	files2 := make([]projectFile, len(out))
	for i, s := range out {
		files2[i] = s.f
	}
	return files2
}

// --- completion state ---

type completionKind int

const (
	compNone completionKind = iota
	compSlash
	compFile
	compArg // second-level argument submenu (tui_menu.go)
)

type completionItem struct {
	Label  string // shown in menu
	Desc   string
	Insert string // replaces the token range (Tab: fill in to edit)
	Action string // submenu only: Enter executes this slash text;
	// empty Action means Enter inserts instead (needs more input)
}

type completionState struct {
	Open   bool
	Kind   completionKind
	Items  []completionItem
	Idx    int
	Start  int // rune index of token start in input
	End    int // rune index of token end (cursor)
	Query  string
	Title  string // submenu title for the hint line, e.g. "/project"
	Parent string // submenu parent command name, for Esc/← back
}

// detectCompletion inspects the input around the cursor and returns
// the token being completed: a leading /command, or an @file token.
// files may be nil (still loading) for @.
func detectCompletion(input string, cursor int, files []projectFile) completionState {
	return detectCompletionWithSkills(input, cursor, files, nil)
}

func detectCompletionWithSkills(input string, cursor int, files []projectFile, skills []agentSkill) completionState {
	return detectCompletionCtx(input, cursor, files, skills, menuContext{})
}

func detectCompletionCtx(input string, cursor int, files []projectFile, skills []agentSkill, ctx menuContext) completionState {
	runes := []rune(input)
	if cursor < 0 || cursor > len(runes) {
		cursor = len(runes)
	}
	// Slash command: only as the first token, before any space.
	if len(runes) > 0 && runes[0] == '/' {
		end := 0
		for end < len(runes) && runes[end] != ' ' && runes[end] != '\t' {
			end++
		}
		if cursor <= end {
			query := string(runes[1:end])
			cmds := filterSlashCommandsWithSkills(query, skills)
			if len(cmds) == 0 {
				return completionState{}
			}
			items := make([]completionItem, len(cmds))
			for i, c := range cmds {
				label := "/" + c.Name
				if c.Args != "" {
					label += " " + c.Args
				}
				items[i] = completionItem{Label: label, Desc: c.Desc, Insert: c.insertText()}
			}
			return completionState{
				Open: true, Kind: compSlash, Items: items,
				Start: 0, End: end, Query: query,
			}
		}
	}
	// Second-level argument submenu: "/project ", "/theme d", …
	if st := detectArgMenu(input, cursor, files, skills, ctx); st.Open {
		return st
	}
	// @file token ending at the cursor.
	start := cursor
	for start > 0 && runes[start-1] != ' ' && runes[start-1] != '\t' && runes[start-1] != '\n' {
		start--
	}
	if start < cursor && runes[start] == '@' {
		query := string(runes[start+1 : cursor])
		// An email-like token (a@b) is not a file mention: the @
		// must start the token, which start guarantees.
		matches := filterProjectFiles(files, query, 50)
		items := make([]completionItem, len(matches))
		for i, f := range matches {
			desc := "檔案"
			if f.Dir {
				desc = "資料夾"
			}
			items[i] = completionItem{
				Label: "@" + f.Path, Desc: desc,
				Insert: "@" + f.Path,
			}
		}
		return completionState{
			Open: true, Kind: compFile, Items: items,
			Start: start, End: cursor, Query: query,
		}
	}
	return completionState{}
}

// applyCompletion replaces the token range with the item's insert
// text and returns the new input + cursor. File inserts get a
// trailing space unless they are a directory (keep completing).
func applyCompletion(input string, st completionState, item completionItem) (string, int) {
	runes := []rune(input)
	if st.Start < 0 || st.End > len(runes) || st.Start > st.End {
		return input, len(runes)
	}
	insert := item.Insert
	if st.Kind == compFile && strings.Contains(insert, " ") &&
		!strings.HasSuffix(insert, "/") {
		// Quote paths with spaces: @"my file.txt"
		insert = "@\"" + strings.TrimPrefix(insert, "@") + "\""
	}
	if st.Kind == compFile && !strings.HasSuffix(insert, "/") {
		insert += " "
	}
	out := string(runes[:st.Start]) + insert + string(runes[st.End:])
	return out, st.Start + len([]rune(insert))
}

// --- hc (Herdr) presence ---

type hcStatus struct {
	Checked   bool
	Available bool
	Found     bool // a muse terminal exists
	Name      string
	Address   string
	State     string
	Status    string
	Err       string
	Agents    []hcAgent // all terminals, for activity display
}

func (h hcStatus) text(detailed bool) string {
	switch {
	case !h.Checked:
		return "hc: 偵測中…"
	case !h.Available:
		if detailed {
			return "hc: 未安裝或不在 PATH（Herdr 整合不可用）"
		}
		return "hc: 未安裝"
	case h.Err != "":
		if detailed {
			return "hc: 偵測失敗（" + h.Err + "）"
		}
		return "hc: 偵測失敗"
	case h.Found:
		s := "hc: " + h.Name
		if h.Address != "" {
			s += "@" + h.Address
		}
		if h.State != "" {
			s += " " + h.State
		}
		if detailed {
			s += "（其他 agent: hc send muse \"...\"）"
		}
		return s
	default:
		if detailed {
			return "hc: 已安裝，未找到 muse terminal（hc run --bg --name muse <muse.exe 路徑> terminal）"
		}
		return "hc: 無 muse terminal"
	}
}

// parseHCList extracts the muse terminal from `hc ls` JSON.
func parseHCList(out []byte) (hcStatus, error) {
	st := hcStatus{Checked: true, Available: true}
	var root any
	if err := json.Unmarshal(out, &root); err != nil {
		return st, err
	}
	var terms []any
	switch v := root.(type) {
	case map[string]any:
		terms, _ = v["terminals"].([]any)
	case []any:
		terms = v
	}
	// Collect every terminal first: the muse search below may
	// return early on a live muse terminal.
	for _, item := range terms {
		if mm, ok := item.(map[string]any); ok {
			name := strField(mm, "name")
			if name == "" {
				name = strField(mm, "address")
			}
			status := strField(mm, "status")
			if status == "" {
				status = strField(mm, "state")
			}
			if name != "" {
				st.Agents = append(st.Agents, hcAgent{Name: name, Status: status})
			}
		}
	}
	var fallback *hcStatus
	for _, item := range terms {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strField(m, "name")
		agent := strField(m, "agent")
		argv := ""
		if raw, ok := m["argv"].([]any); ok {
			parts := make([]string, 0, len(raw))
			for _, a := range raw {
				if s, ok := a.(string); ok {
					parts = append(parts, s)
				}
			}
			argv = strings.Join(parts, " ")
		}
		isMuse := name == "muse" ||
			(strings.Contains(strings.ToLower(agent+argv), "muse") &&
				strings.Contains(strings.ToLower(agent+argv), "terminal"))
		if !isMuse {
			continue
		}
		cand := hcStatus{
			Checked: true, Available: true, Found: true, Agents: st.Agents,
			Name: name, Address: strField(m, "address"),
			State: strField(m, "state"), Status: strField(m, "status"),
		}
		if cand.Name == "" {
			cand.Name = "muse"
		}
		if cand.State == "live" {
			return cand, nil
		}
		if fallback == nil {
			c := cand
			fallback = &c
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	return st, nil
}

// detectHCStatus runs `hc ls` with a short timeout. Never blocks
// the UI: call it from a tea.Cmd.
func detectHCStatus() hcStatus {
	path, err := exec.LookPath("hc")
	if err != nil {
		return hcStatus{Checked: true, Available: false}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "ls")
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return hcStatus{Checked: true, Available: true, Err: err.Error()}
	}
	st, err := parseHCList(out)
	if err != nil {
		return hcStatus{Checked: true, Available: true, Err: "hc ls 輸出無法解析"}
	}
	return st
}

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
