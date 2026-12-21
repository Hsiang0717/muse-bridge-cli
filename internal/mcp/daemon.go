package mcp

// Dedicated file MCP daemon management: TUI and hc terminal never bind
// 127.0.0.1:8765 directly; they ensure a background `muse serve` daemon
// is running (via Herdr `muse-mcp` when available, else detached process).
// This keeps file MCP alive when TUI closes and lets `muse update
// --restart-terminal` cleanly cycle the daemon without touching TUI.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

const (
	MCPDaemonHCName = "muse-mcp"
	MCPDefaultURL   = "http://127.0.0.1:8765"
)

var ErrLegacyPortBusy = errors.New("legacy port busy")

type DaemonStatus struct {
	OK      bool   `json:"ok"`
	Root    string `json:"root"`
	Version string `json:"version"`
	PID     int    `json:"pid"`
	URL     string `json:"url"`
}

type DaemonProbe struct {
	Reachable bool
	Legacy    bool // HTTP responded (e.g. 404/401) from an older muse without /admin/status
	Status    DaemonStatus
}

// ProbeFileMCPDetail checks whether a file MCP server is listening at
// baseURL (default http://127.0.0.1:8765). Distinguishes a modern
// daemon (200 on /admin/status), a legacy muse binary (404 on
// /admin/status), and nothing listening (connection refused).
func ProbeFileMCPDetail(baseURL, token string) DaemonProbe {
	if baseURL == "" {
		baseURL = MCPDefaultURL
	}
	if token == "" {
		token = ReadExistingToken()
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(baseURL, "/")+"/admin/status", nil)
	if err != nil {
		return DaemonProbe{}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return DaemonProbe{}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var st DaemonStatus
		if json.NewDecoder(resp.Body).Decode(&st) == nil && st.OK {
			return DaemonProbe{Reachable: true, Status: st}
		}
	}
	// Any HTTP response on :8765 means something is listening (likely an
	// older muse binary that predates /admin/status).
	return DaemonProbe{Reachable: true, Legacy: true}
}

// RequestDaemonShutdown asks a running file MCP daemon to gracefully
// drain in-flight requests and exit via POST /admin/shutdown.
func RequestDaemonShutdown(baseURL, token string) bool {
	if baseURL == "" {
		baseURL = MCPDefaultURL
	}
	if token == "" {
		token = ReadExistingToken()
	}
	if token == "" {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/admin/shutdown", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// DaemonSpawnFunc spawns `muse serve [root]` in the background.
// Injectable for tests.
type DaemonSpawnFunc func(exePath, rootDir string) error

func SpawnFileMCPDaemon(exePath, rootDir string) error {
	args := []string{"serve"}
	if rootDir != "" {
		args = append(args, rootDir)
	}
	return SpawnDetached(exePath, args...)
}

func SpawnDetached(exePath string, args ...string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetachedCmd(cmd)
	if err := cmd.Start(); err != nil {
		// Parent job object may forbid breakaway; retry attached.
		cmd2 := exec.Command(exePath, args...)
		cmd2.Stdin = nil
		cmd2.Stdout = nil
		cmd2.Stderr = nil
		configureDetachedCmd(cmd2)
		clearBreakawayFlag(cmd2)
		return cmd2.Start()
	}
	return nil
}

func CurrentExePath() string {
	dir := cfg.ExeDir()
	cand := filepath.Join(dir, "muse.exe")
	if _, err := os.Stat(cand); err == nil {
		return cand
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return cand
}

// EnsureFileMCPDaemon ensures a background `muse serve` daemon is
// listening on 127.0.0.1:8765 without binding the port in this process.
// When syncRoot is true, an already-running daemon's default root is
// synced to rootDir; when false (e.g. `muse terminal --project`), the
// daemon's default root is left untouched.
func EnsureFileMCPDaemon(rootDir string) (*FileMCPInfo, error) {
	return EnsureFileMCPDaemonWith(rootDir, MCPDefaultURL, CurrentExePath(), SpawnFileMCPDaemon, 5*time.Second, true)
}

func EnsureFileMCPDaemonNoSync(rootDir string) (*FileMCPInfo, error) {
	return EnsureFileMCPDaemonWith(rootDir, MCPDefaultURL, CurrentExePath(), SpawnFileMCPDaemon, 5*time.Second, false)
}

func EnsureFileMCPDaemonWith(rootDir, baseURL, exePath string, spawn DaemonSpawnFunc, timeout time.Duration, syncRoot bool) (*FileMCPInfo, error) {
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	tokPath, tok, err := EnsureServeToken()
	if err != nil {
		return nil, err
	}
	info := &FileMCPInfo{Root: abs, TokenPath: tokPath}

	pr := ProbeFileMCPDetail(baseURL, tok)
	if pr.Reachable {
		if syncRoot {
			SyncServeRootTo(baseURL, tok, abs)
		}
		info.ServeURL = pr.Status.URL
		SetFileMCPState(FileMCPState{
			Attempted: true, Running: true, Daemon: true,
			Root: abs, URL: pr.Status.URL,
		})
		return info, nil
	}

	if spawn == nil {
		spawn = SpawnFileMCPDaemon
	}
	if err := spawn(exePath, abs); err != nil {
		SetFileMCPState(FileMCPState{Attempted: true, Root: abs, Err: err.Error()})
		return info, fmt.Errorf(i18n.T("啟動 file MCP daemon 失敗: %w"), err)
	}

	deadline := time.Now().Add(timeout)
	for {
		pr = ProbeFileMCPDetail(baseURL, tok)
		if pr.Reachable {
			info.ServeURL = pr.Status.URL
			SetFileMCPState(FileMCPState{
				Attempted: true, Running: true, Daemon: true,
				Root: abs, URL: pr.Status.URL,
			})
			return info, nil
		}
		if time.Now().After(deadline) {
			err := fmt.Errorf(i18n.T("file MCP daemon 已啟動但 %s 內未就緒"), timeout)
			SetFileMCPState(FileMCPState{Attempted: true, Root: abs, Err: err.Error()})
			return info, err
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// RestartFileMCPDaemon gracefully shuts down any running file MCP
// daemon, starts a fresh one using exePath, and waits until it answers
// /admin/status.
func RestartFileMCPDaemon(exePath string, run HCRunner, timeout time.Duration) error {
	return RestartFileMCPDaemonWith(MCPDefaultURL, ReadExistingToken(), exePath, run, nil, timeout)
}

func RestartFileMCPDaemonWith(baseURL, token, exePath string, run HCRunner, spawn DaemonSpawnFunc, timeout time.Duration) error {
	pr := ProbeFileMCPDetail(baseURL, token)
	if pr.Reachable && !pr.Legacy {
		_ = RequestDaemonShutdown(baseURL, token)
		waitStop := time.Now().Add(6 * time.Second)
		for time.Now().Before(waitStop) {
			if !ProbeFileMCPDetail(baseURL, token).Reachable {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}

	// Best-effort cleanup of Herdr muse-mcp entry if hc is available.
	if run != nil {
		_, _ = run("kill", MCPDaemonHCName)
	} else if _, err := exec.LookPath("hc"); err == nil {
		_, _ = RunHC("kill", MCPDaemonHCName)
	}

	// If port is still held after graceful shutdown + hc kill, an older
	// process (e.g. pre-decoupling TUI) owns :8765.
	if ProbeFileMCPDetail(baseURL, token).Reachable {
		auditUpdate("restart-mcp skipped: port 8765 still held by legacy process")
		return fmt.Errorf("%w: %s", ErrLegacyPortBusy, i18n.T("port 8765 仍由舊版程序占用，請在 TUI 執行 /restart 釋放"))
	}

	if spawn == nil {
		spawn = SpawnFileMCPDaemon
	}
	if err := spawn(exePath, cfg.CurrentProject()); err != nil {
		auditUpdate(fmt.Sprintf("restart-mcp start failed: %v", err))
		return fmt.Errorf(i18n.T("啟動 file MCP daemon 失敗: %w"), err)
	}

	deadline := time.Now().Add(timeout)
	for {
		pr := ProbeFileMCPDetail(baseURL, token)
		if pr.Reachable {
			auditUpdate(fmt.Sprintf("restart-mcp ok (version=%s pid=%d)", pr.Status.Version, pr.Status.PID))
			return nil
		}
		if time.Now().After(deadline) {
			auditUpdate("restart-mcp timeout waiting /admin/status")
			return fmt.Errorf(i18n.T("file MCP daemon 已啟動但 %s 內未就緒"), timeout)
		}
		time.Sleep(150 * time.Millisecond)
	}
}
