package main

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
)

const (
	mcpDaemonHCName = "muse-mcp"
	mcpDefaultURL   = "http://127.0.0.1:8765"
)

var errLegacyPortBusy = errors.New("port 8765 仍由舊版程序占用，請在 TUI 執行 /restart 釋放")

type daemonStatus struct {
	OK      bool   `json:"ok"`
	Root    string `json:"root"`
	Version string `json:"version"`
	PID     int    `json:"pid"`
	URL     string `json:"url"`
}

type daemonProbe struct {
	Reachable bool
	Legacy    bool // HTTP responded (e.g. 404/401) from an older muse without /admin/status
	Status    daemonStatus
}

// probeFileMCPDetail checks whether a file MCP server is listening at
// baseURL (default http://127.0.0.1:8765). Distinguishes a modern
// daemon (200 on /admin/status), a legacy muse binary (404 on
// /admin/status), and nothing listening (connection refused).
func probeFileMCPDetail(baseURL, token string) daemonProbe {
	if baseURL == "" {
		baseURL = mcpDefaultURL
	}
	if token == "" {
		token = readExistingToken()
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(baseURL, "/")+"/admin/status", nil)
	if err != nil {
		return daemonProbe{}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return daemonProbe{}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var st daemonStatus
		if json.NewDecoder(resp.Body).Decode(&st) == nil && st.OK {
			return daemonProbe{Reachable: true, Status: st}
		}
	}
	// Any HTTP response on :8765 means something is listening (likely an
	// older muse binary that predates /admin/status).
	return daemonProbe{Reachable: true, Legacy: true}
}

// requestDaemonShutdown asks a running file MCP daemon to gracefully
// drain in-flight requests and exit via POST /admin/shutdown.
func requestDaemonShutdown(baseURL, token string) bool {
	if baseURL == "" {
		baseURL = mcpDefaultURL
	}
	if token == "" {
		token = readExistingToken()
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

// daemonSpawnFunc spawns `muse serve [root]` in the background.
// Injectable for tests.
type daemonSpawnFunc func(exePath, rootDir string) error

func spawnFileMCPDaemon(exePath, rootDir string) error {
	args := []string{"serve"}
	if rootDir != "" {
		args = append(args, rootDir)
	}
	if _, err := exec.LookPath("hc"); err == nil {
		hcArgs := append([]string{"run", "--bg", "--name", mcpDaemonHCName, exePath}, args...)
		if _, err := runHC(hcArgs...); err == nil {
			return nil
		}
	}
	return spawnDetached(exePath, args...)
}

func spawnDetached(exePath string, args ...string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetachedCmd(cmd)
	return cmd.Start()
}

func currentExePath() string {
	dir := exeDir()
	cand := filepath.Join(dir, "muse.exe")
	if _, err := os.Stat(cand); err == nil {
		return cand
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return cand
}

// ensureFileMCPDaemon ensures a background `muse serve` daemon is
// listening on 127.0.0.1:8765 without binding the port in this process.
// When syncRoot is true, an already-running daemon's default root is
// synced to rootDir; when false (e.g. `muse terminal --project`), the
// daemon's default root is left untouched.
func ensureFileMCPDaemon(rootDir string) (*fileMCPInfo, error) {
	return ensureFileMCPDaemonWith(rootDir, mcpDefaultURL, currentExePath(), spawnFileMCPDaemon, 5*time.Second, true)
}

func ensureFileMCPDaemonNoSync(rootDir string) (*fileMCPInfo, error) {
	return ensureFileMCPDaemonWith(rootDir, mcpDefaultURL, currentExePath(), spawnFileMCPDaemon, 5*time.Second, false)
}

func ensureFileMCPDaemonWith(rootDir, baseURL, exePath string, spawn daemonSpawnFunc, timeout time.Duration, syncRoot bool) (*fileMCPInfo, error) {
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	tokPath, tok, err := ensureServeToken()
	if err != nil {
		return nil, err
	}
	info := &fileMCPInfo{Root: abs, TokenPath: tokPath}

	pr := probeFileMCPDetail(baseURL, tok)
	if pr.Reachable {
		if syncRoot {
			syncServeRootTo(baseURL, tok, abs)
		}
		info.ServeURL = pr.Status.URL
		setFileMCPState(fileMCPState{
			Attempted: true, Running: true, Daemon: true,
			Root: abs, URL: pr.Status.URL,
		})
		return info, nil
	}

	if spawn == nil {
		spawn = spawnFileMCPDaemon
	}
	if err := spawn(exePath, abs); err != nil {
		setFileMCPState(fileMCPState{Attempted: true, Root: abs, Err: err.Error()})
		return info, fmt.Errorf("啟動 file MCP daemon 失敗: %w", err)
	}

	deadline := time.Now().Add(timeout)
	for {
		pr = probeFileMCPDetail(baseURL, tok)
		if pr.Reachable {
			info.ServeURL = pr.Status.URL
			setFileMCPState(fileMCPState{
				Attempted: true, Running: true, Daemon: true,
				Root: abs, URL: pr.Status.URL,
			})
			return info, nil
		}
		if time.Now().After(deadline) {
			err := fmt.Errorf("file MCP daemon 已啟動但 %s 內未就緒", timeout)
			setFileMCPState(fileMCPState{Attempted: true, Root: abs, Err: err.Error()})
			return info, err
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// restartFileMCPDaemon gracefully shuts down any running file MCP
// daemon, starts a fresh one using exePath, and waits until it answers
// /admin/status.
func restartFileMCPDaemon(exePath string, run hcRunner, timeout time.Duration) error {
	return restartFileMCPDaemonWith(mcpDefaultURL, readExistingToken(), exePath, run, nil, timeout)
}

func restartFileMCPDaemonWith(baseURL, token, exePath string, run hcRunner, spawn daemonSpawnFunc, timeout time.Duration) error {
	pr := probeFileMCPDetail(baseURL, token)
	if pr.Reachable && !pr.Legacy {
		_ = requestDaemonShutdown(baseURL, token)
		waitStop := time.Now().Add(6 * time.Second)
		for time.Now().Before(waitStop) {
			if !probeFileMCPDetail(baseURL, token).Reachable {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}

	// Best-effort cleanup of Herdr muse-mcp entry if hc is available.
	if run != nil {
		_, _ = run("kill", mcpDaemonHCName)
	} else if _, err := exec.LookPath("hc"); err == nil {
		_, _ = runHC("kill", mcpDaemonHCName)
	}

	// If port is still held after graceful shutdown + hc kill, an older
	// process (e.g. pre-decoupling TUI) owns :8765.
	if probeFileMCPDetail(baseURL, token).Reachable {
		auditUpdate("restart-mcp skipped: port 8765 still held by legacy process")
		return errLegacyPortBusy
	}

	if spawn == nil {
		if run != nil {
			spawn = func(exe, root string) error {
				args := []string{"run", "--bg", "--name", mcpDaemonHCName, exe, "serve"}
				if root != "" {
					args = append(args, root)
				}
				_, err := run(args...)
				return err
			}
		} else {
			spawn = spawnFileMCPDaemon
		}
	}
	if err := spawn(exePath, currentProject()); err != nil {
		auditUpdate(fmt.Sprintf("restart-mcp start failed: %v", err))
		return fmt.Errorf("啟動 file MCP daemon 失敗: %w", err)
	}

	deadline := time.Now().Add(timeout)
	for {
		pr := probeFileMCPDetail(baseURL, token)
		if pr.Reachable {
			auditUpdate(fmt.Sprintf("restart-mcp ok (version=%s pid=%d)", pr.Status.Version, pr.Status.PID))
			return nil
		}
		if time.Now().After(deadline) {
			auditUpdate("restart-mcp timeout waiting /admin/status")
			return fmt.Errorf("file MCP daemon 已啟動但 %s 內未就緒", timeout)
		}
		time.Sleep(150 * time.Millisecond)
	}
}
