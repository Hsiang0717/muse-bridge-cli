//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

const (
	createNewProcessGroup  = 0x00000200
	createNoWindow         = 0x08000000
	createBreakawayFromJob = 0x01000000
)

// configureDetachedCmd detaches a background process from the
// parent's console and, critically, from any Windows Job Object
// the parent belongs to. Without CREATE_BREAKAWAY_FROM_JOB, a
// daemon spawned from a muse job (KILL_ON_JOB_CLOSE) dies when
// the job ends — observed 2026-12-21: update shut down the old
// daemon, then the harness killed the whole tree before the new
// daemon came up, leaving file MCP unreachable (502).
func configureDetachedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNewProcessGroup | createNoWindow | createBreakawayFromJob,
		HideWindow:    true,
	}
}

// clearBreakawayFlag is the fallback when the parent job object
// forbids breakaway (CreateProcess fails); retry without it.
func clearBreakawayFlag(cmd *exec.Cmd) {
	if cmd.SysProcAttr != nil {
		cmd.SysProcAttr.CreationFlags &^= createBreakawayFromJob
	}
}

// hideCmdWindow prevents Windows from flashing a transient console
// window when a detached background process spawns CLI tools (cmd,
// hc, tailscale, etc.).
func hideCmdWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	cmd.SysProcAttr.HideWindow = true
}
