//go:build !windows

package main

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

func hideCmdWindow(cmd *exec.Cmd) {}
