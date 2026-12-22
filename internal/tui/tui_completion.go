package tui

// Slash command registry, fuzzy search, bounded project file scanning,
// and /command / @file completion state computation (pure helpers,
// unit-testable without a TTY).

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/session"
)

// --- slash commands (single source for menu + /help) ---

type slashCommand struct {
	Name     string // without leading /
	Desc     string
	Args     string // argument hint, "" if none
	Category string // compact category badge for floating menu
}

var slashCommands = []slashCommand{
	{"help", "顯示指令與快捷鍵說明", "", "system"},
	{"project", "列出或切換專案（工作範圍）", "[路徑|名稱]", "project"},
	{"session", "agent 實例：列出/切換檢視/new 開 sub-agent/default 回專案 agent", "[list|new 名稱|名稱|default|main]", "chat"},
	{"status", "顯示專案、session、file MCP、hc 狀態", "", "system"},
	{"attach", "附加檔案（路徑隨訊息送出）", "<路徑>", "chat"},
	{"history", "顯示輸入歷史", "", "chat"},
	{"search", "搜尋目前畫面內容", "<關鍵字>", "chat"},
	{"export", "匯出對話為 Markdown 檔", "[路徑]", "chat"},
	{"copy", "複製上一則回覆到剪貼簿", "", "chat"},
	{"theme", "切換主題配色", "[dark|light|catppuccin|nord|emerald]", "ui"},
	{"lang", "切換介面語言 / Switch UI language", "[zh-TW|en]", "ui"},
	{"sidebar", "開關右側即時狀態欄（寬螢幕 >= 116 欄）", "", "ui"},
	{"jobs", "背景長時間任務清單（Enter 看執行 log）", "[job-id]", "tools"},
	{"approvals", "本機授權閘門狀態與控制（status/lock/unlock/pause/revoke）", "[status|lock|unlock|pause|revoke]", "tools"},
	{"diff", "檢視近期檔案修改 diff（預設摺疊，expand/collapse 切換）", "[expand|collapse]", "tools"},
	{"bell", "回覆完成鈴聲開關", "[on|off]", "ui"},
	{"agents", "顯示 AGENTS.md 常駐指令（reload 重新注入）", "[reload]", "project"},
	{"skills", "列出 Agent Skills（選單選了直接呼叫）", "[名稱]", "skill"},
	{"skill", "呼叫 Agent Skill", "<名稱> [參數]", "skill"},
	{"clear", "清除畫面", "", "chat"},
	{"restart", "就地重啟 TUI（套用新版並保留草稿）", "", "system"},
	{"quit", "離開 Muse", "", "system"},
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
func allSlashCommands(skills []session.AgentSkill) []slashCommand {
	cmds := append([]slashCommand(nil), slashCommands...)
	skillNames := map[string]bool{}
	for _, sk := range skills {
		skillNames[sk.Name] = true
	}
	for _, cc := range loadCustomCommands(config.CurrentProject()) {
		if skillNames[strings.ToLower(cc.Name)] {
			continue // skill wins the /<name> slot
		}
		args := ""
		if cc.HasArgs {
			args = i18n.T("[參數]")
		}
		cmds = append(cmds, slashCommand{Name: cc.Name, Desc: cc.Desc, Args: args, Category: "custom"})
	}
	for _, sc := range skillSlashCommands(skills) {
		if sc.Category == "" {
			sc.Category = "skill"
		}
		cmds = append(cmds, sc)
	}
	return cmds
}

// filterSlashCommands ranks prefix matches first, then substring,
// then fuzzy subsequence. Empty query lists everything.
func filterSlashCommands(query string) []slashCommand {
	return filterSlashCommandsWithSkills(query, nil)
}

func filterSlashCommandsWithSkills(query string, skills []session.AgentSkill) []slashCommand {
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
	Label    string // shown in menu
	Category string // optional category badge
	Desc     string
	Insert   string // replaces the token range (Tab: fill in to edit)
	Action   string // submenu only: Enter executes this slash text;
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

func detectCompletionWithSkills(input string, cursor int, files []projectFile, skills []session.AgentSkill) completionState {
	return detectCompletionCtx(input, cursor, files, skills, menuContext{})
}

func detectCompletionCtx(input string, cursor int, files []projectFile, skills []session.AgentSkill, ctx menuContext) completionState {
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
					label += " " + i18n.T(c.Args)
				}
				items[i] = completionItem{Label: label, Category: c.Category, Desc: c.Desc, Insert: c.insertText()}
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
			desc := i18n.T("檔案")
			if f.Dir {
				desc = i18n.T("資料夾")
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
