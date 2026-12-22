package mcp

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	cfg "muse/internal/config"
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

	prev := GetServeRoot()
	SetServeRoot(root)
	defer SetServeRoot(prev)

	if _, err := Resolve("escape.txt"); err == nil {
		t.Fatalf("expected symlink file escape to be rejected")
	}
	if _, err := Resolve(filepath.Join("escape_dir", "newfile.txt")); err == nil {
		t.Fatalf("expected new file under symlinked dir escape to be rejected")
	}
	okPath, err := Resolve(filepath.Join("subdir", "ok.txt"))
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
		got := cfg.TruncateUTF8(s, max)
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

func TestHandleAdminRootAuthAndSwitch(t *testing.T) {
	const admTok = "test-admin-secret-token-123456"
	const museTok = "test-mcp-secret-token-123456"
	newRoot := t.TempDir()
	withTempConfig(t, newRoot)
	withServeToken(t, museTok)
	withAdminToken(t, admTok)
	withServeRoot(t, GetServeRoot())
	cfg.MutateForTest(func(c *cfg.Config) {
		c.Projects = []cfg.Project{{Name: "registered", Path: newRoot}}
	})

	body := []byte(`{"root":"` + filepath.ToSlash(newRoot) + `"}`)

	// Unauthorized request must fail.
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/admin/root", bytes.NewReader(body))
	w := httptest.NewRecorder()
	HandleAdminRoot(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// MCP bearer token must NOT work on admin endpoints.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1/admin/root", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+museTok)
	w = httptest.NewRecorder()
	HandleAdminRoot(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for muse token on admin endpoint, got %d", w.Code)
	}

	// Unregistered directory must be rejected (403).
	unreg := t.TempDir()
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1/admin/root", bytes.NewReader([]byte(`{"root":"`+filepath.ToSlash(unreg)+`"}`)))
	req.Header.Set("Authorization", "Bearer "+admTok)
	w = httptest.NewRecorder()
	HandleAdminRoot(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unregistered root, got %d: %s", w.Code, w.Body.String())
	}

	// Authorized request with registered root updates serveRoot.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1/admin/root", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+admTok)
	w = httptest.NewRecorder()
	HandleAdminRoot(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if !cfg.SamePath(GetServeRoot(), newRoot) {
		t.Fatalf("expected root %s, got %s", newRoot, GetServeRoot())
	}
}
