package tui

// Unified keyboard navigation for every TUI menu and submenu:
// the / command menu, @ file menu, Ctrl+P palette (same menu),
// second-level argument submenus (/project, /session, /theme,
// /skills, /skill, /agents, /bell, /attach), Ctrl+R history
// search, the ? shortcut overlay, and the approval picker.
//
// One convention everywhere, so muscle memory transfers:
//   ↑/↓ (and Ctrl+P/Ctrl+N in menus)  move, wrapping at the ends
//   PgUp/PgDn                          jump one visible page (clamped)
//   Home/End                           first / last item
//   Enter                              confirm / execute selection
//   Tab                                complete into the input (edit first)
//   →                                  enter a submenu / folder
//   ←, Shift+Tab, Esc                  back one level, then close
//   typing / Backspace                 filter the list live
// j/k are deliberately NOT navigation in filterable menus: they
// are filter text. The ? overlay (no filter) keeps j/k.

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/session"
)

// menuNav applies one navigation key to a selection index.
// page is the visible item count for PgUp/PgDn. Single steps wrap
// around; page jumps clamp at the ends. Returns the new index and
// whether the key was a navigation key.
func menuNav(idx, n int, key string, page int) (int, bool) {
	if n <= 0 {
		return 0, false
	}
	if page < 1 {
		page = 1
	}
	switch key {
	case "up", "ctrl+p":
		return (idx - 1 + n) % n, true
	case "down", "ctrl+n":
		return (idx + 1) % n, true
	case "pgup":
		return max(idx-page, 0), true
	case "pgdown":
		return min(idx+page, n-1), true
	case "home":
		return 0, true
	case "end":
		return n - 1, true
	}
	return idx, false
}

// menuContext carries the live data second-level submenus list.
type menuContext struct {
	projects    []config.Project
	currentProj string
	sessions    []session.Session
	currentSess string
	bellOn      bool
}

// submenuCommands are slash commands with a second-level menu:
// selecting one (Enter/Tab/→) opens its argument list instead of
// leaving the user to type the argument from memory.
var submenuCommands = map[string]bool{
	"project": true, "session": true, "theme": true, "lang": true,
	"skills": true, "skill": true, "agents": true,
	"bell": true, "attach": true,
}

func hasSubmenu(cmd string) bool { return submenuCommands[cmd] }

// detectArgMenu returns the second-level menu for input of the
// form "/<cmd> <query>", or a closed state when the command has
// no submenu, the argument is free text, or nothing matches.
func detectArgMenu(input string, cursor int, files []projectFile, skills []session.AgentSkill, ctx menuContext) completionState {
	runes := []rune(input)
	if len(runes) == 0 || runes[0] != '/' {
		return completionState{}
	}
	// First token = command; need a space after it and the cursor
	// in the argument area.
	end := 0
	for end < len(runes) && runes[end] != ' ' && runes[end] != '\t' {
		end++
	}
	if end >= len(runes) || cursor <= end {
		return completionState{}
	}
	cmd := strings.ToLower(string(runes[1:end]))
	if !hasSubmenu(cmd) {
		return completionState{}
	}
	query := strings.TrimSpace(string(runes[end:]))
	// Commands whose argument is a single token close the menu
	// once a second token starts (skill args, etc.). Project
	// paths, session titles, and attach paths may contain spaces.
	switch cmd {
	case "theme", "lang", "agents", "bell", "skills", "skill":
		if strings.Contains(query, " ") {
			return completionState{}
		}
	case "session":
		if strings.HasPrefix(strings.ToLower(query), "new ") ||
			(strings.EqualFold(query, "new") && strings.HasSuffix(input, " ")) {
			return completionState{} // typing the new name: free text
		}
	}

	var items []completionItem
	preselect := 0
	switch cmd {
	case "project":
		projects := ctx.projects
		foundCurrent := false
		for _, p := range projects {
			if p.Path == ctx.currentProj {
				foundCurrent = true
			}
		}
		if ctx.currentProj != "" && !foundCurrent {
			// Current project may not be registered yet; it must
			// still appear (marked current) instead of an empty menu.
			name := ctx.currentProj
			if i := len(name) - 1; i >= 0 {
				for i >= 0 && name[i] != '\\' && name[i] != '/' {
					i--
				}
				name = name[i+1:]
			}
			projects = append([]config.Project{{Name: name, Path: ctx.currentProj}}, projects...)
		}
		for i, p := range projects {
			desc := p.Path
			if p.Path == ctx.currentProj {
				desc += i18n.T("（目前）")
				preselect = i
			}
			items = append(items, completionItem{
				Label: p.Name, Desc: desc,
				Insert: "/project " + p.Path,
				Action: "/project " + p.Path,
			})
		}
	case "session":
		items = append(items,
			completionItem{Label: "list", Desc: i18n.T("列出所有 session"), Insert: "/session list", Action: "/session list"},
			completionItem{Label: "default", Desc: i18n.T("回專案 agent（與 hc 共用）"), Insert: "/session default", Action: "/session default"},
			completionItem{Label: "main", Desc: i18n.T("主對話"), Insert: "/session main", Action: "/session main"},
			completionItem{Label: "new …", Desc: i18n.T("開 sub-agent 實例（接著打名稱）"), Insert: "/session new "},
		)
		for _, s := range ctx.sessions {
			if s.Archived || s.ID == "" {
				continue
			}
			desc := s.ID
			if s.ID == ctx.currentSess {
				desc += i18n.T("（目前）")
			}
			items = append(items, completionItem{
				Label: s.Label(), Desc: desc,
				Insert: "/session " + s.ID,
				Action: "/session " + s.ID,
			})
		}
	case "theme":
		for i, name := range tuiThemeOrder {
			p := tuiThemes[name]
			desc := p.Desc
			if name == currentThemeName {
				desc += i18n.T("（目前）")
				preselect = i
			}
			items = append(items, completionItem{
				Label: name, Desc: desc,
				Insert: "/theme " + name, Action: "/theme " + name,
			})
		}
	case "lang":
		cur := i18n.CurrentLang()
		for i, code := range i18n.LangOrder {
			loc := i18n.Locales[code]
			desc := loc.Desc
			if code == cur {
				desc += i18n.T("lang.current")
				preselect = i
			}
			items = append(items, completionItem{
				Label: code, Desc: desc,
				Insert: "/lang " + code, Action: "/lang " + code,
			})
		}
	case "bell":
		for i, it := range []struct{ v, d string }{{"on", i18n.T("回覆完成鈴聲：開")}, {"off", i18n.T("回覆完成鈴聲：關")}} {
			desc := it.d
			if (it.v == "on") == ctx.bellOn {
				desc += i18n.T("（目前）")
				preselect = i
			}
			items = append(items, completionItem{
				Label: it.v, Desc: desc,
				Insert: "/bell " + it.v, Action: "/bell " + it.v,
			})
		}
	case "agents":
		items = append(items,
			completionItem{Label: i18n.T("查看"), Desc: i18n.T("顯示 AGENTS.md 常駐指令狀態"), Insert: "/agents view", Action: "/agents view"},
			completionItem{Label: "reload", Desc: i18n.T("下一則訊息重新注入常駐指令"), Insert: "/agents reload", Action: "/agents reload"},
		)
	case "skills", "skill":
		for _, sk := range skills {
			items = append(items, completionItem{
				Label: sk.Name, Desc: sk.Desc,
				Insert: "/" + cmd + " " + sk.Name,
				Action: "/skill " + sk.Name,
			})
		}
	case "attach":
		for _, f := range filterProjectFiles(files, query, 50) {
			desc := i18n.T("檔案")
			action := "/attach " + f.Path
			if f.Dir {
				desc = i18n.T("資料夾（→ 進入）")
				action = "" // Enter/Tab descends instead of executing
			}
			items = append(items, completionItem{
				Label: f.Path, Desc: desc,
				Insert: "/attach " + f.Path, Action: action,
			})
		}
		// Files are already filtered by query; skip generic filter.
		if len(items) == 0 {
			return completionState{}
		}
		return completionState{
			Open: true, Kind: compArg, Items: items,
			Start: 0, End: len(runes), Query: query,
			Title: "/" + cmd, Parent: cmd,
		}
	}

	items = filterMenuItems(items, query)
	if len(items) == 0 {
		return completionState{}
	}
	idx := 0
	if query == "" && preselect < len(items) {
		idx = preselect
	}
	return completionState{
		Open: true, Kind: compArg, Items: items, Idx: idx,
		Start: 0, End: len(runes), Query: query,
		Title: "/" + cmd, Parent: cmd,
	}
}

// filterMenuItems keeps items whose label/desc/insert contains or
// fuzzy-matches the query (case-insensitive), order preserved.
func filterMenuItems(items []completionItem, query string) []completionItem {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return items
	}
	var out []completionItem
	for _, it := range items {
		hay := strings.ToLower(it.Label + " " + it.Desc + " " + it.Insert)
		if strings.Contains(hay, q) || fuzzyMatch(q, strings.ToLower(it.Label)) {
			out = append(out, it)
		}
	}
	return out
}

// menuHint is the one-line keyboard help under a menu, shortened
// on narrow terminals so it never wraps the frame.
func menuHint(st completionState, width int) string {
	pos := fmt.Sprintf(i18n.T("（%d/%d）"), st.Idx+1, len(st.Items))
	if len(st.Items) == 0 {
		pos = ""
	}
	if width > 0 && width < 56 {
		return i18n.T("  ↑↓ 選擇 · Enter 確認 · Esc 返回") + pos
	}
	switch st.Kind {
	case compArg:
		return "  " + st.Title + i18n.T(" 子選單 · ↑↓ 選擇 · Enter 確認 · Tab 填入 · ←/Esc 返回 · PgUp/PgDn 跳頁") + pos
	case compFile:
		return i18n.T("  ↑↓ 選擇 · Enter/Tab 補完 · → 進資料夾 · ← 上一層 · Esc 關閉 · PgUp/PgDn 跳頁") + pos
	default:
		return i18n.T("  ↑↓ 選擇 · Enter/Tab 補完 · → 子選單 · Esc 關閉 · PgUp/PgDn 跳頁") + pos
	}
}

// --- Ctrl+R history-search navigation ---

// historyMatches lists indices of history entries matching query,
// oldest first.
func historyMatches(history []string, query string) []int {
	q := strings.ToLower(query)
	var out []int
	for i, h := range history {
		if q == "" || strings.Contains(strings.ToLower(h), q) {
			out = append(out, i)
		}
	}
	return out
}

// historyStep moves the Ctrl+R match by delta matches (negative =
// older), clamped at both ends. from is a history index, -1 when
// nothing matches yet.
func historyStep(history []string, query string, from, delta int) int {
	matches := historyMatches(history, query)
	if len(matches) == 0 {
		return -1
	}
	pos := len(matches) - 1 // default: newest
	for i, idx := range matches {
		if idx == from {
			pos = i
			break
		}
		if idx > from && from >= 0 {
			pos = i - 1
			break
		}
	}
	pos += delta
	if pos < 0 {
		pos = 0
	}
	if pos > len(matches)-1 {
		pos = len(matches) - 1
	}
	return matches[pos]
}

// backToParentMenu returns from a second-level submenu to the
// slash command menu, with the parent command selected. Esc/←/
// Shift+Tab in a submenu land here instead of closing everything.
func (m *tuiModel) backToParentMenu() tea.Cmd {
	parent := m.comp.Parent
	if parent == "" {
		_, lineText, _, _ := m.composer.CurrentLineCompletionCtx()
		m.compDismissed = lineText
		m.comp = completionState{}
		m.layout()
		return nil
	}
	m.composer.SetValue("/" + parent)
	cmd := m.refreshCompletion()
	for i, it := range m.comp.Items {
		if strings.HasPrefix(it.Insert, "/"+parent) {
			m.comp.Idx = i
			break
		}
	}
	return cmd
}

// activateSelectedCompletion is Enter/click semantics: submenu
// items with an Action execute it; everything else completes
// into the input (and may open the next level).
func (m *tuiModel) activateSelectedCompletion() tea.Cmd {
	if !m.comp.Open || len(m.comp.Items) == 0 {
		return nil
	}
	item := m.comp.Items[m.comp.Idx]
	if m.comp.Kind == compArg && item.Action != "" {
		m.composer.Reset()
		m.comp = completionState{}
		m.compDismissed = ""
		m.layout()
		m.history = append(m.history, item.Action)
		m.histIdx = len(m.history)
		return m.slash(item.Action)
	}
	m.applySelectedCompletion()
	return m.refreshCompletion()
}
