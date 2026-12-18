package main

// TUI features modeled on mature OSS code-agent CLIs (OpenCode,
// Codex, Gemini CLI, Crush, Aider): multiline compose, Ctrl+R
// history search, message queue while busy, external editor,
// transcript export, !shell passthrough, /copy last reply, theme
// toggle, completion bell, Ctrl+P command palette. See
// docs/tui-feature-gap.md for the comparison and what is pending.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// --- theme ---

var glamourStyle = "dark"

func applyTheme(name string) bool {
	switch name {
	case "dark":
		glamourStyle = "dark"
		titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("63"))
		userStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
		museStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("63"))
		toolStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
		statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
		selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
		shellPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("208"))
	case "light":
		glamourStyle = "light"
		titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("25"))
		userStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("28"))
		museStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("25"))
		toolStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("130"))
		statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
		selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("28"))
		shellPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("166"))
	default:
		return false
	}
	boxStyle = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).
		BorderForeground(toolStyle.GetForeground()).Padding(0, 1)
	return true
}

// --- history search (Ctrl+R) ---

// searchHistory finds the newest entry at or before fromIdx that
// contains query (case-insensitive). Returns -1 when none.
func searchHistory(history []string, query string, fromIdx int) int {
	q := strings.ToLower(query)
	if fromIdx >= len(history) {
		fromIdx = len(history) - 1
	}
	for i := fromIdx; i >= 0; i-- {
		if q == "" || strings.Contains(strings.ToLower(history[i]), q) {
			return i
		}
	}
	return -1
}

// --- transcript export ---

func transcriptText(lines []string, project, sessionLabel string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Muse 對話匯出\n\n- 專案: %s\n- Session: %s\n- 匯出時間: %s\n\n",
		project, sessionLabel, time.Now().Format("2006-01-02 15:04:05"))
	for _, l := range lines {
		// Central sanitizer: never export internal markers
		// (AGENTS.md block, widget tokens, protocol framing),
		// even if an older render left them in the lines; keep
		// the one-line indicators instead.
		clean, info := sanitizeDisplay(stripANSI(l), nil)
		agentsFiles := info.agentsFiles
		if agentsFiles > 0 && !strings.Contains(clean, "[AGENTS.md 已載入:") {
			indicator := agentsLoadedIndicator(agentsFiles)
			if clean == "" {
				clean = indicator
			} else {
				clean = indicator + "\n" + clean
			}
		}
		b.WriteString(strings.TrimRight(clean, " "))
		b.WriteString("\n")
	}
	return b.String()
}

func exportTranscript(lines []string, project, sessionLabel, arg string) (string, error) {
	path := strings.TrimSpace(arg)
	if path == "" {
		name := "muse-transcript-" + time.Now().Format("20060102-150405") + ".md"
		path = filepath.Join(project, name)
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(project, path)
	}
	if err := os.WriteFile(path, []byte(transcriptText(lines, project, sessionLabel)), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// --- !shell passthrough ---

type shellMsg struct {
	cmd string
	out string
	err error
}

// truncateUTF8 trims s to at most maxBytes without splitting a
// multi-byte UTF-8 rune.
func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

const shellCmdTimeout = 60 * time.Second

func shellCmd(command, dir string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), shellCmdTimeout)
		defer cancel()
		var c *exec.Cmd
		if runtime.GOOS == "windows" {
			c = exec.CommandContext(ctx, "cmd", "/C", command)
		} else {
			c = exec.CommandContext(ctx, "sh", "-c", command)
		}
		hideCmdWindow(c)
		c.Dir = dir
		out, err := c.CombinedOutput()
		text := strings.TrimRight(string(out), "\r\n")
		if len(text) > 8000 {
			text = truncateUTF8(text, 8000) + "\n…（輸出截斷）"
		}
		if ctx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("命令執行超時（%s）", shellCmdTimeout)
		}
		return shellMsg{cmd: command, out: text, err: err}
	}
}

// --- external editor (Ctrl+G) ---

type editorMsg struct {
	text string
	err  error
}

func editorCommand() []string {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return strings.Fields(v)
		}
	}
	if runtime.GOOS == "windows" {
		return []string{"notepad"}
	}
	return []string{"vi"}
}

// openEditorCmd suspends the TUI, opens the draft in $EDITOR, and
// returns the edited text. tea.ExecProcess handles terminal restore.
func openEditorCmd(draft string) tea.Cmd {
	f, err := os.CreateTemp("", "muse-draft-*.md")
	if err != nil {
		return func() tea.Msg { return editorMsg{err: err} }
	}
	path := f.Name()
	_, _ = f.WriteString(draft)
	_ = f.Close()
	argv := append(editorCommand(), path)
	c := exec.Command(argv[0], argv[1:]...)
	return tea.ExecProcess(c, func(err error) tea.Msg {
		defer os.Remove(path)
		if err != nil {
			return editorMsg{err: err}
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return editorMsg{err: rerr}
		}
		return editorMsg{text: strings.TrimRight(string(b), "\r\n")}
	})
}

// --- bell ---

func bellCmd() tea.Cmd {
	return func() tea.Msg {
		fmt.Fprint(os.Stdout, "\a")
		return nil
	}
}

func firstLine(text string) string {
	if i := strings.Index(text, "\n"); i >= 0 {
		return text[:i] + " …"
	}
	return text
}

// queueNotice renders the queued-messages hint for the footer.
func queueNotice(queue []string) string {
	if len(queue) == 0 {
		return ""
	}
	return fmt.Sprintf("佇列 %d 則（回覆後自動送出，Esc 空輸入可收回）", len(queue))
}

// --- custom slash commands (.muse/commands/*.md) ---

type customCommand struct {
	Name    string
	Desc    string
	Body    string
	HasArgs bool
}

// loadCustomCommands reads *.md command templates from
// <project>/.muse/commands/ and <exeDir>/commands/. Project commands
// override global ones; built-in slash commands always take precedence.
func loadCustomCommands(projectDir string) []customCommand {
	builtin := map[string]bool{}
	for _, c := range slashCommands {
		builtin[strings.ToLower(c.Name)] = true
	}
	dirs := []string{}
	if projectDir != "" {
		dirs = append(dirs, filepath.Join(projectDir, ".muse", "commands"))
	}
	if ed := exeDir(); ed != "" {
		dirs = append(dirs, filepath.Join(ed, "commands"))
	}
	seen := map[string]bool{}
	var out []customCommand
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			name = strings.TrimSpace(name)
			key := strings.ToLower(name)
			if name == "" || builtin[key] || seen[key] {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			body := strings.TrimSpace(string(b))
			if body == "" {
				continue
			}
			seen[key] = true
			desc := "自訂指令"
			for _, line := range strings.Split(body, "\n") {
				t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
				if t != "" {
					if r := []rune(t); len(r) > 36 {
						t = string(r[:36]) + "…"
					}
					desc = "[自訂] " + t
					break
				}
			}
			out = append(out, customCommand{
				Name:    name,
				Desc:    desc,
				Body:    body,
				HasArgs: strings.Contains(body, "$ARGUMENTS"),
			})
		}
	}
	return out
}

func expandCustomCommand(cmd customCommand, args string) string {
	args = strings.TrimSpace(args)
	if cmd.HasArgs {
		return strings.ReplaceAll(cmd.Body, "$ARGUMENTS", args)
	}
	if args != "" {
		return cmd.Body + "\n\n" + args
	}
	return cmd.Body
}
