package tui

// TUI slash-command dispatch (/help, /project, /session, /diff, /skills,
// /agents, /theme, /bell, /restart, custom commands, and Agent Skills).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"muse/docs"
	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

func (m *tuiModel) slash(text string) tea.Cmd {
	m.resetScrollToBottom()
	parts := strings.Fields(text)
	switch parts[0] {
	case "/help":
		m.slashHelp()
	case "/playbook":
		m.slashPlaybook(parts)
	case "/project":
		if len(parts) < 2 {
			// Switching is a menu, not chat text.
			return m.openArgMenu("/project ", i18n.T("沒有專案可切換（/project <路徑> 加入）"))
		}
		path, err := config.SetProject(strings.Join(parts[1:], " "))
		if err != nil {
			m.setNotice(i18n.T("切換專案失敗: ") + err.Error())
		} else {
			m.files, m.filesRoot = nil, ""
			m.setNotice(i18n.T("已切換專案: ") + path + i18n.T("（file MCP 根目錄已跟隨）"))
			m.refresh()
			return tea.Batch(initSessionCmd(m.sender), hcStatusCmd())
		}
	case "/session":
		return m.sessionSlash(parts)
	case "/clear":
		m.clearSelection()
		m.pendingPartial = nil
		m.lines = welcomeLinesForWidth(m.sess, m.sessReady, m.hc, max(m.view.Width(), 40))
		m.setNotice(i18n.T("已清除畫面"))
	case "/status":
		projects, current := config.ListProjects()
		m.openPanel(i18n.T("/status 狀態"), []string{
			fmt.Sprintf(i18n.T("專案: %s（%s，共 %d 個）"), projectDisplayName(current), current, len(projects)),
			"Session: " + m.sess.Label(),
			mcp.FileMCPStatusText(true),
			"Herdr/" + m.hc.Text(true),
			fmt.Sprintf(i18n.T("待核准: %d · 其他 agent: hc send muse \"...\""), len(m.pending)),
		}, nil, 0)
	case "/attach":
		arg := strings.TrimSpace(strings.TrimPrefix(text, "/attach"))
		if arg == "" {
			return m.openArgMenu("/attach ", i18n.T("專案裡沒有可附加的檔案"))
		}
		if strings.EqualFold(arg, "clear") {
			m.pendingAttachments = nil
			m.setNotice(i18n.T("已清除待上傳附件"))
			break
		}
		resolved, _, err := session.ValidateAttachmentPath(arg, config.CurrentProject())
		if err != nil {
			m.setNotice(i18n.T("無法附加: ") + err.Error())
			break
		}
		dup := false
		for _, existing := range m.pendingAttachments {
			if strings.EqualFold(existing, resolved) {
				dup = true
				break
			}
		}
		if !dup {
			m.pendingAttachments = append(m.pendingAttachments, resolved)
		}
		m.setNotice(attachInfo(resolved) + i18n.T("（將於下一則訊息上傳；/attach clear 清除）"))
	case "/history":
		if len(m.history) == 0 {
			m.setNotice(i18n.T("還沒有輸入歷史"))
			break
		}
		items := make([]panelItem, len(m.history))
		for i, h := range m.history {
			items[i] = panelItem{Label: session.FirstLine(h), Insert: h}
		}
		m.openPanel(i18n.T("/history 輸入歷史（Enter 填入）"), nil, items, len(items)-1)
	case "/search":
		m.slashSearch(parts)
	case "/export":
		arg := strings.TrimSpace(strings.TrimPrefix(text, "/export"))
		path, err := exportTranscript(m.lines, config.CurrentProject(), m.sess.Label(), arg)
		if err != nil {
			m.setNotice(i18n.T("匯出失敗: ") + err.Error())
		} else {
			m.setNotice(i18n.T("已匯出對話: ") + path)
		}
	case "/copy":
		if m.lastReply == "" {
			m.setNotice(i18n.T("還沒有可複製的回覆"))
		} else if err := clipboardWrite(session.SanitizeDisplayText(m.lastReply)); err != nil {
			m.setNotice(i18n.T("複製失敗: ") + err.Error())
		} else {
			m.setNotice(i18n.T("已複製上一則回覆到剪貼簿"))
		}
	case "/theme":
		if len(parts) < 2 {
			return m.openArgMenu("/theme ", i18n.T("主題選單無法開啟"))
		}
		if applyTheme(parts[1]) {
			m.setNotice(i18n.T("主題: ") + parts[1] + i18n.T("（已套用）"))
		} else {
			m.setNotice(themeUsageText())
		}
	case "/lang":
		if len(parts) < 2 {
			return m.openArgMenu("/lang ", i18n.UsageText())
		}
		if i18n.ApplyLang(parts[1]) {
			config.SaveLangConfig(i18n.CurrentLang())
			m.setNotice(i18n.Tf("lang.applied", i18n.CurrentLang()))
			m.refresh()
		} else {
			m.setNotice(i18n.UsageText())
		}
	case "/sidebar":
		m.toggleSidebar()
	case "/jobs":
		m.slashJobs(parts)
	case "/approvals":
		return m.slashApprovals(parts)
	case "/diff":
		m.slashDiff(parts)
	case "/bell":
		if len(parts) < 2 {
			return m.openArgMenu("/bell ", i18n.T("鈴聲選單無法開啟"))
		}
		switch parts[1] {
		case "on":
			m.bellOnReply = true
		case "off":
			m.bellOnReply = false
		default:
			m.setNotice(i18n.T("用法: /bell [on|off]"))
			m.refresh()
			return nil
		}
		state := i18n.T("關")
		if m.bellOnReply {
			state = i18n.T("開")
		}
		m.setNotice(i18n.T("回覆完成鈴聲: ") + state)
	case "/agents":
		return m.slashAgents(parts)
	case "/skills":
		return m.slashSkills(parts)
	case "/skill":
		m.reloadSkills()
		if len(parts) < 2 {
			return m.openArgMenu("/skill ", i18n.T("沒有找到 Agent Skills"))
		}
		sk, ok := session.FindSkill(m.skills, parts[1])
		if !ok {
			m.setNotice(i18n.T("找不到 skill: ") + parts[1] + i18n.T("（/skills 看清單）"))
			break
		}
		return m.invokeSkill(sk, strings.Join(parts[2:], " "))
	case "/restart":
		parts := strings.Split(m.expandedDraft(), "\n")
		st := config.RestartState{
			Input:        config.RestartDraftInput(parts[len(parts)-1]),
			MultiLines:   parts[:len(parts)-1],
			Project:      config.CurrentProject(),
			SessionID:    m.sess.ID,
			SessionTitle: m.sess.Title,
			HasSession:   m.sessReady,
		}
		_ = config.SaveRestartState(config.EnsureMuseHomeDir(), st)
		m.restartRequested = true
		return tea.Quit
	case "/shutdown":
		m.shutdownRequested = true
		return tea.Quit
	case "/quit", "/exit":
		return tea.Quit
	default:
		if cmd, handled := m.slashDynamic(text, parts); handled {
			return cmd
		}
		m.setNotice(i18n.T("未知指令: ") + parts[0] + i18n.T("（/help 看說明）"))
	}
	m.refresh()
	return nil
}

func (m *tuiModel) slashHelp() {
	lines := []string{
		i18n.T("指令（輸入 / 開選單，↑↓ 選擇，Tab 填入，Enter 確認）:"),
		subtleStyle.Render(i18n.T("完整操作手冊：/playbook（精簡版 /playbook agent） · CLI：muse playbook [--agent|--path]")),
		"",
	}
	for _, c := range allSlashCommands(m.skills) {
		label := "/" + c.Name
		if c.Args != "" {
			label += " " + i18n.T(c.Args)
		}
		lines = append(lines, "  "+label+"  —  "+i18n.Desc(c.Desc))
	}
	lines = append(lines, "")
	lines = append(lines, shortcutLines()...)
	m.openPanel(i18n.T("/help 指令與快捷鍵"), lines, nil, 0)
}

func (m *tuiModel) slashPlaybook(parts []string) {
	isAgent := len(parts) >= 2 && strings.EqualFold(parts[1], "agent")
	title := i18n.T("/playbook 操作手冊（內嵌，CLI: muse playbook）")
	content := docs.PlaybookMD
	if isAgent {
		title = i18n.T("/playbook Agent 精簡參考（CLI: muse playbook --agent）")
		content = docs.PlaybookAgentMD
	}
	exeDir := filepath.Dir(mcp.CurrentExePath())
	docName := "playbook.md"
	if isAgent {
		docName = "playbook-agent.md"
	}
	header := i18n.T("來源: 內嵌於執行檔（muse playbook）")
	for _, c := range []string{filepath.Join(exeDir, "docs", docName), filepath.Join(exeDir, docName)} {
		if _, err := os.Stat(c); err == nil {
			header = i18n.Tf("隨附檔案: %s（同時內嵌於執行檔）", c)
			break
		}
	}
	lines := append([]string{subtleStyle.Render(header), ""}, strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")...)
	m.openPanel(title, lines, nil, 0)
}

func (m *tuiModel) slashSearch(parts []string) {
	if len(parts) < 2 {
		m.composer.SetValue("/search ")
		m.layout()
		m.setNotice(i18n.T("輸入關鍵字後 Enter 搜尋目前畫面"))
		return
	}
	kw := strings.Join(parts[1:], " ")
	var items []panelItem
	for _, l := range m.lines {
		clean := session.SanitizeDisplayText(stripANSI(l))
		if strings.Contains(clean, kw) {
			items = append(items, panelItem{Label: clean})
		}
	}
	if len(items) == 0 {
		m.setNotice(i18n.T("找不到: ") + session.SanitizeDisplayText(kw))
	} else {
		m.openPanel("/search "+session.SanitizeDisplayText(kw), nil, items, 0)
	}
}

func (m *tuiModel) slashDiff(parts []string) {
	arg := ""
	if len(parts) >= 2 {
		arg = strings.ToLower(parts[1])
	}
	switch arg {
	case "expand", "on":
		m.diffExpanded = true
		m.setNotice(i18n.T("Diff 顯示: 自動展開（新修改生效）"))
	case "collapse", "off":
		m.diffExpanded = false
		m.setNotice(i18n.T("Diff 顯示: 預設摺疊（用 /diff 檢視細節）"))
	case "":
		if len(m.recentDiffs) == 0 {
			m.setNotice(i18n.T("還沒有檔案修改紀錄"))
		} else {
			m.openPanel(i18n.T("/diff 近期修改"), m.diffPanelLines(), nil, 0)
		}
	default:
		m.setNotice(i18n.T("用法: /diff [expand|collapse]"))
	}
}

func (m *tuiModel) diffPanelLines() []string {
	var panelLines []string
	for i := len(m.recentDiffs) - 1; i >= 0; i-- {
		d := m.recentDiffs[i]
		add, del := mcp.DiffStats(d.Lines)
		header := toolStyle.Render("⚙ " + session.SanitizeDisplayText(d.Path))
		if add > 0 || del > 0 {
			header += "  " + successStyle.Render(fmt.Sprintf("+%d", add)) + " " + errorStyle.Render(fmt.Sprintf("-%d", del))
		}
		if !d.At.IsZero() {
			header += subtleStyle.Render("  " + d.At.Local().Format("15:04:05"))
		}
		panelLines = append(panelLines, header)
		panelLines = append(panelLines, formatDiffBodyLines(d)...)
		panelLines = append(panelLines, "")
	}
	return panelLines
}

func (m *tuiModel) slashAgents(parts []string) tea.Cmd {
	home, _ := os.UserHomeDir()
	switch {
	case len(parts) > 1 && parts[1] == "reload":
		session.ClearAgentsInjected(m.sess.ID)
		m.setNotice(i18n.T("AGENTS.md 將在下一則訊息重新注入"))
	case len(parts) > 1 && parts[1] == "view":
		m.openPanel(i18n.T("/agents 常駐指令"), session.AgentsStatusLines(config.CurrentProject(), home), nil, 0)
	case len(parts) > 1:
		m.setNotice(i18n.T("用法: /agents [view|reload]"))
	default:
		return m.openArgMenu("/agents ", i18n.T("常駐指令選單無法開啟"))
	}
	m.refresh()
	return nil
}

func (m *tuiModel) slashSkills(parts []string) tea.Cmd {
	m.reloadSkills()
	if len(parts) > 1 {
		if sk, ok := session.FindSkill(m.skills, parts[1]); ok {
			return m.invokeSkill(sk, strings.Join(parts[2:], " "))
		}
		m.setNotice(i18n.T("找不到 skill: ") + parts[1] + i18n.T("（/skills 看清單）"))
		m.refresh()
		return nil
	}
	if len(m.skills) == 0 {
		home, _ := os.UserHomeDir()
		lines := []string{i18n.T("沒有找到 Agent Skills。放置位置（任一即可）:"), ""}
		for _, r := range session.SkillRoots(config.CurrentProject(), home) {
			lines = append(lines, "  "+filepath.Join(r.Dir, i18n.T("<名稱>"), "SKILL.md"))
		}
		m.openPanel("/skills Agent Skills", lines, nil, 0)
		m.refresh()
		return nil
	}
	return m.openArgMenu("/skills ", i18n.T("沒有找到 Agent Skills"))
}

func (m *tuiModel) slashDynamic(text string, parts []string) (tea.Cmd, bool) {
	// /<skill-name> [args] for non-conflicting skills.
	m.ensureSkills()
	name := strings.TrimPrefix(parts[0], "/")
	if sk, ok := session.FindSkill(m.skills, name); ok && !builtinSlashNames()[sk.Name] {
		return m.invokeSkill(sk, strings.Join(parts[1:], " ")), true
	}
	for _, cc := range loadCustomCommands(config.CurrentProject()) {
		if strings.EqualFold(cc.Name, name) {
			args := strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
			expanded := expandCustomCommand(cc, args)
			if m.busy {
				m.expireActiveOptions()
				m.queue = append(m.queue, expanded)
				m.setNotice(i18n.T("已排入佇列（/") + cc.Name + i18n.T("）"))
				m.refresh()
				return nil, true
			}
			return m.submitText(expanded), true
		}
	}
	return nil, false
}

// sessionSlash handles /session list|new <name>|<name|id>|default|main.
//
// Session model: a session is an agent instance, not a channel. The
// project's default instance is shared by this TUI and the hc
// terminal (agent messages appear here live, labelled （hc）).
// /session new <name> spawns a sub-agent instance with its own
// context; /session <name> switches this view to that instance;
// /session default returns to the project agent. Switching the view
// never rebinds the project default, so the hc terminal keeps
// talking to the project agent. Gateway calls run as tea.Cmd so the
// UI never blocks.
func (m *tuiModel) sessionSlash(parts []string) tea.Cmd {
	sender := m.sender
	if len(parts) < 2 || parts[1] == "list" {
		return func() tea.Msg {
			list, err := sender.ListSessions()
			return sessionMsg{action: "list", list: list, err: err}
		}
	}
	if parts[1] == "new" {
		name := strings.Join(parts[2:], " ")
		if name == "" {
			m.composer.SetValue("/session new ")
			m.layout()
			m.setNotice(i18n.T("輸入 sub-agent 名稱後 Enter 建立"))
			m.refresh()
			return nil
		}
		return func() tea.Msg {
			sess, err := sender.StartSession(name)
			if err != nil {
				return sessionMsg{action: "switch", err: err}
			}
			sender.RegisterSessionBinding(sess, nil)
			return sessionMsg{action: "switch", current: sess}
		}
	}
	if parts[1] == "default" || parts[1] == "project" {
		return initSessionCmd(sender)
	}
	arg := strings.Join(parts[1:], " ")
	return func() tea.Msg {
		sess, err := sender.ResolveSession(arg, false)
		if err != nil {
			return sessionMsg{action: "switch", err: err}
		}
		msgs, err := sender.HistoryMessages(sess.ID, 60)
		return sessionMsg{action: "switch", current: sess, history: msgs, err: err}
	}
}
