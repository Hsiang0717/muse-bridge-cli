package main

// Path confinement (including symlink / ancestor resolution) and
// bounded command execution for the file MCP server.

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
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

func (b *boundedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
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
		s += tr("\n…（輸出超過 1MB 已截斷）")
	}
	return s
}

func runCmd(cmd *exec.Cmd, timeout time.Duration) (string, error) {
	done := make(chan error, 1)
	out := &boundedBuffer{limit: maxCmdOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	prepareProcTree(cmd)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	proc := attachProcTree(cmd)
	defer proc.Close()
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		text := out.String()
		if err != nil {
			return text, fmt.Errorf("%v\n%s", err, text)
		}
		return text, nil
	case <-time.After(timeout):
		_ = proc.Kill()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return out.String(), fmt.Errorf("timeout after %s", timeout)
	}
}

// execSpec describes a bounded command invocation (argv or shell mode).
type execSpec struct {
	Command string
	Argv    []string
	Shell   string // "", "cmd", "pwsh", "sh"
	Dir     string
	Stdin   string
	Timeout time.Duration
	Env     []string
}

// execResult is the structured output of runExecSpec.
type execResult struct {
	ExitCode      int    `json:"exit_code"`
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	Truncated     bool   `json:"truncated"`
	TimedOut      bool   `json:"timed_out,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	Detached      bool   `json:"detached,omitempty"`
	JobID         string `json:"job_id,omitempty"`
	LogPath       string `json:"log_path,omitempty"`
	Notify        bool   `json:"notify,omitempty"`
	NotifySession string `json:"notify_session,omitempty"`
	NotifyWarning string `json:"notify_warning,omitempty"`
	Message       string `json:"message,omitempty"`
}

const defaultExecDetachAfter = 20 * time.Second

type autoDetachOpts struct {
	Manager       *jobManager
	DetachAfter   time.Duration // <= 0 disables auto-detach
	JobTimeout    time.Duration
	IdleTimeout   time.Duration
	ProjectRoot   string
	Label         string
	Notify        bool
	NotifySession string
}

const pwshMaxEncodedChars = 24000 // safely under Windows 32,767-char CreateProcessW limit

// encodePowerShellUTF16LE encodes a PowerShell script as UTF-16LE (no BOM)
// Base64 for `-EncodedCommand`.
func encodePowerShellUTF16LE(script string) string {
	u16 := utf16.Encode([]rune(script))
	raw := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(raw[i*2:], v)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func isBatchFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".bat" || ext == ".cmd"
}

func validateArgvSafety(argv []string) error {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return fmt.Errorf("argv must be a non-empty array")
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	resolved := argv[0]
	if p, err := exec.LookPath(argv[0]); err == nil {
		resolved = p
	}
	if isBatchFile(resolved) {
		for _, a := range argv[1:] {
			if strings.ContainsAny(a, "\r\n\x00") {
				return fmt.Errorf("argv targeting .bat/.cmd (%s) cannot contain newline or NUL characters; use shell=\"pwsh\" instead", filepath.Base(resolved))
			}
		}
	}
	return nil
}

func resolvePowerShellBinary() (string, error) {
	if p, err := exec.LookPath("pwsh"); err == nil {
		return p, nil
	}
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("powershell.exe"); err == nil {
			return p, nil
		}
		if p, err := exec.LookPath("powershell"); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("pwsh/powershell not found in PATH")
}

// buildExecCmd constructs the *exec.Cmd and an optional cleanup function
// (e.g., removing a temporary .ps1 file for long PowerShell scripts).
func buildExecCmd(spec execSpec) (*exec.Cmd, func(), error) {
	cleanup := func() {}
	hasCmd := strings.TrimSpace(spec.Command) != ""
	hasArgv := len(spec.Argv) > 0
	if hasCmd && hasArgv {
		return nil, cleanup, fmt.Errorf("command and argv are mutually exclusive")
	}
	if !hasCmd && !hasArgv {
		return nil, cleanup, fmt.Errorf("either command or argv is required")
	}

	var cmd *exec.Cmd
	if hasArgv {
		if err := validateArgvSafety(spec.Argv); err != nil {
			return nil, cleanup, err
		}
		cmd = exec.Command(spec.Argv[0], spec.Argv[1:]...)
		if spec.Stdin != "" {
			cmd.Stdin = strings.NewReader(spec.Stdin)
		}
	} else {
		shell := strings.ToLower(strings.TrimSpace(spec.Shell))
		switch shell {
		case "":
			if runtime.GOOS == "windows" {
				cmd = exec.Command("cmd", "/C", spec.Command)
			} else {
				cmd = exec.Command("sh", "-c", spec.Command)
			}
			if spec.Stdin != "" {
				cmd.Stdin = strings.NewReader(spec.Stdin)
			}
		case "cmd":
			if runtime.GOOS != "windows" {
				return nil, cleanup, fmt.Errorf("shell \"cmd\" is only supported on Windows")
			}
			cmd = exec.Command("cmd", "/C", spec.Command)
			if spec.Stdin != "" {
				cmd.Stdin = strings.NewReader(spec.Stdin)
			}
		case "sh":
			cmd = exec.Command("sh", "-c", spec.Command)
			if spec.Stdin != "" {
				cmd.Stdin = strings.NewReader(spec.Stdin)
			}
		case "pwsh", "powershell":
			bin, err := resolvePowerShellBinary()
			if err != nil {
				return nil, cleanup, err
			}
			// Ensure UTF-8 stdout/stderr on Windows regardless of OEM code page.
			fullScript := "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); $OutputEncoding = [Console]::OutputEncoding\n" + spec.Command
			encoded := encodePowerShellUTF16LE(fullScript)
			baseArgs := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass"}
			if len(encoded) <= pwshMaxEncodedChars {
				cmd = exec.Command(bin, append(baseArgs, "-EncodedCommand", encoded)...)
				if spec.Stdin != "" {
					cmd.Stdin = strings.NewReader(spec.Stdin)
				}
			} else if spec.Stdin == "" {
				cmd = exec.Command(bin, append(baseArgs, "-Command", "-")...)
				cmd.Stdin = strings.NewReader(fullScript + "\n")
			} else {
				tmp, err := os.CreateTemp("", "muse-pwsh-*.ps1")
				if err != nil {
					return nil, cleanup, fmt.Errorf("create temp ps1: %w", err)
				}
				tmpPath := tmp.Name()
				// UTF-8 BOM ensures Windows PowerShell 5.1 parses UTF-8 correctly.
				_, werr := tmp.Write(append([]byte{0xEF, 0xBB, 0xBF}, []byte(fullScript)...))
				cerr := tmp.Close()
				if werr != nil || cerr != nil {
					_ = os.Remove(tmpPath)
					return nil, cleanup, fmt.Errorf("write temp ps1: %v", werr)
				}
				cleanup = func() { _ = os.Remove(tmpPath) }
				cmd = exec.Command(bin, append(baseArgs, "-File", tmpPath)...)
				cmd.Stdin = strings.NewReader(spec.Stdin)
			}
		default:
			return nil, cleanup, fmt.Errorf("unsupported shell: %s (allowed: cmd, pwsh, sh)", spec.Shell)
		}
	}

	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	prepareProcTree(cmd)
	return cmd, cleanup, nil
}

func runExecSpec(spec execSpec) (execResult, error) {
	return runExecSpecWithAutoDetach(spec, autoDetachOpts{})
}

func runExecSpecWithAutoDetach(spec execSpec, opts autoDetachOpts) (execResult, error) {
	if spec.Timeout <= 0 {
		spec.Timeout = 60 * time.Second
	}
	cmd, cleanup, err := buildExecCmd(spec)
	if err != nil {
		return execResult{}, err
	}

	stdoutW := newSwitchableWriter(maxCmdOutputBytes)
	stderrW := newSwitchableWriter(maxCmdOutputBytes)
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	start := time.Now()
	if err := cmd.Start(); err != nil {
		cleanup()
		return execResult{}, err
	}
	proc := attachProcTree(cmd)
	transferred := false
	defer func() {
		if !transferred {
			proc.Close()
			cleanup()
		}
	}()

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timeoutTimer := time.NewTimer(spec.Timeout)
	defer timeoutTimer.Stop()

	var detachTimer *time.Timer
	var detachCh <-chan time.Time
	if opts.DetachAfter > 0 && opts.Manager != nil {
		detachTimer = time.NewTimer(opts.DetachAfter)
		defer detachTimer.Stop()
		detachCh = detachTimer.C
	}

	for {
		select {
		case waitErr := <-done:
			res := execResult{
				ExitCode:   0,
				Stdout:     stdoutW.String(),
				Stderr:     stderrW.String(),
				Truncated:  stdoutW.Truncated() || stderrW.Truncated(),
				DurationMs: time.Since(start).Milliseconds(),
			}
			if waitErr != nil {
				var exitErr *exec.ExitError
				if errors.As(waitErr, &exitErr) {
					res.ExitCode = exitErr.ExitCode()
				} else {
					res.ExitCode = -1
				}
			}
			return res, nil

		case <-detachCh:
			detachCh = nil // fire at most once
			label := strings.TrimSpace(opts.Label)
			if label == "" {
				if spec.Command != "" {
					label = strings.Join(strings.Fields(spec.Command), " ")
				} else if len(spec.Argv) > 0 {
					label = strings.Join(spec.Argv, " ")
				}
				if r := []rune(label); len(r) > 40 {
					label = string(r[:40])
				}
			}
			snap, adoptErr := opts.Manager.Adopt(adoptSpec{
				PID:           cmd.Process.Pid,
				Proc:          proc,
				WaitCh:        done,
				Cleanup:       cleanup,
				StdoutW:       stdoutW,
				StderrW:       stderrW,
				StartedAt:     start,
				ProjectRoot:   opts.ProjectRoot,
				Label:         label,
				Timeout:       opts.JobTimeout,
				IdleTimeout:   opts.IdleTimeout,
				Notify:        opts.Notify,
				NotifySession: opts.NotifySession,
			})
			if adoptErr != nil {
				// Adoption failed; keep waiting synchronously until timeout.
				continue
			}
			transferred = true
			return execResult{
				Detached:      true,
				JobID:         snap.JobID,
				LogPath:       snap.LogPath,
				Notify:        snap.Notify,
				NotifySession: snap.NotifySession,
				NotifyWarning: snap.NotifyWarning,
				DurationMs:    time.Since(start).Milliseconds(),
				Message:       fmt.Sprintf("command exceeded %s and was automatically handed off to local job harness (%s); you will be notified on completion", opts.DetachAfter.Round(time.Second), snap.JobID),
			}, nil

		case <-timeoutTimer.C:
			_ = proc.Kill()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
			res := execResult{
				ExitCode:   -1,
				Stdout:     stdoutW.String(),
				Stderr:     stderrW.String(),
				Truncated:  stdoutW.Truncated() || stderrW.Truncated(),
				TimedOut:   true,
				DurationMs: time.Since(start).Milliseconds(),
			}
			return res, nil
		}
	}
}
