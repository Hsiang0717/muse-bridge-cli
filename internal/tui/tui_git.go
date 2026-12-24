package tui

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"muse/internal/session"
)

const gitProbeTimeout = 1200 * time.Millisecond

type gitStatus struct {
	root     string
	branch   string
	dirty    bool
	detached bool
	ok       bool
}

type gitStatusMsg struct {
	status gitStatus
}

func (g gitStatus) badge() string {
	if !g.ok || g.branch == "" {
		return ""
	}
	branch := session.SanitizeDisplayText(g.branch)
	if branch == "" {
		return ""
	}
	s := "⎇ " + branch
	if g.dirty {
		s += "*"
	}
	return s
}

func parseGitPorcelainV2(dir, out string) gitStatus {
	st := gitStatus{root: dir}
	var head, oid string
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") {
			switch {
			case strings.HasPrefix(line, "# branch.head "):
				head = strings.TrimSpace(strings.TrimPrefix(line, "# branch.head "))
			case strings.HasPrefix(line, "# branch.oid "):
				oid = strings.TrimSpace(strings.TrimPrefix(line, "# branch.oid "))
			}
			continue
		}
		// Any non-comment, non-empty line means tracked/untracked changes.
		st.dirty = true
	}
	if head == "(detached)" {
		st.detached = true
		if len(oid) > 7 {
			st.branch = oid[:7]
		} else {
			st.branch = oid
		}
	} else {
		st.branch = head
	}
	if st.branch != "" {
		st.ok = true
	}
	return st
}

func probeGitStatus(dir string) gitStatus {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return gitStatus{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", dir, "status", "--porcelain=v2", "--branch")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return gitStatus{root: dir, ok: false}
	}
	return parseGitPorcelainV2(dir, stdout.String())
}

func gitStatusCmd(root string) tea.Cmd {
	return func() tea.Msg {
		return gitStatusMsg{status: probeGitStatus(root)}
	}
}
