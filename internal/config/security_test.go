package config

import (
	"strings"
	"testing"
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
		if !IsSensitivePath(p) {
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
		if IsSensitivePath(p) {
			t.Errorf("expected safe path to be allowed: %q", p)
		}
	}
}

func TestRedactSensitiveOutput(t *testing.T) {
	const fakeMuseTok = "deadbeef0123456789abcdef01234567"
	prev := ServeTokenFunc
	ServeTokenFunc = func() string { return fakeMuseTok }
	t.Cleanup(func() { ServeTokenFunc = prev })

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

	got := RedactSensitiveOutput(raw)
	for _, secret := range []string{fakeMuseTok, fakeGH, fakeAWS, fakeSK, pemBody} {
		if strings.Contains(got, secret) {
			t.Errorf("secret leaked after redaction: %q\nresult:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, "ok  muse 1.234s") {
		t.Errorf("normal output was damaged: %q", got)
	}
}
