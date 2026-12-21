//go:build !windows

package mcp

import (
	"os/exec"
	"syscall"
)

func configureDetachedCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true,
	}
}

func clearBreakawayFlag(cmd *exec.Cmd) {}
