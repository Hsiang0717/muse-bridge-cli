package mcp

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func TestAdminHeaderAndHostGuards(t *testing.T) {
	withAdminToken(t, "admin-test-secret-token-123456")

	cases := []struct {
		name   string
		url    string
		hdr    map[string]string
		status int
	}{
		{"valid loopback", "http://127.0.0.1:8766/admin/status", map[string]string{"Authorization": "Bearer admin-test-secret-token-123456"}, http.StatusOK},
		{"non-loopback host rejected", "http://evil.example.com/admin/status", map[string]string{"Authorization": "Bearer admin-test-secret-token-123456"}, http.StatusForbidden},
		{"origin header rejected", "http://127.0.0.1/admin/status", map[string]string{"Authorization": "Bearer admin-test-secret-token-123456", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"tailscale header rejected", "http://127.0.0.1/admin/status", map[string]string{"Authorization": "Bearer admin-test-secret-token-123456", "Tailscale-User-Login": "alice@example.com"}, http.StatusForbidden},
		{"x-forwarded-for rejected", "http://127.0.0.1/admin/status", map[string]string{"Authorization": "Bearer admin-test-secret-token-123456", "X-Forwarded-For": "10.0.0.1"}, http.StatusForbidden},
		{"missing token 401", "http://127.0.0.1/admin/status", nil, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			for k, v := range tc.hdr {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			HandleAdminStatus(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", w.Code, tc.status, w.Body.String())
			}
		})
	}
}

func TestAdminLoopbackListenerAndResolveInRootWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only loopback + NTFS junction integration test")
	}
	home := t.TempDir()
	t.Setenv("MUSE_HOME", home)
	_, admTok, err := EnsureAdminToken()
	if err != nil {
		t.Fatal(err)
	}
	prevTok := GetAdminToken()
	SetAdminToken(admTok)
	t.Cleanup(func() { SetAdminToken(prevTok) })

	ln1, addr1, cleanup1, err := listenAdmin()
	if err != nil {
		t.Fatalf("primary listenAdmin failed: %v", err)
	}
	t.Cleanup(cleanup1)
	if !strings.HasPrefix(addr1, "http://127.0.0.1:") {
		t.Fatalf("unexpected admin addr: %q", addr1)
	}
	if err := WriteAdminAddr(addr1); err != nil {
		t.Fatal(err)
	}
	if got := ReadAdminAddr(); got != addr1 {
		t.Fatalf("ReadAdminAddr = %q, want %q", got, addr1)
	}

	// Second listener must transparently fall back to a dynamic loopback port.
	_, addr2, cleanup2, err := listenAdmin()
	if err != nil {
		t.Fatalf("fallback listenAdmin failed: %v", err)
	}
	t.Cleanup(cleanup2)
	if addr2 == addr1 || !strings.HasPrefix(addr2, "http://127.0.0.1:") {
		t.Fatalf("fallback addr = %q (primary %q)", addr2, addr1)
	}

	srv := &http.Server{Handler: NewAdminMux(), ReadHeaderTimeout: 5 * time.Second}
	t.Cleanup(func() { _ = srv.Close() })
	go srv.Serve(ln1)

	// Confirm real TCP admin auth guards + token separation.
	client, base := newAdminHTTPClient(addr1, 2*time.Second)
	do := func(token, host string, hdr map[string]string) int {
		req, err := http.NewRequest(http.MethodGet, base+"/admin/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := do(admTok, "", nil); code != http.StatusOK {
		t.Fatalf("valid admin token status = %d, want 200", code)
	}
	if code := do("muse-token-wrong-1234567890", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", code)
	}
	if code := do(admTok, "", map[string]string{"Origin": "https://evil.example"}); code != http.StatusForbidden {
		t.Fatalf("Origin status = %d, want 403", code)
	}
	if code := do(admTok, "", map[string]string{"Tailscale-User-Login": "alice@example.com"}); code != http.StatusForbidden {
		t.Fatalf("Tailscale header status = %d, want 403", code)
	}
	if code := do(admTok, "", map[string]string{"X-Forwarded-For": "10.0.0.1"}); code != http.StatusForbidden {
		t.Fatalf("X-Forwarded-For status = %d, want 403", code)
	}
	if code := do(admTok, "evil.example.com", nil); code != http.StatusForbidden {
		t.Fatalf("non-loopback Host status = %d, want 403", code)
	}
	RemoveAdminAddr()
	if got := ReadAdminAddr(); got != "" {
		t.Fatalf("admin.addr should be removed, got %q", got)
	}

	// Confirm ResolveInRoot blocks NTFS directory junctions and ADS on Windows.
	baseDir := t.TempDir()
	proj := filepath.Join(baseDir, "proj")
	outside := filepath.Join(baseDir, "outside")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600)
	junc := filepath.Join(proj, "junc")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junc, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v: %s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command("cmd", "/c", "rmdir", junc).Run()
	})
	for _, bad := range []string{"junc", filepath.Join("junc", "secret.txt"), filepath.Join("junc", "new.txt"), "file.txt:stream"} {
		if got, err := ResolveInRoot(proj, bad); err == nil {
			t.Fatalf("ResolveInRoot(%q) should fail, got %q", bad, got)
		}
	}

	// Confirm RecordApprovalAudit creates approval-audit.jsonl under protected MUSE_HOME.
	RecordApprovalAudit(ApprovalAuditRecord{Event: "deny", Tool: "muse.read", Reason: "test"})
	auditPath := filepath.Join(cfg.MuseHomeDir(), ApprovalAuditFileName)
	if _, err := os.Stat(auditPath); err != nil {
		t.Fatalf("approval-audit.jsonl missing: %v", err)
	}
}
