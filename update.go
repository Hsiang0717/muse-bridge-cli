package main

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
)

const versionFileName = "muse-version.txt"

// versionRunner runs `<exe> version` and returns the parsed version.
// Injectable for tests.
type versionRunner func(exePath string) (string, error)

func runExeVersion(exePath string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exePath, "version")
	hideCmdWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf(tr("%s version 執行失敗: %v（%s）"),
			filepath.Base(exePath), err, strings.TrimSpace(string(out)))
	}
	return parseVersionOutput(string(out))
}

// parseVersionOutput extracts X from "muse X".
func parseVersionOutput(out string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) != 2 || fields[0] != "muse" || fields[1] == "" {
		return "", fmt.Errorf(tr("version 輸出無法解析: %q"), strings.TrimSpace(out))
	}
	return fields[1], nil
}

// diskVersion reads muse-version.txt beside the exe ("" if absent).
func diskVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, versionFileName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// writeDiskVersion atomically records the installed version.
func writeDiskVersion(dir, version string) error {
	tmp := filepath.Join(dir, versionFileName+".tmp")
	if err := os.WriteFile(tmp, []byte(version+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, versionFileName))
}

// updateBannerText is the TUI notice when a newer exe is on disk
// than the one running. Empty when versions match or the running
// build is an unstamped dev build.
func updateBannerText(running, onDisk string) string {
	if onDisk == "" || running == "" || running == "dev" || onDisk == running {
		return ""
	}
	return fmt.Sprintf(tr("新版 %s 已部署（目前執行 %s），輸入 /restart 重開 TUI 生效"), onDisk, running)
}

type updateResult struct {
	OldVersion string
	NewVersion string
	BackupPath string // _archive copy of the old exe
	OldExePath string // muse.old.exe (still-running image)
}

// performUpdate swaps dir/muse.exe for newExePath. runningVersion is
// this process's buildVersion (used for the backup name when no
// version file exists yet). On any failure after the rename it
// rolls back to the old exe and version file.
func performUpdate(dir, newExePath, runningVersion string, run versionRunner) (updateResult, error) {
	var res updateResult
	if run == nil {
		run = runExeVersion
	}
	newAbs, err := filepath.Abs(newExePath)
	if err != nil {
		return res, err
	}
	current := filepath.Join(dir, "muse.exe")
	if samePath(newAbs, current) {
		return res, errors.New(tr("新 exe 不能是目前的 muse.exe 本身"))
	}
	if info, err := os.Stat(newAbs); err != nil {
		return res, fmt.Errorf(tr("找不到新 exe: %w"), err)
	} else if info.IsDir() || info.Size() == 0 {
		return res, fmt.Errorf(tr("新 exe 不是有效檔案: %s"), newAbs)
	}
	// Prove the new exe before touching anything.
	newVersion, err := run(newAbs)
	if err != nil {
		auditUpdate(fmt.Sprintf("update refused: %v", err))
		return res, fmt.Errorf(tr("新 exe 驗證失敗，未做任何變更: %w"), err)
	}
	res.NewVersion = newVersion

	oldVersion := diskVersion(dir)
	if oldVersion == "" {
		oldVersion = runningVersion
	}
	if oldVersion == "" {
		oldVersion = "unknown"
	}
	res.OldVersion = oldVersion
	prevVersionFile := diskVersion(dir)

	// Archive a copy of the current exe first (rollback source that
	// survives even if muse.old.exe is later cleaned up).
	if _, err := os.Stat(current); err == nil {
		archiveDir := filepath.Join(dir, "_archive")
		if err := os.MkdirAll(archiveDir, 0o755); err != nil {
			return res, err
		}
		backup := uniquePath(filepath.Join(archiveDir, "muse-"+oldVersion+".exe"))
		if err := copyFile(current, backup); err != nil {
			return res, fmt.Errorf(tr("備份舊 exe 失敗，未做任何變更: %w"), err)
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
			return res, fmt.Errorf(tr("重新命名目前 exe 失敗，未做任何變更: %w"), err)
		}
		renamed = true
		res.OldExePath = oldExe
	}
	rollback := func(cause error) (updateResult, error) {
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
				return res, fmt.Errorf(tr("更新失敗且回滾失敗（舊 exe 在 %s）: %w"), oldExe, cause)
			}
		}
		if prevVersionFile != "" {
			_ = writeDiskVersion(dir, prevVersionFile)
		} else {
			_ = os.Remove(filepath.Join(dir, versionFileName))
		}
		auditUpdate(fmt.Sprintf("update %s -> %s failed, rolled back: %v",
			oldVersion, newVersion, cause))
		return res, fmt.Errorf(tr("更新失敗，已回滾到 %s: %w"), oldVersion, cause)
	}

	if err := moveFile(newAbs, current); err != nil {
		return rollback(err)
	}
	if err := writeDiskVersion(dir, newVersion); err != nil {
		return rollback(err)
	}
	// Prove the installed exe, not just the downloaded one.
	installed, err := run(current)
	if err != nil {
		return rollback(err)
	}
	if installed != newVersion {
		return rollback(fmt.Errorf(tr("安裝後版本 %s 與預期 %s 不符"), installed, newVersion))
	}
	auditUpdate(fmt.Sprintf("update %s -> %s ok (backup %s)",
		oldVersion, newVersion, filepath.Base(res.BackupPath)))
	return res, nil
}

func samePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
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
	f, err := os.OpenFile(filepath.Join(ensureMuseHomeDir(), "muse-audit.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s update %s\n", time.Now().Format(time.RFC3339),
		strings.ReplaceAll(detail, "\n", " "))
}

// --- restart-terminal ---

// hcRunner runs `hc <args...>` and returns combined output.
// Injectable for tests.
type hcRunner func(args ...string) (string, error)

func runHC(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "hc", args...)
	hideCmdWindow(cmd)
	// Strip HC_TERMINAL_ID so restarted top-level terminals (e.g.
	// `muse`) do not appear nested under the caller agent in Herdr.
	cmd.Env = envWithout(os.Environ(), "HC_TERMINAL_ID")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func envWithout(env []string, key string) []string {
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

// restartTerminal kills the hc terminal `name` (if any), starts a
// fresh one running exePath terminal, and polls `hc read` until
// <<<MUSE-READY>>> appears or the timeout passes.
func restartTerminal(name, exePath string, run hcRunner, timeout time.Duration) error {
	if run == nil {
		run = runHC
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
		return fmt.Errorf(tr("啟動 hc terminal %s 失敗: %v（%s）"),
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
			return fmt.Errorf(tr("hc terminal %s 已啟動但 %s 內未出現 READY（最後輸出: %s）"),
				name, timeout, strings.TrimSpace(out))
		}
		time.Sleep(time.Second)
	}
}

func cmdUpdate(args []string) int {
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
	dir := exeDir()
	res, err := performUpdate(dir, newExe, buildVersion, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Printf(tr("更新完成: %s -> %s\n"), res.OldVersion, res.NewVersion)
	if res.BackupPath != "" {
		fmt.Println(tr("舊版備份:"), res.BackupPath)
	}
	fmt.Println(tr("執行中的舊程序不受影響；TUI 重開後使用新版。"))
	if restart {
		exe := filepath.Join(dir, "muse.exe")
		if err := restartFileMCPDaemon(exe, nil, 15*time.Second); err != nil {
			if errors.Is(err, errLegacyPortBusy) {
				fmt.Fprintln(os.Stderr, tr("注意:"), err)
			} else {
				fmt.Fprintln(os.Stderr, tr("file MCP daemon 重啟失敗:"), err)
			}
		} else {
			fmt.Println(tr("file MCP daemon 已用新版重啟（127.0.0.1:8765）。"))
		}
		if err := restartTerminal(name, exe, nil, 60*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		fmt.Printf(tr("hc terminal %s 已用新版重啟並 READY。\n"), name)
	}
	return 0
}

func cmdRestartTerminal(args []string) int {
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
	exe := filepath.Join(exeDir(), "muse.exe")
	if err := restartTerminal(name, exe, nil, 60*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Printf(tr("hc terminal %s 已重啟並 READY（%s）。\n"), name, exe)
	return 0
}
