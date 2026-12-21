package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

// Daemon watchdog: after `muse update --restart-terminal`, the
// daemon + hc terminal restart is delegated to a detached helper
// process. Doing it inline is unsafe when update itself runs
// inside a muse job: shutting down the old daemon makes the job
// harness terminate the whole process tree, killing update
// before it can spawn the new daemon (observed three times on
// 2026-12-21, file MCP left unreachable with 502). The helper is
// spawned breakaway-from-job (see configureDetachedCmd), waits
// for the update process to exit, then restarts daemon and
// terminal with retries and audit logging.

const RestartHelperArg = "__restart-after-update"

func SpawnRestartHelper(name string) error {
	exe := filepath.Join(cfg.ExeDir(), "muse.exe")
	return SpawnDetached(exe, RestartHelperArg, name)
}

func CmdRestartHelper(args []string) int {
	name := "muse"
	if len(args) > 0 && args[0] != "" {
		name = args[0]
	}
	exe := filepath.Join(cfg.ExeDir(), "muse.exe")
	// Let the update process (and its job) finish first.
	time.Sleep(800 * time.Millisecond)
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if err := RestartFileMCPDaemon(exe, nil, 15*time.Second); err != nil {
			lastErr = err
			auditUpdate(fmt.Sprintf("watchdog restart-mcp attempt %d failed: %v", attempt, err))
			time.Sleep(2 * time.Second)
			continue
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		auditUpdate(fmt.Sprintf("watchdog restart-mcp giving up: %v", lastErr))
		fmt.Fprintln(os.Stderr, i18n.T("file MCP daemon 重啟失敗:"), lastErr)
	}
	if err := RestartTerminal(name, exe, nil, 60*time.Second); err != nil {
		auditUpdate(fmt.Sprintf("watchdog restart-terminal failed: %v", err))
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	auditUpdate("watchdog restart complete")
	return 0
}

// CmdAutostart manages logon autostart of the file MCP daemon so
// Muse can reach this machine after boot without the TUI open.
func CmdAutostart(args []string) int {
	action := "status"
	if len(args) > 0 {
		action = args[0]
	}
	exe := filepath.Join(cfg.ExeDir(), "muse.exe")
	switch action {
	case "on":
		if err := setAutostart(exe, true); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		fmt.Println(i18n.T("開機自啟已開啟（登入後自動啟動 file MCP daemon）。"))
	case "off":
		if err := setAutostart(exe, false); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		fmt.Println(i18n.T("開機自啟已關閉。"))
	case "status":
		on, err := autostartEnabled()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		if on {
			fmt.Println(i18n.T("開機自啟: 開"))
		} else {
			fmt.Println(i18n.T("開機自啟: 關"))
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: muse autostart [on|off|status]")
		return 2
	}
	return 0
}
