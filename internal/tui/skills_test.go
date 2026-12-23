package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"muse/internal/session"
)

func writeSkill(t *testing.T, root, folder, content string) string {
	t.Helper()
	dir := filepath.Join(root, folder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDiscoverSkillsPriorityAndCompat(t *testing.T) {
	proj := t.TempDir()
	home := t.TempDir()
	writeSkill(t, filepath.Join(proj, ".muse", "skills"), "review",
		"---\nname: review\ndescription: 專案版\n---\n專案指示\n")
	writeSkill(t, filepath.Join(proj, ".claude", "skills"), "review",
		"---\nname: review\ndescription: claude 版\n---\nclaude 指示\n")
	writeSkill(t, filepath.Join(proj, ".agents", "skills"), "deploy",
		"---\nname: deploy\ndescription: 部署\n---\n部署指示\n")
	writeSkill(t, filepath.Join(home, ".muse", "skills"), "review",
		"---\nname: review\ndescription: 使用者版\n---\n使用者指示\n")
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "notes",
		"# 筆記整理\n整理筆記的指示\n")

	skills := session.DiscoverSkills(proj, home)
	if len(skills) != 3 {
		t.Fatalf("skills = %+v", skills)
	}
	review, ok := session.FindSkill(skills, "review")
	if !ok || review.Desc != "專案版" || !strings.Contains(review.Body, "專案指示") {
		t.Fatalf("project .muse should win: %+v", review)
	}
	if _, ok := session.FindSkill(skills, "deploy"); !ok {
		t.Fatal(".agents/skills compat missing")
	}
	notes, ok := session.FindSkill(skills, "notes")
	if !ok || notes.Desc != "筆記整理" {
		t.Fatalf("no-frontmatter skill: %+v", notes)
	}
}

func TestParseFrontmatter(t *testing.T) {
	meta, body := session.ParseFrontmatter(
		"---\nname: \"My Skill\"\ndescription: >\n  第一行\n  第二行\nallowed-tools: Read\n---\n# 標題\n內容\n")
	if meta["name"] != "My Skill" {
		t.Fatalf("name = %q", meta["name"])
	}
	if meta["description"] != "第一行 第二行" {
		t.Fatalf("description = %q", meta["description"])
	}
	if !strings.HasPrefix(body, "# 標題") {
		t.Fatalf("body = %q", body)
	}
	// No frontmatter / unterminated frontmatter stay body.
	if meta, body := session.ParseFrontmatter("# hi\n"); len(meta) != 0 || body != "# hi\n" {
		t.Fatalf("plain: %v %q", meta, body)
	}
	if _, body := session.ParseFrontmatter("---\nname: x\n"); body != "---\nname: x\n" {
		t.Fatalf("unterminated: %q", body)
	}
	if got := session.NormalizeSkillName("Code Review_v2!"); got != "code-review-v2" {
		t.Fatalf("normalize = %q", got)
	}
}

func TestSkillConflictHandling(t *testing.T) {
	skills := []session.AgentSkill{
		{Name: "help", Desc: "撞名"},
		{Name: "review", Desc: "審查"},
	}
	cmds := skillSlashCommands(skills)
	if len(cmds) != 1 || cmds[0].Name != "review" {
		t.Fatalf("conflicting skill leaked into menu: %+v", cmds)
	}
	// Menu filtering includes skills, built-ins still present.
	got := filterSlashCommandsWithSkills("rev", skills)
	if len(got) != 1 || got[0].Name != "review" {
		t.Fatalf("filter rev = %+v", got)
	}
	got = filterSlashCommandsWithSkills("", skills)
	names := map[string]bool{}
	for _, c := range got {
		names[c.Name] = true
	}
	if !names["skills"] || names["skill"] || !names["review"] {
		t.Fatalf("menu entries wrong (want skills+review, no skill): %v", names)
	}
	// Completion state carries the skill item.
	st := detectCompletionWithSkills("/rev", 4, nil, skills)
	if !st.Open || len(st.Items) != 1 || st.Items[0].Insert != "/review " {
		t.Fatalf("completion = %+v", st)
	}
}

func TestBuildSkillMessage(t *testing.T) {
	sk := session.AgentSkill{
		Name: "review", Path: "/proj/.muse/skills/review/SKILL.md",
		Dir: "/proj/.muse/skills/review", Body: "檢查 $ARGUMENTS，範本在 ${CLAUDE_SKILL_DIR}/tpl",
	}
	msg := session.BuildSkillMessage(sk, "main.go")
	for _, want := range []string{
		"[Agent Skill: review]", `<skill name="review">`, "</skill>",
		"檢查 main.go", "/proj/.muse/skills/review/tpl",
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message missing %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "使用者參數/任務") {
		t.Fatalf("$ARGUMENTS substituted but args appended again:\n%s", msg)
	}
	// Without $ARGUMENTS, args are appended; empty args get a note.
	sk.Body = "做事"
	if msg := session.BuildSkillMessage(sk, "目標 X"); !strings.Contains(msg, "使用者參數/任務:\n目標 X") {
		t.Fatalf("args not appended:\n%s", msg)
	}
	if msg := session.BuildSkillMessage(sk, ""); !strings.Contains(msg, "未提供參數") {
		t.Fatalf("empty args note missing:\n%s", msg)
	}
}

func TestExampleSkillsParse(t *testing.T) {
	for _, name := range []string{"code-review", "commit-message"} {
		sk, err := session.LoadSkill(filepath.Join("..", "..", "examples", "skills", name, "SKILL.md"), name, "範例")
		if err != nil {
			t.Fatal(err)
		}
		if sk.Name != name || sk.Desc == "" || !strings.Contains(sk.Body, "$ARGUMENTS") {
			t.Fatalf("example %s: %+v", name, sk)
		}
	}
}
