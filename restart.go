package main

// TUI /restart: save unsent draft + active session to a consume-once
// state file beside muse.exe, exit Bubble Tea cleanly, and re-exec
// the updated muse.exe in place in the same terminal.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const restartStateFileName = "muse-restart-state.json"

type restartState struct {
	Input        string   `json:"input,omitempty"`
	MultiLines   []string `json:"multi_lines,omitempty"`
	Project      string   `json:"project,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	SessionTitle string   `json:"session_title,omitempty"`
	HasSession   bool     `json:"has_session,omitempty"`
	SavedAt      int64    `json:"saved_at"`
}

func restartStatePath(dir string) string {
	return filepath.Join(dir, restartStateFileName)
}

// saveRestartState atomically writes st to dir/muse-restart-state.json.
func saveRestartState(dir string, st restartState) error {
	if st.SavedAt == 0 {
		st.SavedAt = time.Now().Unix()
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data := append(b, '\n')
	p := restartStatePath(dir)
	tmp, err := os.CreateTemp(dir, ".muse-restart-*.tmp")
	if err == nil {
		tmpName := tmp.Name()
		_, werr := tmp.Write(data)
		cerr := tmp.Close()
		if werr == nil && cerr == nil {
			_ = os.Chmod(tmpName, 0o600)
			if rerr := os.Rename(tmpName, p); rerr == nil {
				return nil
			}
		}
		_ = os.Remove(tmpName)
	}
	return os.WriteFile(p, data, 0o600)
}

// consumeRestartState reads and immediately removes the restart state
// file. Expired (older than maxAge) or malformed files are ignored.
func consumeRestartState(dir string, maxAge time.Duration) (restartState, bool) {
	p := restartStatePath(dir)
	b, err := os.ReadFile(p)
	if err != nil {
		return restartState{}, false
	}
	_ = os.Remove(p)
	var st restartState
	if err := json.Unmarshal(b, &st); err != nil {
		return restartState{}, false
	}
	if maxAge > 0 && st.SavedAt > 0 {
		age := time.Since(time.Unix(st.SavedAt, 0))
		if age > maxAge || age < -time.Minute {
			return restartState{}, false
		}
	}
	return st, true
}

// reexecMuse launches the updated muse binary in the current terminal
// with inherited stdio and returns its exit code.
func reexecMuse(exePath string, args []string) int {
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintln(os.Stderr, tr("重啟失敗:"), err)
		return 1
	}
	return 0
}

// restartDraftInput returns the unsent single-line input to preserve,
// stripping "/restart" itself if still present in the input buffer.
func restartDraftInput(val string) string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "/restart" || strings.HasPrefix(trimmed, "/restart ") {
		return ""
	}
	return val
}
