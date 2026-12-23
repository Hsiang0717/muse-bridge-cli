package config

// Sensitive file access guard and output redaction for the File MCP server
// and job harness. Shared with diff so secrets/credentials are never
// read, overwritten, copied into the diff log, or leaked in job logs.

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// ServeTokenFunc returns the active file MCP bearer token for output redaction.
var ServeTokenFunc func() string

// AdminTokenFunc returns the active local admin bearer token for output redaction.
var AdminTokenFunc func() string

var (
	sensitiveDirSegments = map[string]bool{
		".ssh":            true,
		".aws":            true,
		".gnupg":          true,
		"browser-profile": true,
		"muse-go-profile": true,
	}

	sensitiveExactNames = map[string]bool{
		"cookies.txt":             true,
		"muse-token.txt":          true,
		"admin-token.txt":         true,
		"admin.addr":              true,
		"admin.sock":              true,
		"muse-agent-token.txt":    true,
		"approval-policy.json":    true,
		"approval-policy.sha256":  true,
		"approval-grants.json":    true,
		"approval-audit.jsonl":    true,
		"jobs.json":               true,
		"muse-audit.log":          true,
		"muse-diff.log":           true,
		".npmrc":                  true,
		".pypirc":                 true,
		".netrc":                  true,
		"_netrc":                  true,
		".git-credentials":        true,
		".htpasswd":               true,
		".dockercfg":              true,
		"kubeconfig":              true,
		"terraform.tfvars":        true,
		"id_rsa":                  true,
		"id_ed25519":              true,
		"id_ecdsa":                true,
		"id_dsa":                  true,
	}

	hardBlockedExactNames = map[string]bool{
		"muse-token.txt":         true,
		"admin-token.txt":        true,
		"muse-agent-token.txt":   true,
		"cookies.txt":            true,
		"admin.addr":             true,
		"admin.sock":             true,
		"muse-audit.log":         true,
		"muse-diff.log":          true,
		"approval-audit.jsonl":   true,
		"jobs.json":                  true,
		"queue.json":                 true,
		"outbox.json":                true,
		"closed-jobs.locked.json":    true,
		"closed-jobs.locked.sha256":  true,
		"approval-policy.json":       true,
		"approval-policy.sha256":     true,
		"approval-grants.json":       true,
	}

	policyControlExactNames = map[string]bool{
		"approval-policy.json":      true,
		"approval-policy.sha256":    true,
		"approval-grants.json":      true,
		"closed-jobs.locked.json":   true,
		"closed-jobs.locked.sha256": true,
	}

	autoExecConfigExactNames = map[string]bool{
		"taskfile.yml":   true,
		"taskfile.yaml":  true,
		"makefile":       true,
		"gnumakefile":    true,
		"package.json":   true,
		"pyproject.toml": true,
		"conftest.py":    true,
		"build.rs":       true,
	}

	autoExecConfigExts = map[string]bool{
		".ps1":  true,
		".psm1": true,
		".bat":  true,
		".cmd":  true,
	}

	sensitiveKeyExts = map[string]bool{
		".pem":      true,
		".key":      true,
		".p12":      true,
		".pfx":      true,
		".jks":      true,
		".keystore": true,
		".kdbx":     true,
		".ppk":      true,
	}

	sourceOrDocExts = map[string]bool{
		".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
		".mjs": true, ".cjs": true, ".py": true, ".pyi": true, ".rs": true,
		".java": true, ".kt": true, ".kts": true, ".c": true, ".h": true,
		".cc": true, ".cpp": true, ".cxx": true, ".hpp": true, ".cs": true,
		".rb": true, ".php": true, ".swift": true, ".scala": true, ".lua": true,
		".zig": true, ".sh": true, ".bash": true, ".zsh": true, ".ps1": true,
		".psm1": true, ".bat": true, ".cmd": true, ".sql": true, ".graphql": true,
		".proto": true, ".md": true, ".mdx": true, ".rst": true, ".adoc": true,
		".html": true, ".htm": true, ".css": true, ".scss": true, ".sass": true,
		".less": true, ".svg": true, ".vue": true, ".svelte": true,
	}

	sensitiveNameFragments = []string{
		"cookie", "token", "secret", "credential", "password", "passwd",
		"apikey", "api_key", "api-key", "private_key", "private-key",
		"service_account", "service-account",
	}

	pemMarker       = "PRIVATE" + " KEY"
	pemPrivateKeyRE = regexp.MustCompile(`(?s)-----` + `BEGIN [A-Z0-9 ]*` + pemMarker + `-----.*?-----` + `END [A-Z0-9 ]*` + pemMarker + `-----`)
	githubTokenRE   = regexp.MustCompile(`\b(?:` + `ghp` + `_[A-Za-z0-9]{20,}|` + `github_pat` + `_[A-Za-z0-9_]{20,})\b`)
	awsAccessKeyRE  = regexp.MustCompile(`\b` + `AKIA` + `[0-9A-Z]{16}\b`)
	skAPIKeyRE      = regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}\b`)
	bearerTokenRE   = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{16,}\b`)
	slackTokenRE    = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{16,}\b`)
	googleAPIKeyRE  = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}\b`)
	jwtLikeRE       = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
)

func isSafeTemplateName(base string) bool {
	for _, marker := range []string{".example", ".sample", ".template", ".dist"} {
		if strings.HasSuffix(base, marker) || strings.Contains(base, marker+".") {
			return true
		}
	}
	return false
}

func isSourceOrDocExt(ext string) bool {
	return sourceOrDocExts[ext]
}

// IsSensitivePath reports whether a file or directory path refers to
// credentials, keys, .env secrets, or Muse auth/config files that must
// never be read/edited/written via MCP or copied into the diff log.
func IsSensitivePath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	for _, seg := range strings.Split(norm, "/") {
		if sensitiveDirSegments[seg] {
			return true
		}
	}
	base := strings.ToLower(filepath.Base(path))
	if base == "" || base == "." || base == "/" || base == `\` {
		return false
	}

	if base == ".env" || strings.HasPrefix(base, ".env.") || base == ".envrc" || strings.HasSuffix(base, ".env") {
		return !isSafeTemplateName(base)
	}
	if strings.HasPrefix(base, "muse-config") {
		return !isSafeTemplateName(base)
	}
	if sensitiveExactNames[base] || strings.HasSuffix(base, ".auto.tfvars") {
		return true
	}
	ext := filepath.Ext(base)
	if sensitiveKeyExts[ext] {
		return true
	}
	if !isSourceOrDocExt(ext) && !isSafeTemplateName(base) {
		for _, frag := range sensitiveNameFragments {
			if strings.Contains(base, frag) {
				return true
			}
		}
	}
	return false
}

// CheckSensitiveFileAccess blocks sensitive user paths, relative paths inside
// root, and resolved symlink targets (ignoring ancestor directories above root
// such as temporary test directories).
func CheckSensitiveFileAccess(root, userPath, resolvedPath string) error {
	blocked := IsSensitivePath(userPath)
	if !blocked {
		if rel, err := filepath.Rel(root, resolvedPath); err == nil && IsSensitivePath(rel) {
			blocked = true
		}
	}
	if !blocked && IsSensitivePath(filepath.Base(resolvedPath)) {
		blocked = true
	}
	if blocked {
		return fmt.Errorf("access denied: %s is a sensitive path (credentials, secrets, keys, .env, and Muse auth/config files are blocked)", userPath)
	}
	return nil
}

// IsHardBlockedControlOrTokenPath reports whether path refers to a Muse token,
// control file, audit log, or project approval policy that must be hard-denied
// for write (and raw read for policy/tokens).
func IsHardBlockedControlOrTokenPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	if hardBlockedExactNames[base] {
		return true
	}
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	if strings.HasSuffix(norm, "/.muse/approval-policy.json") || norm == ".muse/approval-policy.json" {
		return true
	}
	return false
}

// IsPolicyControlPath reports whether path refers to approval policy/grant files
// whose raw contents must not be returned to MCP (use sanitized summary instead).
func IsPolicyControlPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	if policyControlExactNames[base] {
		return true
	}
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	return strings.HasSuffix(norm, "/.muse/approval-policy.json") || norm == ".muse/approval-policy.json"
}

// IsAutoExecConfigPath reports whether path is an automation/hook/build script
// whose modification can cause indirect code execution during normal commands.
func IsAutoExecConfigPath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	if strings.Contains(norm, "/.git/hooks/") || strings.HasPrefix(norm, ".git/hooks/") ||
		strings.HasSuffix(norm, "/.git/config") || norm == ".git/config" ||
		strings.Contains(norm, "/.vscode/") || strings.HasPrefix(norm, ".vscode/") ||
		strings.Contains(norm, "/.github/workflows/") || strings.HasPrefix(norm, ".github/workflows/") {
		return true
	}
	base := strings.ToLower(filepath.Base(path))
	if autoExecConfigExactNames[base] {
		return true
	}
	if autoExecConfigExts[filepath.Ext(base)] {
		return true
	}
	return false
}

// RedactSensitiveOutput scrubs the active MCP/admin bearer tokens and
// high-confidence secret patterns from logs, audit records, and previews.
func RedactSensitiveOutput(s string) string {
	if s == "" {
		return s
	}
	if ServeTokenFunc != nil {
		if tok := ServeTokenFunc(); len(tok) >= 16 {
			s = strings.ReplaceAll(s, tok, "[REDACTED-MUSE-TOKEN]")
		}
	}
	if AdminTokenFunc != nil {
		if tok := AdminTokenFunc(); len(tok) >= 16 {
			s = strings.ReplaceAll(s, tok, "[REDACTED-ADMIN-TOKEN]")
		}
	}
	s = pemPrivateKeyRE.ReplaceAllString(s, "[REDACTED-PRIVATE-KEY]")
	s = githubTokenRE.ReplaceAllString(s, "[REDACTED-TOKEN]")
	s = awsAccessKeyRE.ReplaceAllString(s, "[REDACTED-AWS-KEY]")
	s = skAPIKeyRE.ReplaceAllString(s, "[REDACTED-API-KEY]")
	s = slackTokenRE.ReplaceAllString(s, "[REDACTED-SLACK-TOKEN]")
	s = googleAPIKeyRE.ReplaceAllString(s, "[REDACTED-GOOGLE-KEY]")
	s = jwtLikeRE.ReplaceAllString(s, "[REDACTED-JWT]")
	s = bearerTokenRE.ReplaceAllString(s, "Bearer [REDACTED-TOKEN]")
	return s
}
