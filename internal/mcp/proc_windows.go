//go:build windows

package mcp

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	cfg "muse/internal/config"
)

// procHandle owns the Windows Job Object attached to a spawned command so
// timeout/kill/daemon-exit terminates the entire process tree cleanly.
type procHandle struct {
	mu   sync.Mutex
	pid  int
	proc *os.Process
	job  windows.Handle
}

func prepareProcTree(cmd *exec.Cmd) {
	cfg.HideCmdWindow(cmd)
}

func attachProcTree(cmd *exec.Cmd) *procHandle {
	h := &procHandle{}
	if cmd == nil || cmd.Process == nil {
		return h
	}
	h.pid = cmd.Process.Pid
	h.proc = cmd.Process

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return h
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return h
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(h.pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return h
	}
	err = windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if err != nil {
		// Process may have already exited or run under a restricted nested job;
		// Kill() will fall back to taskkill /T /F.
		_ = windows.CloseHandle(job)
		return h
	}
	h.job = job
	return h
}

func (h *procHandle) Kill() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	job := h.job
	h.job = 0
	pid := h.pid
	proc := h.proc
	h.mu.Unlock()

	if job != 0 {
		err := windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
		if err == nil {
			return nil
		}
	}
	// Fallback: taskkill /PID <pid> /T /F covers trees when Job Object
	// attachment was unavailable (e.g., restricted nested job).
	if pid > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tk := exec.CommandContext(ctx, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
		cfg.HideCmdWindow(tk)
		if err := tk.Run(); err == nil {
			return nil
		}
	}
	if proc != nil {
		return proc.Kill()
	}
	return nil
}

func (h *procHandle) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	job := h.job
	h.job = 0
	h.mu.Unlock()
	if job != 0 {
		_ = windows.CloseHandle(job)
	}
}
