//go:build !windows

package config

import "os/exec"

// HideCmdWindow is a no-op on non-Windows platforms.
func HideCmdWindow(cmd *exec.Cmd) {}
