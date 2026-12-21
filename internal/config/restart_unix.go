//go:build !windows

package config

import (
	"os"
	"syscall"
)

// execReplace replaces the current process image in place on Unix systems.
// Returns (_, false) if exec fails so the caller can fall back cleanly.
func execReplace(exePath string, args []string) (int, bool) {
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, exePath)
	argv = append(argv, args...)
	if err := syscall.Exec(exePath, argv, os.Environ()); err != nil {
		return 0, false
	}
	return 0, true
}
