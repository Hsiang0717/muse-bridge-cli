package config

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// BuildVersion is stamped at build time (synced from main.buildVersion until
// ldflags target muse/internal/config.BuildVersion directly).
var BuildVersion = "dev"

// ExeDir returns the directory containing the running muse executable.
func ExeDir() string {
	exe, err := os.Executable()
	if err != nil {
		wd, _ := os.Getwd()
		return wd
	}
	return filepath.Dir(exe)
}

// MuseHomeDir returns ~/.muse (or $MUSE_HOME when set) where Muse stores
// its config, credentials, token, logs, browser profile, and MUSE.md.
func MuseHomeDir() string {
	if p := strings.TrimSpace(os.Getenv("MUSE_HOME")); p != "" {
		return filepath.Clean(p)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".muse")
	}
	return ExeDir()
}

// EnsureMuseHomeDir creates MuseHomeDir (0o700) if needed and returns its path.
func EnsureMuseHomeDir() string {
	dir := MuseHomeDir()
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// CookiesPath returns the path to cookies.txt (or $MUSE_COOKIES when set).
func CookiesPath() string {
	if p := os.Getenv("MUSE_COOKIES"); p != "" {
		return p
	}
	return filepath.Join(MuseHomeDir(), "cookies.txt")
}

// SamePath reports whether a and b resolve to the same cleaned absolute path
// (case-insensitive for Windows compatibility).
func SamePath(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

// IsWithinRoot reports whether target is equal to or nested inside root.
func IsWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// IsTerminal reports whether f is a character device (interactive TTY).
func IsTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// TruncateUTF8 trims s to at most maxBytes without splitting a
// multi-byte UTF-8 rune.
func TruncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
