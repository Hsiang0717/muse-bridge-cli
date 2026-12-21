package config

// TUI /restart: save unsent draft + active session to a consume-once
// state file beside muse-config.json, exit Bubble Tea cleanly, and re-exec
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

	"muse/internal/i18n"
)

const RestartStateFileName = "muse-restart-state.json"

type RestartState struct {
	Input        string   `json:"input,omitempty"`
	MultiLines   []string `json:"multi_lines,omitempty"`
	Project      string   `json:"project,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	SessionTitle string   `json:"session_title,omitempty"`
	HasSession   bool     `json:"has_session,omitempty"`
	SavedAt      int64    `json:"saved_at"`
}

func RestartStatePath(dir string) string {
	return filepath.Join(dir, RestartStateFileName)
}

// SaveRestartState atomically writes st to dir/muse-restart-state.json.
func SaveRestartState(dir string, st RestartState) error {
	if st.SavedAt == 0 {
		st.SavedAt = time.Now().Unix()
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data := append(b, '\n')
	p := RestartStatePath(dir)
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

// ConsumeRestartState reads and immediately removes the restart state
// file. Expired (older than maxAge) or malformed files are ignored.
func ConsumeRestartState(dir string, maxAge time.Duration) (RestartState, bool) {
	p := RestartStatePath(dir)
	b, err := os.ReadFile(p)
	if err != nil {
		return RestartState{}, false
	}
	_ = os.Remove(p)
	var st RestartState
	if err := json.Unmarshal(b, &st); err != nil {
		return RestartState{}, false
	}
	if maxAge > 0 && st.SavedAt > 0 {
		age := time.Since(time.Unix(st.SavedAt, 0))
		if age > maxAge || age < -time.Minute {
			return RestartState{}, false
		}
	}
	return st, true
}

// ReexecMuse launches the updated muse binary in the current terminal
// with inherited stdio and returns its exit code.
func ReexecMuse(exePath string, args []string) int {
	cmd := exec.Command(exePath, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintln(os.Stderr, i18n.T("重啟失敗:"), err)
		return 1
	}
	return 0
}

// RestartDraftInput returns the unsent single-line input to preserve,
// stripping "/restart" itself if still present in the input buffer.
func RestartDraftInput(val string) string {
	trimmed := strings.TrimSpace(val)
	if trimmed == "/restart" || strings.HasPrefix(trimmed, "/restart ") {
		return ""
	}
	return val
}
