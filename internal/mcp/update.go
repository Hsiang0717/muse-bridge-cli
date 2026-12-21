package mcp

// Auto-update + restart: cloud Muse can replace the local exe and
// restart the Herdr terminal without manual steps, safely.
//
//	muse update <new-exe> [--restart-terminal]
//	muse restart-terminal [--name muse]
//
// Safety rules:
//   - The new exe must prove itself (`version` runs and parses)
//     before anything is touched, and again after installation.
//   - The running exe is renamed to muse.old.exe, never deleted:
//     on Windows a running image can be renamed but not overwritten,
//     and the old process keeps running from the renamed file.
//   - A copy of the old exe is archived to _archive/muse-<ver>.exe
//     before the swap; any failure after the rename rolls back.
//   - Only the exe (and muse-version.txt) is touched. Cookies,
//     config, token and the browser profile beside the exe survive.
//   - The user's TUI is never killed: it notices the newer on-disk
//     version (muse-version.txt) and shows a banner instead.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

const VersionFileName = "muse-version.txt"

// VersionRunner runs `<exe> version` and returns the parsed version.
// Injectable for tests.
type VersionRunner func(exePath string) (string, error)

func RunExeVersion(exePath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exePath, "version")
	cfg.HideCmdWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf(i18n.T("%s version 執行失敗: %v（%s）"),
			filepath.Base(exePath), err, strings.TrimSpace(string(out)))
	}
	return ParseVersionOutput(string(out))
}

// ParseVersionOutput extracts X from "muse X".
func ParseVersionOutput(out string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) != 2 || fields[0] != "muse" || fields[1] == "" {
		return "", fmt.Errorf(i18n.T("version 輸出無法解析: %q"), strings.TrimSpace(out))
	}
	return fields[1], nil
}

// DiskVersion reads muse-version.txt beside the exe ("" if absent).
func DiskVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, VersionFileName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// WriteDiskVersion atomically records the installed version.
func WriteDiskVersion(dir, version string) error {
	tmp := filepath.Join(dir, VersionFileName+".tmp")
	if err := os.WriteFile(tmp, []byte(version+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, VersionFileName))
}

// UpdateBannerText is the TUI notice when a newer exe is on disk
// than the one running. Empty when versions match or the running
// build is an unstamped dev build.
func UpdateBannerText(running, onDisk string) string {
	if onDisk == "" || running == "" || running == "dev" || onDisk == running {
		return ""
	}
	return fmt.Sprintf(i18n.T("新版 %s 已部署（目前執行 %s），輸入 /restart 重開 TUI 生效"), onDisk, running)
}

type UpdateResult struct {
	OldVersion string
	NewVersion string
	BackupPath string // _archive copy of the old exe
	OldExePath string // muse.old.exe (still-running image)
}

// PerformUpdate swaps dir/muse.exe for newExePath. runningVersion is
// this process's buildVersion (used for the backup name when no
// version file exists yet). On any failure after the rename it
// rolls back to the old exe and version file.
func PerformUpdate(dir, newExePath, runningVersion string, run VersionRunner) (UpdateResult, error) {
	var res UpdateResult
	if run == nil {
		run = RunExeVersion
	}
	newAbs, err := filepath.Abs(newExePath)
	if err != nil {
		return res, err
	}
	current := filepath.Join(dir, "muse.exe")
	if cfg.SamePath(newAbs, current) {
		return res, errors.New(i18n.T("新 exe 不能是目前的 muse.exe 本身"))
	}
	if info, err := os.Stat(newAbs); err != nil {
		return res, fmt.Errorf(i18n.T("找不到新 exe: %w"), err)
	} else if info.IsDir() || info.Size() == 0 {
		return res, fmt.Errorf(i18n.T("新 exe 不是有效檔案: %s"), newAbs)
	}
	// Prove the new exe before touching anything.
	newVersion, err := run(newAbs)
	if err != nil {
		auditUpdate(fmt.Sprintf("update refused: %v", err))
		return res, fmt.Errorf(i18n.T("新 exe 驗證失敗，未做任何變更: %w"), err)
	}
	res.NewVersion = newVersion

	oldVersion := DiskVersion(dir)
	if oldVersion == "" {
		oldVersion = runningVersion
	}
	if oldVersion == "" {
		oldVersion = "unknown"
	}
	res.OldVersion = oldVersion
	prevVersionFile := DiskVersion(dir)

	// Archive a copy of the current exe first (rollback source that
	// survives even if muse.old.exe is later cleaned up).
	if _, err := os.Stat(current); err == nil {
		archiveDir := filepath.Join(dir, "_archive")
		if err := os.MkdirAll(archiveDir, 0o755); err != nil {
			return res, err
		}
		backup := uniquePath(filepath.Join(archiveDir, "muse-"+oldVersion+".exe"))
		if err := copyFile(current, backup); err != nil {
			return res, fmt.Errorf(i18n.T("備份舊 exe 失敗，未做任何變更: %w"), err)
		}
		res.BackupPath = backup
	}

	// Rename the running image out of the way (allowed on Windows),
	// then move the new exe into place.
	oldExe := filepath.Join(dir, "muse.old.exe")
	if _, err := os.Stat(oldExe); err == nil {
		// Previous update's image: archive it aside; if it is still
		// running and cannot move, use a timestamped name instead.
		aside := uniquePath(filepath.Join(dir, "_archive",
			"muse-old-"+time.Now().Format("20060102-150405")+".exe"))
		if err := os.MkdirAll(filepath.Dir(aside), 0o755); err != nil || os.Rename(oldExe, aside) != nil {
			oldExe = filepath.Join(dir,
				"muse.old-"+time.Now().Format("20060102-150405")+".exe")
		}
	}
	renamed := false
	if _, err := os.Stat(current); err == nil {
		if err := os.Rename(current, oldExe); err != nil {
			return res, fmt.Errorf(i18n.T("重新命名目前 exe 失敗，未做任何變更: %w"), err)
		}
		renamed = true
		res.OldExePath = oldExe
	}
	rollback := func(cause error) (UpdateResult, error) {
		// Remove the half-installed new exe, restore the old image
		// and the previous version file.
		failed := uniquePath(filepath.Join(dir, "_archive",
			"muse-failed-"+newVersion+".exe"))
		_ = os.MkdirAll(filepath.Dir(failed), 0o755)
		if err := os.Rename(current, failed); err != nil {
			_ = os.Remove(current)
		}
		if renamed {
			if err := os.Rename(oldExe, current); err != nil {
				auditUpdate(fmt.Sprintf("update %s -> %s FAILED and rollback rename failed: %v (cause: %v)",
					oldVersion, newVersion, err, cause))
				return res, fmt.Errorf(i18n.T("更新失敗且回滾失敗（舊 exe 在 %s）: %w"), oldExe, cause)
			}
		}
		if prevVersionFile != "" {
			_ = WriteDiskVersion(dir, prevVersionFile)
		} else {
			_ = os.Remove(filepath.Join(dir, VersionFileName))
		}
		auditUpdate(fmt.Sprintf("update %s -> %s failed, rolled back: %v",
			oldVersion, newVersion, cause))
		return res, fmt.Errorf(i18n.T("更新失敗，已回滾到 %s: %w"), oldVersion, cause)
	}

	if err := moveFile(newAbs, current); err != nil {
		return rollback(err)
	}
	if err := WriteDiskVersion(dir, newVersion); err != nil {
		return rollback(err)
	}
	// Prove the installed exe, not just the downloaded one.
	installed, err := run(current)
	if err != nil {
		return rollback(err)
	}
	if installed != newVersion {
		return rollback(fmt.Errorf(i18n.T("安裝後版本 %s 與預期 %s 不符"), installed, newVersion))
	}
	auditUpdate(fmt.Sprintf("update %s -> %s ok (backup %s)",
		oldVersion, newVersion, filepath.Base(res.BackupPath)))
	return res, nil
}

// uniquePath returns path, or path with a timestamp suffix if taken.
func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	return base + "-" + time.Now().Format("20060102-150405") + ext
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// moveFile renames, falling back to copy+remove across volumes.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyFile(src, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

// auditUpdate appends one line to muse-audit.log beside the exe.
func auditUpdate(detail string) {
	auditMu.Lock()
	defer auditMu.Unlock()
	f, err := os.OpenFile(filepath.Join(cfg.EnsureMuseHomeDir(), "muse-audit.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s update %s\n", time.Now().Format(time.RFC3339),
		strings.ReplaceAll(detail, "\n", " "))
}

// --- restart-terminal ---

// HCRunner runs `hc <args...>` and returns combined output.
// Injectable for tests.
type HCRunner func(args ...string) (string, error)

func RunHC(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "hc", args...)
	cfg.HideCmdWindow(cmd)
	// Strip HC_TERMINAL_ID so restarted top-level terminals (e.g.
	// `muse`) do not appear nested under the caller agent in Herdr.
	cmd.Env = EnvWithout(os.Environ(), "HC_TERMINAL_ID")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func EnvWithout(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if len(kv) >= len(prefix) && strings.EqualFold(kv[:len(prefix)], prefix) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// RestartTerminal kills the hc terminal `name` (if any), starts a
// fresh one running exePath terminal, and polls `hc read` until
// <<<MUSE-READY>>> appears or the timeout passes.
func RestartTerminal(name, exePath string, run HCRunner, timeout time.Duration) error {
	if run == nil {
		run = RunHC
	}
	if name == "" {
		name = "muse"
	}
	// Kill is best-effort: no terminal yet is fine.
	_, _ = run("kill", name)
	out, err := run("run", "--bg", "--name", name, exePath, "terminal")
	if err != nil {
		auditUpdate(fmt.Sprintf("restart-terminal %s start failed: %v (%s)",
			name, err, strings.TrimSpace(out)))
		return fmt.Errorf(i18n.T("啟動 hc terminal %s 失敗: %v（%s）"),
			name, err, strings.TrimSpace(out))
	}
	deadline := time.Now().Add(timeout)
	for {
		out, err := run("read", name, "--lines", "20")
		if err == nil && strings.Contains(out, "<<<MUSE-READY>>>") {
			auditUpdate(fmt.Sprintf("restart-terminal %s ready", name))
			return nil
		}
		if time.Now().After(deadline) {
			auditUpdate(fmt.Sprintf("restart-terminal %s timeout waiting READY", name))
			return fmt.Errorf(i18n.T("hc terminal %s 已啟動但 %s 內未出現 READY（最後輸出: %s）"),
				name, timeout, strings.TrimSpace(out))
		}
		time.Sleep(time.Second)
	}
}

func CmdUpdate(args []string) int {
	var newExe string
	restart := false
	name := "muse"
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--restart-terminal":
			restart = true
		case args[i] == "--name" && i+1 < len(args):
			name = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--"):
			fmt.Fprintln(os.Stderr, "usage: muse update <new-exe> [--restart-terminal] [--name muse]")
			return 2
		case newExe == "":
			newExe = args[i]
		default:
			fmt.Fprintln(os.Stderr, "usage: muse update <new-exe> [--restart-terminal] [--name muse]")
			return 2
		}
	}
	if newExe == "" {
		fmt.Fprintln(os.Stderr, "usage: muse update <new-exe> [--restart-terminal] [--name muse]")
		return 2
	}
	dir := cfg.ExeDir()
	res, err := PerformUpdate(dir, newExe, cfg.BuildVersion, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Printf(i18n.T("更新完成: %s -> %s\n"), res.OldVersion, res.NewVersion)
	if res.BackupPath != "" {
		fmt.Println(i18n.T("舊版備份:"), res.BackupPath)
	}
	fmt.Println(i18n.T("執行中的舊程序不受影響；TUI 重開後使用新版。"))
	if restart {
		// Delegate to a detached watchdog helper: restarting the
		// daemon inline gets this process killed when update runs
		// inside a muse job (see watchdog.go).
		if err := SpawnRestartHelper(name); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T("file MCP daemon 重啟失敗:"), err)
			return 1
		}
		fmt.Println(i18n.T("file MCP daemon 與 hc terminal 將由 watchdog 用新版重啟。"))
	}
	return 0
}

func CmdRestartTerminal(args []string) int {
	name := "muse"
	for i := 0; i < len(args); i++ {
		if args[i] == "--name" && i+1 < len(args) {
			name = args[i+1]
			i++
		} else {
			fmt.Fprintln(os.Stderr, "usage: muse restart-terminal [--name muse]")
			return 2
		}
	}
	exe := filepath.Join(cfg.ExeDir(), "muse.exe")
	if err := RestartTerminal(name, exe, nil, 60*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Printf(i18n.T("hc terminal %s 已重啟並 READY（%s）。\n"), name, exe)
	return 0
}
