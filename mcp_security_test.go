package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSensitivePathClassification(t *testing.T) {
	blocked := []string{
		".env",
		".env.local",
		"sub/.env.production",
		"app.env",
		".envrc",
		"cookies.txt",
		"muse-token.txt",
		"muse-agent-token.txt",
		"muse-config.json",
		"id_rsa",
		"id_ed25519",
		".ssh/config",
		".aws/credentials",
		".gnupg/secring.gpg",
		"certs/server.key",
		"certs/priv.pem",
		"certs/bundle.p12",
		"secrets.json",
		"db_password.txt",
		"service_account.json",
		"terraform.tfvars",
		"prod.auto.tfvars",
		"browser-profile/Cookies",
		"muse-go-profile/Default/Cookies",
	}
	for _, p := range blocked {
		if !isSensitivePath(p) {
			t.Errorf("expected sensitive path to be blocked: %q", p)
		}
	}

	allowed := []string{
		".env.example",
		".env.sample",
		".env.template",
		".env.dist",
		"secrets.example.json",
		"muse-config.example.json",
		"auth_token.go",
		"cookie_parser.ts",
		"password_test.py",
		"tui_keys.go",
		"docs/token.md",
		".muse/skills/demo/SKILL.md",
		"package.json",
		"scratch/diff-demo.txt",
	}
	for _, p := range allowed {
		if isSensitivePath(p) {
			t.Errorf("expected safe path to be allowed: %q", p)
		}
	}
}

func TestSensitiveFileGuardOnMCPTools(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	for name, content := range map[string]string{
		".env":          "API_KEY=supersecret",
		"cookies.txt":   "session=abc",
		"secrets.json":  `{"key":"val"}`,
		".ssh/id_rsa":   "fake-key",
		".env.example":  "API_KEY=changeme",
		"auth_token.go": "package auth\n",
	} {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, sensitive := range []string{".env", "cookies.txt", "secrets.json", ".ssh/id_rsa", ".ssh"} {
		if _, err := callTool("muse.read", map[string]any{"path": sensitive}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.read(%q) should be denied, got err=%v", sensitive, err)
		}
		if _, err := callTool("muse.write", map[string]any{"path": sensitive, "content": "x"}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.write(%q) should be denied, got err=%v", sensitive, err)
		}
		if _, err := callTool("muse.edit", map[string]any{"path": sensitive, "old_text": "a", "new_text": "b"}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.edit(%q) should be denied, got err=%v", sensitive, err)
		}
	}

	// Symlink inside root pointing to a sensitive file must also be blocked.
	linkPath := filepath.Join(dir, "harmless.txt")
	if err := os.Symlink(filepath.Join(dir, ".env"), linkPath); err == nil {
		if _, err := callTool("muse.read", map[string]any{"path": "harmless.txt"}); err == nil || !strings.Contains(err.Error(), "access denied") {
			t.Errorf("muse.read on symlink to .env should be denied, got err=%v", err)
		}
	}

	// Safe template and source code files remain accessible.
	if out, err := callTool("muse.read", map[string]any{"path": ".env.example"}); err != nil || !strings.Contains(out, "changeme") {
		t.Fatalf("muse.read(.env.example) failed: out=%q err=%v", out, err)
	}
	if out, err := callTool("muse.read", map[string]any{"path": "auth_token.go"}); err != nil || !strings.Contains(out, "package auth") {
		t.Fatalf("muse.read(auth_token.go) failed: out=%q err=%v", out, err)
	}
}

func TestRedactSensitiveOutputAndJobRead(t *testing.T) {
	const fakeMuseTok = "deadbeef0123456789abcdef01234567"
	withServeToken(t, fakeMuseTok)

	// Assemble synthetic test patterns at runtime to avoid triggering secret scanners.
	fakeGH := "ghp" + "_1234567890abcdefghij1234567890"
	fakeAWS := "AKIA" + "1234567890ABCDEF"
	fakeSK := "sk-proj-" + "1234567890abcdefghijklmnop"
	pemBegin := "-----BEGIN RSA " + "PRIVATE" + " KEY-----"
	pemBody := "FAKE_KEY_MATERIAL_FOR_UNIT_TEST"
	pemEnd := "-----END RSA " + "PRIVATE" + " KEY-----"

	raw := strings.Join([]string{
		"ok  muse 1.234s",
		"bearer=" + fakeMuseTok,
		"gh=" + fakeGH,
		"aws=" + fakeAWS,
		"sk=" + fakeSK,
		pemBegin,
		pemBody,
		pemEnd,
	}, "\n")

	got := redactSensitiveOutput(raw)
	for _, secret := range []string{fakeMuseTok, fakeGH, fakeAWS, fakeSK, pemBody} {
		if strings.Contains(got, secret) {
			t.Errorf("secret leaked after redaction: %q\nresult:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, "ok  muse 1.234s") {
		t.Errorf("normal output was damaged: %q", got)
	}

	// Verify jobManager.ReadLog redacts secrets in both tail and offset modes.
	dir := t.TempDir()
	logDir := t.TempDir()
	jm := newJobManager(logDir)
	defer jm.stopAll()

	logPath := filepath.Join(logDir, "job-aabbccdd.log")
	if err := os.WriteFile(logPath, []byte("header\ntok="+fakeMuseTok+"\n"+fakeAWS+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	jm.jobs["job-aabbccdd"] = &managedJob{
		id:          "job-aabbccdd",
		projectRoot: dir,
		status:      "done",
		startedAt:   time.Now(),
		finishedAt:  time.Now(),
		logPath:     logPath,
		doneCh:      make(chan struct{}),
	}

	resTail, err := jm.ReadLog("job-aabbccdd", -1, 4096, 10)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resTail.Content, fakeMuseTok) || strings.Contains(resTail.Content, fakeAWS) {
		t.Fatalf("tail ReadLog leaked secret: %q", resTail.Content)
	}
	resOff, err := jm.ReadLog("job-aabbccdd", 0, 4096, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resOff.Content, fakeMuseTok) || strings.Contains(resOff.Content, fakeAWS) {
		t.Fatalf("offset ReadLog leaked secret: %q", resOff.Content)
	}
}
