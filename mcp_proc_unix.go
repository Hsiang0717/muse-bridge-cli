//go:build !windows

package main

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// procHandle owns the Unix process group id for a spawned command so
// timeout/kill terminates the entire process tree via negative PGID.
type procHandle struct {
	mu   sync.Mutex
	pid  int
	proc *os.Process
}

func prepareProcTree(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func attachProcTree(cmd *exec.Cmd) *procHandle {
	h := &procHandle{}
	if cmd == nil || cmd.Process == nil {
		return h
	}
	h.pid = cmd.Process.Pid
	h.proc = cmd.Process
	return h
}

func (h *procHandle) Kill() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	pid := h.pid
	proc := h.proc
	h.mu.Unlock()

	if pid > 0 {
		if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
			return nil
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err == nil {
			return nil
		}
	}
	if proc != nil {
		return proc.Kill()
	}
	return nil
}

func (h *procHandle) Close() {}
