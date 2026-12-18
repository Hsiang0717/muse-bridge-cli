package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestResolveBlocksSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	linkFile := filepath.Join(root, "escape.txt")
	if err := os.Symlink(secret, linkFile); err != nil {
		t.Skipf("symlinks not supported in this environment: %v", err)
	}
	linkDir := filepath.Join(root, "escape_dir")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Skipf("dir symlinks not supported in this environment: %v", err)
	}

	prev := getServeRoot()
	setServeRoot(root)
	defer setServeRoot(prev)

	if _, err := resolve("escape.txt"); err == nil {
		t.Fatalf("expected symlink file escape to be rejected")
	}
	if _, err := resolve(filepath.Join("escape_dir", "newfile.txt")); err == nil {
		t.Fatalf("expected new file under symlinked dir escape to be rejected")
	}
	okPath, err := resolve(filepath.Join("subdir", "ok.txt"))
	if err != nil {
		t.Fatalf("expected normal nested path to succeed, got %v", err)
	}
	if !strings.HasSuffix(okPath, filepath.Join("subdir", "ok.txt")) {
		t.Fatalf("unexpected resolved path: %s", okPath)
	}
}

func TestTruncateUTF8(t *testing.T) {
	s := "你好世界Hello中文測試"
	for max := 0; max <= len(s)+2; max++ {
		got := truncateUTF8(s, max)
		if len(got) > max {
			t.Fatalf("max=%d: len(got)=%d exceeds limit", max, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("max=%d: invalid UTF-8 result %q", max, got)
		}
	}
}

func TestBoundedBufferCapsOutput(t *testing.T) {
	b := &boundedBuffer{limit: 16}
	_, _ = b.Write([]byte("你好世界你好世界你好世界"))
	got := b.String()
	if !strings.Contains(got, "已截斷") {
		t.Fatalf("expected truncation notice, got %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("boundedBuffer output is not valid UTF-8: %q", got)
	}
}

func TestLoadAndExpandCustomCommands(t *testing.T) {
	proj := t.TempDir()
	cmdDir := filepath.Join(proj, ".muse", "commands")
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "review.md"),
		[]byte("# 檢視變更\n請幫我 review：$ARGUMENTS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Built-in collision should be ignored.
	if err := os.WriteFile(filepath.Join(cmdDir, "help.md"),
		[]byte("should not override builtin"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmds := loadCustomCommands(proj)
	if len(cmds) != 1 || cmds[0].Name != "review" {
		t.Fatalf("unexpected custom commands: %+v", cmds)
	}
	if !cmds[0].HasArgs {
		t.Fatalf("expected HasArgs=true for review.md")
	}
	expanded := expandCustomCommand(cmds[0], "main.go")
	if !strings.Contains(expanded, "請幫我 review：main.go") {
		t.Fatalf("unexpected expansion: %q", expanded)
	}
}

func TestHandleAdminRootAuthAndSwitch(t *testing.T) {
	prevTok := serveToken
	prevRoot := getServeRoot()
	serveToken = "test-secret-token-123456"
	defer func() {
		serveToken = prevTok
		setServeRoot(prevRoot)
	}()

	newRoot := t.TempDir()
	body := []byte(`{"root":"` + filepath.ToSlash(newRoot) + `"}`)

	// Unauthorized request must fail.
	req := httptest.NewRequest(http.MethodPost, "/admin/root", bytes.NewReader(body))
	w := httptest.NewRecorder()
	handleAdminRoot(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// Authorized request updates root.
	req = httptest.NewRequest(http.MethodPost, "/admin/root", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+serveToken)
	w = httptest.NewRecorder()
	handleAdminRoot(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	absNew, _ := filepath.Abs(newRoot)
	if getServeRoot() != absNew {
		t.Fatalf("expected root %s, got %s", absNew, getServeRoot())
	}
}
