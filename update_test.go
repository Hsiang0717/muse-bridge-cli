package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeVersionRunner maps file content -> version: test exes contain
// their version string, or "BROKEN" to fail verification.
func fakeVersionRunner(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "BROKEN" || v == "" {
		return "", errors.New("cannot run")
	}
	return v, nil
}

func writeFakeExe(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestPerformUpdateSuccess(t *testing.T) {
	dir := t.TempDir()
	writeFakeExe(t, filepath.Join(dir, "muse.exe"), "aaa111")
	writeFakeExe(t, filepath.Join(dir, "cookies.txt"), "secret-cookies")
	writeFakeExe(t, filepath.Join(dir, "muse-config.json"), "{}")
	if err := writeDiskVersion(dir, "aaa111"); err != nil {
		t.Fatal(err)
	}
	newExe := filepath.Join(dir, "muse.new.exe")
	writeFakeExe(t, newExe, "bbb222")

	res, err := performUpdate(dir, newExe, "aaa111", fakeVersionRunner)
	if err != nil {
		t.Fatal(err)
	}
	if res.OldVersion != "aaa111" || res.NewVersion != "bbb222" {
		t.Fatalf("versions = %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "muse.exe")); string(got) != "bbb222" {
		t.Fatalf("installed exe = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "muse.old.exe")); string(got) != "aaa111" {
		t.Fatalf("old exe = %q", got)
	}
	if got, _ := os.ReadFile(res.BackupPath); string(got) != "aaa111" {
		t.Fatalf("backup = %q (%s)", got, res.BackupPath)
	}
	if !strings.Contains(res.BackupPath, filepath.Join("_archive", "muse-aaa111")) {
		t.Fatalf("backup path = %s", res.BackupPath)
	}
	if dv := diskVersion(dir); dv != "bbb222" {
		t.Fatalf("disk version = %q", dv)
	}
	// Neighbour state untouched; downloaded exe consumed.
	if got, _ := os.ReadFile(filepath.Join(dir, "cookies.txt")); string(got) != "secret-cookies" {
		t.Fatal("cookies modified")
	}
	if _, err := os.Stat(newExe); !os.IsNotExist(err) {
		t.Fatal("new exe should have been moved into place")
	}
}

func TestPerformUpdateRefusesBrokenNewExe(t *testing.T) {
	dir := t.TempDir()
	writeFakeExe(t, filepath.Join(dir, "muse.exe"), "aaa111")
	newExe := filepath.Join(dir, "muse.new.exe")
	writeFakeExe(t, newExe, "BROKEN")

	if _, err := performUpdate(dir, newExe, "aaa111", fakeVersionRunner); err == nil {
		t.Fatal("expected refusal")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "muse.exe")); string(got) != "aaa111" {
		t.Fatalf("current exe changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "muse.old.exe")); !os.IsNotExist(err) {
		t.Fatal("nothing should have been renamed")
	}
	if dv := diskVersion(dir); dv != "" {
		t.Fatalf("version file written on refusal: %q", dv)
	}
}

func TestPerformUpdateRollsBackWhenInstalledFails(t *testing.T) {
	dir := t.TempDir()
	writeFakeExe(t, filepath.Join(dir, "muse.exe"), "aaa111")
	if err := writeDiskVersion(dir, "aaa111"); err != nil {
		t.Fatal(err)
	}
	newExe := filepath.Join(dir, "muse.new.exe")
	writeFakeExe(t, newExe, "bbb222")

	// Verifies fine as the download, fails once installed as muse.exe.
	calls := 0
	runner := func(path string) (string, error) {
		calls++
		if filepath.Base(path) == "muse.exe" && calls > 1 {
			return "", errors.New("installed exe broken")
		}
		return fakeVersionRunner(path)
	}
	if _, err := performUpdate(dir, newExe, "aaa111", runner); err == nil {
		t.Fatal("expected rollback error")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "muse.exe")); string(got) != "aaa111" {
		t.Fatalf("rollback did not restore old exe: %q", got)
	}
	if dv := diskVersion(dir); dv != "aaa111" {
		t.Fatalf("version file not restored: %q", dv)
	}
	// Failed exe archived for inspection, not left in place.
	matches, _ := filepath.Glob(filepath.Join(dir, "_archive", "muse-failed-bbb222*"))
	if len(matches) != 1 {
		t.Fatalf("failed exe archive = %v", matches)
	}
}

func TestPerformUpdateRefusesSelfAndMissing(t *testing.T) {
	dir := t.TempDir()
	writeFakeExe(t, filepath.Join(dir, "muse.exe"), "aaa111")
	if _, err := performUpdate(dir, filepath.Join(dir, "muse.exe"), "aaa111", fakeVersionRunner); err == nil {
		t.Fatal("expected self-update refusal")
	}
	if _, err := performUpdate(dir, filepath.Join(dir, "nope.exe"), "aaa111", fakeVersionRunner); err == nil {
		t.Fatal("expected missing-file refusal")
	}
}

func TestParseVersionOutput(t *testing.T) {
	if v, err := parseVersionOutput("muse 390f67b\n"); err != nil || v != "390f67b" {
		t.Fatalf("parse = %q, %v", v, err)
	}
	for _, bad := range []string{"", "hello", "muse", "muse a b", "other 123"} {
		if _, err := parseVersionOutput(bad); err == nil {
			t.Fatalf("parse %q should fail", bad)
		}
	}
}

func TestUpdateBannerText(t *testing.T) {
	if got := updateBannerText("aaa111", "bbb222"); !strings.Contains(got, "bbb222") ||
		!strings.Contains(got, "重開 TUI") {
		t.Fatalf("banner = %q", got)
	}
	for _, pair := range [][2]string{
		{"aaa111", "aaa111"}, {"aaa111", ""}, {"", "bbb222"}, {"dev", "bbb222"},
	} {
		if got := updateBannerText(pair[0], pair[1]); got != "" {
			t.Fatalf("banner(%q,%q) = %q, want empty", pair[0], pair[1], got)
		}
	}
}

func TestRestartTerminal(t *testing.T) {
	var calls []string
	reads := 0
	run := func(args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "kill":
			return "", errors.New("no such terminal") // best-effort
		case "run":
			return `{"address":"t99"}`, nil
		case "read":
			reads++
			if reads < 2 {
				return "starting…", nil
			}
			return "session: muse: proj\n<<<MUSE-READY>>>\n", nil
		}
		return "", nil
	}
	if err := restartTerminal("muse", `C:\proj\muse.exe`, run, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"kill muse",
		`run --bg --name muse C:\proj\muse.exe terminal`,
		"read muse --lines 20",
		"read muse --lines 20",
	}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v", calls)
	}
}

func TestRestartTerminalTimeout(t *testing.T) {
	run := func(args ...string) (string, error) {
		if args[0] == "read" {
			return "no ready yet", nil
		}
		return "", nil
	}
	if err := restartTerminal("muse", "muse.exe", run, 10*time.Millisecond); err == nil {
		t.Fatal("expected timeout")
	}
}

func TestTUIUpdateBannerLayout(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {40, 15}, {200, 50}} {
		w, h := sz[0], sz[1]
		m := layoutModel(t, w, h)
		m.updateBanner = updateBannerText("aaa111", "bbb222")
		m.layout()
		m.refresh()
		assertLayout(t, "update-banner", m, w, h)
		if m.bodyTop() != 3 {
			t.Fatalf("bodyTop with banner = %d, want 3", m.bodyTop())
		}
		lines := strings.Split(m.View(), "\n")
		if !strings.Contains(stripANSI(lines[2]), "bbb222") {
			t.Fatalf("[%dx%d] banner row = %q", w, h, stripANSI(lines[2]))
		}
	}
}
