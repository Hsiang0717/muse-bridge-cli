package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/session"
)

// builtinSlashNames is the set of built-in commands; a skill with
// the same name stays reachable via /skill <name> but does not get
// its own /<name> menu entry or invocation.
func builtinSlashNames() map[string]bool {
	names := map[string]bool{"exit": true}
	for _, c := range slashCommands {
		names[c.Name] = true
	}
	return names
}

// skillSlashCommands exposes non-conflicting skills as slash
// commands for the completion menu.
func skillSlashCommands(skills []session.AgentSkill) []slashCommand {
	builtin := builtinSlashNames()
	var out []slashCommand
	for _, sk := range skills {
		if builtin[sk.Name] {
			continue
		}
		desc := sk.Desc
		if desc == "" {
			desc = "Agent Skill"
		}
		out = append(out, slashCommand{
			Name: sk.Name, Desc: i18n.T("skill：") + desc, Args: i18n.T("[參數]"),
		})
	}
	return out
}

// ensureSkills (re)discovers skills when the project changed.
func (m *tuiModel) ensureSkills() {
	proj := config.CurrentProject()
	if m.skillsProject == proj && m.skillsLoaded {
		return
	}
	home, _ := os.UserHomeDir()
	m.skills = session.DiscoverSkills(proj, home)
	m.skillsProject = proj
	m.skillsLoaded = true
}

// reloadSkills forces rediscovery (new skill folders appear).
func (m *tuiModel) reloadSkills() {
	m.skillsLoaded = false
	m.ensureSkills()
}

// invokeSkill sends a skill invocation, queueing while busy.
func (m *tuiModel) invokeSkill(sk session.AgentSkill, args string) tea.Cmd {
	msg := session.BuildSkillMessage(sk, args)
	display := "/" + sk.Name
	if strings.TrimSpace(args) != "" {
		display += " " + strings.TrimSpace(args)
	}
	if m.busy {
		m.expireActiveOptions()
		m.queue = append(m.queue, msg)
		m.setNotice(fmt.Sprintf(i18n.T("已排入佇列 #%d：skill %s"), len(m.queue), display))
		m.refresh()
		return nil
	}
	return m.submitTextDisplay(display, msg)
}

// CmdSkills implements `muse skills [list]`.
func CmdSkills(args []string) int {
	if len(args) > 0 && args[0] != "list" {
		fmt.Fprintln(os.Stderr, "usage: muse skills [list]")
		return 2
	}
	home, _ := os.UserHomeDir()
	proj := config.CurrentProject()
	skills := session.DiscoverSkills(proj, home)
	fmt.Println(i18n.T("專案:"), proj)
	if len(skills) == 0 {
		fmt.Println(i18n.T("沒有找到 Agent Skills。放置位置（任一即可）:"))
		for _, r := range session.SkillRoots(proj, home) {
			fmt.Println(" ", filepath.Join(r.Dir, i18n.T("<名稱>"), "SKILL.md"))
		}
		return 0
	}
	builtin := builtinSlashNames()
	for _, sk := range skills {
		invoke := "/" + sk.Name
		if builtin[sk.Name] {
			invoke = "/skill " + sk.Name + i18n.T("（與內建指令同名）")
		}
		fmt.Printf(i18n.T("%s\t%s\n  呼叫: %s [參數] · 來源: %s\n  %s\n"),
			sk.Name, sk.Desc, invoke, sk.Source, sk.Path)
	}
	return 0
}
