package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNormalizePathCrossPlatform(t *testing.T) {
	if _, err := NormalizePath(""); err == nil {
		t.Fatal("empty path should fail")
	}
	if _, err := NormalizePath("foo\x00bar"); err == nil {
		t.Fatal("NUL path should fail")
	}
	for _, dev := range []string{`\\.\PhysicalDrive0`, `\??\C:\foo`, `\\?\PIPE\test`} {
		if _, err := NormalizePath(dev); err == nil {
			t.Errorf("device path %q should be rejected", dev)
		}
	}
	if runtime.GOOS == "windows" {
		for _, bad := range []string{`C:\tmp\file.txt:stream`, `C:\tmp\trailing.`, `C:\tmp\trailing `} {
			if _, err := NormalizePath(bad); err == nil {
				t.Errorf("windows invalid path %q should be rejected", bad)
			}
		}
	}
	if got := stripExtendedPrefix(`\\?\C:\Users\test`); got != `C:\Users\test` {
		t.Fatalf("stripExtendedPrefix = %q", got)
	}
	if got := stripExtendedPrefix(`\\?\UNC\server\share`); got != `\\server\share` {
		t.Fatalf("stripExtendedPrefix UNC = %q", got)
	}
}

func TestSamePathAndIsWithinRootCaseSensitivity(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "CaseDir")
	b := filepath.Join(base, "casedir")
	if runtime.GOOS == "linux" {
		if SamePath(a, b) {
			t.Fatalf("Linux SamePath must be case-sensitive: %q vs %q", a, b)
		}
		if IsWithinRoot(a, filepath.Join(b, "file.txt")) {
			t.Fatalf("Linux IsWithinRoot must be case-sensitive")
		}
	} else {
		if !SamePath(a, b) {
			t.Fatalf("Windows/macOS SamePath should be case-insensitive: %q vs %q", a, b)
		}
		if !IsWithinRoot(a, filepath.Join(b, "file.txt")) {
			t.Fatalf("Windows/macOS IsWithinRoot should be case-insensitive")
		}
	}
}

func TestWriteFileAtomicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "atomic.txt")
	if err := WriteFileAtomic(p, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(p, []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "v2" {
		t.Fatalf("got %q err=%v", got, err)
	}
}

func TestControlFileAndAutoExecClassification(t *testing.T) {
	for _, p := range []string{"approval-policy.json", "approval-policy.sha256", "approval-grants.json", "admin-token.txt", "muse-token.txt", "approval-audit.jsonl", ".muse/approval-policy.json"} {
		if !IsHardBlockedControlOrTokenPath(p) {
			t.Errorf("expected hard blocked: %s", p)
		}
		if !IsSensitivePath(p) {
			t.Errorf("expected sensitive: %s", p)
		}
	}
	for _, p := range []string{".git/hooks/pre-commit", ".git/config", ".vscode/settings.json", ".github/workflows/ci.yml", "Taskfile.yml", "Makefile", "package.json", "pyproject.toml", "conftest.py", "build.rs", "scripts/run.ps1", "run.bat", "run.cmd"} {
		if !IsAutoExecConfigPath(p) {
			t.Errorf("expected auto-exec config: %s", p)
		}
	}
	const fakeAdm = "admin-deadbeef0123456789abcdef"
	prev := AdminTokenFunc
	AdminTokenFunc = func() string { return fakeAdm }
	t.Cleanup(func() { AdminTokenFunc = prev })
	red := RedactSensitiveOutput("tok=" + fakeAdm + " Authorization: Bearer abcdefghijklmnopqrstuv")
	if strings.Contains(red, fakeAdm) || strings.Contains(red, "abcdefghijklmnopqrstuv") {
		t.Fatalf("secret leaked: %s", red)
	}
}

func TestCanonicalizeAndOpenFileNoFollowJunctionWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only NTFS junction test")
	}
	base := t.TempDir()
	proj := filepath.Join(base, "proj")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	junc := filepath.Join(proj, "junc")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junc, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v: %s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("cmd", "/c", "rmdir", junc).Run()
	})

	wantOutside, err := CanonicalizePath(outside)
	if err != nil {
		t.Fatal(err)
	}
	gotJunc, err := CanonicalizePath(junc)
	if err != nil {
		t.Fatalf("CanonicalizePath(junc) failed: %v", err)
	}
	if !SamePath(gotJunc, wantOutside) {
		t.Fatalf("junction resolved to %q, want %q", gotJunc, wantOutside)
	}
	gotChild, err := CanonicalizePath(filepath.Join(junc, "secret.txt"))
	if err != nil {
		t.Fatalf("CanonicalizePath(junc/secret.txt) failed: %v", err)
	}
	if !SamePath(gotChild, filepath.Join(wantOutside, "secret.txt")) {
		t.Fatalf("junction child resolved to %q, want %q", gotChild, filepath.Join(wantOutside, "secret.txt"))
	}
	gotMissing, err := CanonicalizePath(filepath.Join(junc, "newfile.txt"))
	if err != nil {
		t.Fatalf("CanonicalizePath(junc/newfile.txt) failed: %v", err)
	}
	if !SamePath(gotMissing, filepath.Join(wantOutside, "newfile.txt")) {
		t.Fatalf("junction missing child resolved to %q, want %q", gotMissing, filepath.Join(wantOutside, "newfile.txt"))
	}
	if f, err := OpenFileNoFollow(junc, os.O_RDONLY, 0); err == nil {
		_ = f.Close()
		t.Fatal("OpenFileNoFollow must reject NTFS directory junction")
	}
	// Extended \\?\ prefix must normalize cleanly to the same canonical path.
	if gotExt, err := NormalizePath(`\\?\` + secret); err != nil || !SamePath(gotExt, secret) {
		t.Fatalf("NormalizePath(\\\\?\\...) = %q err=%v", gotExt, err)
	}
	// Dangling junction must fail closed rather than resolving to its parent dir.
	danglingTarget := filepath.Join(base, "gone-target")
	if err := os.MkdirAll(danglingTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(proj, "dangling")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", dangling, danglingTarget).CombinedOutput(); err != nil {
		t.Fatalf("mklink dangling failed: %v: %s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("cmd", "/c", "rmdir", dangling).Run()
	})
	_ = os.RemoveAll(danglingTarget)
	if got, err := CanonicalizePath(dangling); err == nil {
		t.Fatalf("dangling junction should fail closed, got %q", got)
	}
}
