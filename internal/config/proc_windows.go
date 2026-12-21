//go:build windows

package config

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// HideCmdWindow prevents Windows from flashing a transient console
// window when a detached background process spawns CLI tools (cmd,
// hc, tailscale, etc.).
func HideCmdWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	cmd.SysProcAttr.HideWindow = true
}
