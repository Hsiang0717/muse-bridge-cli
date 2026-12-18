package main

// Path confinement (including symlink / ancestor resolution) and
// bounded command execution for the file MCP server.

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

func resolve(path string) (string, error) {
	return resolveInRoot(getServeRoot(), path)
}

func resolveInRoot(rootDir, path string) (string, error) {
	root := filepath.Clean(rootDir)
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, path)
	}
	full = filepath.Clean(full)
	if !isWithinRoot(root, full) {
		return "", fmt.Errorf("path escapes root: %s", path)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root
	}
	realFull, err := evalSymlinksOrAncestor(full)
	if err != nil {
		return "", fmt.Errorf("path escapes root: %s", path)
	}
	if !isWithinRoot(realRoot, realFull) {
		return "", fmt.Errorf("path escapes root via symlink: %s", path)
	}
	return realFull, nil
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// evalSymlinksOrAncestor resolves symlinks on path, or on its nearest
// existing ancestor when creating new files/directories.
func evalSymlinksOrAncestor(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	}
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), nil
		}
	}
}

func runShell(command string, timeout time.Duration) (string, error) {
	return runShellInDir(getServeRoot(), command, timeout)
}

func runShellInDir(dir, command string, timeout time.Duration) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", command)
	} else {
		cmd = exec.Command("sh", "-c", command)
	}
	hideCmdWindow(cmd)
	cmd.Dir = dir
	return runCmd(cmd, timeout)
}

const maxCmdOutputBytes = 1 << 20 // 1 MiB cap to prevent OOM on runaway commands

type boundedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if b.truncated {
		for len(s) > 0 {
			r, size := utf8.DecodeLastRuneInString(s)
			if r != utf8.RuneError || size != 1 {
				break
			}
			s = s[:len(s)-1]
		}
		s += "\n…（輸出超過 1MB 已截斷）"
	}
	return s
}

func runCmd(cmd *exec.Cmd, timeout time.Duration) (string, error) {
	done := make(chan error, 1)
	out := &boundedBuffer{limit: maxCmdOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		text := out.String()
		if err != nil {
			return text, fmt.Errorf("%v\n%s", err, text)
		}
		return text, nil
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return out.String(), fmt.Errorf("timeout after %s", timeout)
	}
}
