package main

// Agent Skills support (Claude Code / OpenCode / Codex compatible
// subset). A skill is a folder containing SKILL.md: YAML frontmatter
// (name, description) plus a Markdown body of instructions.
//
// Discovery, highest priority first (same name: first wins):
//
//	<project>/.muse/skills/*/SKILL.md
//	<project>/.claude/skills/*/SKILL.md   (compat)
//	<project>/.agents/skills/*/SKILL.md   (compat)
//	~/.muse/skills/*/SKILL.md
//	~/.claude/skills/*/SKILL.md           (compat)
//	~/.agents/skills/*/SKILL.md           (compat)
//
// Invoking a skill (/skill <name> [args] or /<name> [args]) sends the
// skill body to Muse as a clearly delimited context block with the
// user's arguments appended ($ARGUMENTS in the body is substituted,
// Claude Code style). Terminal (hc) mode is unchanged: skills are a
// TUI/CLI feature.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type agentSkill struct {
	Name string // normalized: lowercase, spaces -> -
	Desc string
	Path string // absolute path of SKILL.md
	Dir  string // skill folder
	Body string // instructions (frontmatter stripped)
	// Source labels where it was found: 專案 / 使用者 + root kind.
	Source string
}

// skillRoots returns discovery roots in priority order.
func skillRoots(project, home string) []struct{ Dir, Source string } {
	var roots []struct{ Dir, Source string }
	for _, base := range []struct{ Root, Label string }{
		{project, tr("專案")}, {home, tr("使用者")},
	} {
		if base.Root == "" {
			continue
		}
		for _, kind := range []string{".muse", ".claude", ".agents"} {
			roots = append(roots, struct{ Dir, Source string }{
				filepath.Join(base.Root, kind, "skills"),
				base.Label + " " + kind + "/skills",
			})
		}
	}
	return roots
}

// discoverSkills scans all roots; earlier roots win name conflicts.
// Result sorted by name. Unreadable/malformed skills are skipped.
func discoverSkills(project, home string) []agentSkill {
	seen := map[string]bool{}
	var out []agentSkill
	for _, root := range skillRoots(project, home) {
		entries, err := os.ReadDir(root.Dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			path := filepath.Join(root.Dir, e.Name(), "SKILL.md")
			sk, err := loadSkill(path, e.Name(), root.Source)
			if err != nil || sk.Name == "" || seen[sk.Name] {
				continue
			}
			seen[sk.Name] = true
			out = append(out, sk)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func loadSkill(path, folder, source string) (agentSkill, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return agentSkill{}, err
	}
	meta, body := parseFrontmatter(string(b))
	name := normalizeSkillName(meta["name"])
	if name == "" {
		name = normalizeSkillName(folder)
	}
	desc := strings.TrimSpace(meta["description"])
	if desc == "" {
		desc = firstContentLine(body)
	}
	return agentSkill{
		Name: name, Desc: desc, Path: path,
		Dir: filepath.Dir(path), Body: strings.TrimSpace(body),
		Source: source,
	}, nil
}

// normalizeSkillName lowercases and maps spaces/underscores to -,
// dropping characters that cannot appear in a slash command.
func normalizeSkillName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ', r == '_':
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// parseFrontmatter splits a leading YAML frontmatter block (--- ...
// ---) from the body. Only flat key: value pairs are read (name,
// description, ...); quoted values are unquoted and indented
// continuation lines are folded with a space. No frontmatter ->
// empty meta, whole text is body.
func parseFrontmatter(text string) (map[string]string, string) {
	meta := map[string]string{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return meta, text
	}
	rest := text[len("---\n"):]
	end := strings.Index(rest, "\n---\n")
	var block, body string
	switch {
	case end >= 0:
		block, body = rest[:end], rest[end+len("\n---\n"):]
	case strings.HasSuffix(rest, "\n---"):
		block, body = rest[:len(rest)-len("\n---")], ""
	default:
		return meta, text // unterminated: not frontmatter
	}
	lastKey := ""
	for _, line := range strings.Split(block, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if (line[0] == ' ' || line[0] == '\t') && lastKey != "" {
			// Folded continuation of the previous value.
			meta[lastKey] = strings.TrimSpace(meta[lastKey] + " " + strings.TrimSpace(line))
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		lastKey = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		if val == ">" || val == "|" || val == ">-" || val == "|-" {
			val = "" // block scalar: value comes from continuations
		}
		meta[lastKey] = val
	}
	return meta, body
}

func firstContentLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#> "))
		if line != "" {
			if r := []rune(line); len(r) > 80 {
				line = string(r[:80]) + "…"
			}
			return line
		}
	}
	return ""
}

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

func findSkill(skills []agentSkill, name string) (agentSkill, bool) {
	name = normalizeSkillName(name)
	for _, sk := range skills {
		if sk.Name == name {
			return sk, true
		}
	}
	return agentSkill{}, false
}

// skillSlashCommands exposes non-conflicting skills as slash
// commands for the completion menu.
func skillSlashCommands(skills []agentSkill) []slashCommand {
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
			Name: sk.Name, Desc: tr("skill：") + desc, Args: tr("[參數]"),
		})
	}
	return out
}

// buildSkillMessage wraps the skill body in a delimited block and
// appends the user's arguments. $ARGUMENTS in the body is
// substituted (and then not appended again); ${CLAUDE_SKILL_DIR}
// and ${MUSE_SKILL_DIR} expand to the skill folder.
func buildSkillMessage(sk agentSkill, args string) string {
	args = strings.TrimSpace(args)
	body := sk.Body
	body = strings.ReplaceAll(body, "${CLAUDE_SKILL_DIR}", sk.Dir)
	body = strings.ReplaceAll(body, "${MUSE_SKILL_DIR}", sk.Dir)
	substituted := strings.Contains(body, "$ARGUMENTS")
	if substituted {
		body = strings.ReplaceAll(body, "$ARGUMENTS", args)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Agent Skill: %s]\n來源: %s\n", sk.Name, sk.Path)
	b.WriteString("以下 <skill> 區塊是使用者選用的 Agent Skill 指示，請依此執行本次任務。\n\n")
	fmt.Fprintf(&b, "<skill name=\"%s\">\n%s\n</skill>\n", sk.Name, body)
	if !substituted {
		if args != "" {
			fmt.Fprintf(&b, "\n使用者參數/任務:\n%s\n", args)
		} else {
			b.WriteString("\n使用者未提供參數，請依 skill 指示執行（需要資訊時先問使用者）。\n")
		}
	}
	return b.String()
}

// --- TUI integration ---

// ensureSkills (re)discovers skills when the project changed.
func (m *tuiModel) ensureSkills() {
	proj := currentProject()
	if m.skillsProject == proj && m.skillsLoaded {
		return
	}
	home, _ := os.UserHomeDir()
	m.skills = discoverSkills(proj, home)
	m.skillsProject = proj
	m.skillsLoaded = true
}

// reloadSkills forces rediscovery (new skill folders appear).
func (m *tuiModel) reloadSkills() {
	m.skillsLoaded = false
	m.ensureSkills()
}

// invokeSkill sends a skill invocation, queueing while busy.
func (m *tuiModel) invokeSkill(sk agentSkill, args string) tea.Cmd {
	msg := buildSkillMessage(sk, args)
	display := "/" + sk.Name
	if strings.TrimSpace(args) != "" {
		display += " " + strings.TrimSpace(args)
	}
	if m.busy {
		m.expireActiveOptions()
		m.queue = append(m.queue, msg)
		m.setNotice(fmt.Sprintf(tr("已排入佇列 #%d：skill %s"), len(m.queue), display))
		m.refresh()
		return nil
	}
	return m.submitTextDisplay(display, msg)
}

// cmdSkills implements `muse skills [list]`.
func cmdSkills(args []string) int {
	if len(args) > 0 && args[0] != "list" {
		fmt.Fprintln(os.Stderr, "usage: muse skills [list]")
		return 2
	}
	home, _ := os.UserHomeDir()
	proj := currentProject()
	skills := discoverSkills(proj, home)
	fmt.Println(tr("專案:"), proj)
	if len(skills) == 0 {
		fmt.Println(tr("沒有找到 Agent Skills。放置位置（任一即可）:"))
		for _, r := range skillRoots(proj, home) {
			fmt.Println(" ", filepath.Join(r.Dir, tr("<名稱>"), "SKILL.md"))
		}
		return 0
	}
	builtin := builtinSlashNames()
	for _, sk := range skills {
		invoke := "/" + sk.Name
		if builtin[sk.Name] {
			invoke = "/skill " + sk.Name + tr("（與內建指令同名）")
		}
		fmt.Printf(tr("%s\t%s\n  呼叫: %s [參數] · 來源: %s\n  %s\n"),
			sk.Name, sk.Desc, invoke, sk.Source, sk.Path)
	}
	return 0
}
