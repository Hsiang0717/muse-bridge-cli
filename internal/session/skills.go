package session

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

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"muse/internal/i18n"
)

type AgentSkill struct {
	Name string // normalized: lowercase, spaces -> -
	Desc string
	Path string // absolute path of SKILL.md
	Dir  string // skill folder
	Body string // instructions (frontmatter stripped)
	// Source labels where it was found: 專案 / 使用者 + root kind.
	Source string
}

type SkillRoot struct {
	Dir    string
	Source string
}

// SkillRoots returns discovery roots in priority order.
func SkillRoots(project, home string) []SkillRoot {
	var roots []SkillRoot
	for _, base := range []struct{ Root, Label string }{
		{project, i18n.T("專案")}, {home, i18n.T("使用者")},
	} {
		if base.Root == "" {
			continue
		}
		for _, kind := range []string{".muse", ".claude", ".agents"} {
			roots = append(roots, SkillRoot{
				Dir:    filepath.Join(base.Root, kind, "skills"),
				Source: base.Label + " " + kind + "/skills",
			})
		}
	}
	return roots
}

// DiscoverSkills scans all roots; earlier roots win name conflicts.
// Result sorted by name. Unreadable/malformed skills are skipped.
func DiscoverSkills(project, home string) []AgentSkill {
	seen := map[string]bool{}
	var out []AgentSkill
	for _, root := range SkillRoots(project, home) {
		entries, err := os.ReadDir(root.Dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			path := filepath.Join(root.Dir, e.Name(), "SKILL.md")
			sk, err := LoadSkill(path, e.Name(), root.Source)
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

func LoadSkill(path, folder, source string) (AgentSkill, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return AgentSkill{}, err
	}
	meta, body := ParseFrontmatter(string(b))
	name := NormalizeSkillName(meta["name"])
	if name == "" {
		name = NormalizeSkillName(folder)
	}
	desc := strings.TrimSpace(meta["description"])
	if desc == "" {
		desc = firstContentLine(body)
	}
	return AgentSkill{
		Name: name, Desc: desc, Path: path,
		Dir: filepath.Dir(path), Body: strings.TrimSpace(body),
		Source: source,
	}, nil
}

// NormalizeSkillName lowercases and maps spaces/underscores to -,
// dropping characters that cannot appear in a slash command.
func NormalizeSkillName(s string) string {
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

// ParseFrontmatter splits a leading YAML frontmatter block (--- ...
// ---) from the body. Only flat key: value pairs are read (name,
// description, ...); quoted values are unquoted and indented
// continuation lines are folded with a space. No frontmatter ->
// empty meta, whole text is body.
func ParseFrontmatter(text string) (map[string]string, string) {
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

func FindSkill(skills []AgentSkill, name string) (AgentSkill, bool) {
	name = NormalizeSkillName(name)
	for _, sk := range skills {
		if sk.Name == name {
			return sk, true
		}
	}
	return AgentSkill{}, false
}

// BuildSkillMessage wraps the skill body in a delimited block and
// appends the user's arguments. $ARGUMENTS in the body is
// substituted (and then not appended again); ${CLAUDE_SKILL_DIR}
// and ${MUSE_SKILL_DIR} expand to the skill folder.
func BuildSkillMessage(sk AgentSkill, args string) string {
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
