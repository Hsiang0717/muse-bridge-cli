package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

var errUnresolvableReparse = errors.New("unresolvable reparse point")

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

// EnsureMuseHomeDir creates MuseHomeDir (0o700 + OS DACL protection) if needed
// and returns its path.
func EnsureMuseHomeDir() string {
	dir := MuseHomeDir()
	_ = os.MkdirAll(dir, 0o700)
	_ = ProtectControlDir(dir)
	return dir
}

// CookiesPath returns the path to cookies.txt (or $MUSE_COOKIES when set).
func CookiesPath() string {
	if p := os.Getenv("MUSE_COOKIES"); p != "" {
		return p
	}
	return filepath.Join(MuseHomeDir(), "cookies.txt")
}

// stripExtendedPrefix removes Windows \\?\C:\... and \\?\UNC\... prefixes
// after device/pipe checks have passed.
func stripExtendedPrefix(p string) string {
	if strings.HasPrefix(p, `\\?\UNC\`) || strings.HasPrefix(p, `\\?\unc\`) {
		return `\\` + p[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(p, `\\?\`) {
		rest := p[len(`\\?\`):]
		if len(rest) >= 2 && rest[1] == ':' && ((rest[0] >= 'A' && rest[0] <= 'Z') || (rest[0] >= 'a' && rest[0] <= 'z')) {
			return rest
		}
	}
	return p
}

// hasWindowsDeviceOrADS rejects device namespaces (\\.\, \\?\PIPE\, \??\),
// alternate data streams (colon outside a drive prefix), and trailing dots or
// spaces in path segments on Windows-style paths.
func hasWindowsDeviceOrADS(raw string) error {
	if strings.ContainsRune(raw, 0) {
		return fmt.Errorf("invalid path: contains NUL byte")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, `\\.\`) || strings.HasPrefix(lower, `//./`) ||
		strings.HasPrefix(lower, `\??\`) || strings.HasPrefix(lower, `\\?\pipe\`) ||
		strings.HasPrefix(lower, `//?/pipe/`) || strings.HasPrefix(lower, `\\?\globalroot\`) {
		return fmt.Errorf("invalid path: Windows device namespace is not allowed: %s", raw)
	}
	trimmed := stripExtendedPrefix(raw)
	// Strip leading drive prefix (e.g. C:) or UNC prefix before scanning for ADS colons.
	scan := trimmed
	if len(scan) >= 2 && scan[1] == ':' && ((scan[0] >= 'A' && scan[0] <= 'Z') || (scan[0] >= 'a' && scan[0] <= 'z')) {
		scan = scan[2:]
	}
	if runtime.GOOS == "windows" && strings.ContainsRune(scan, ':') {
		return fmt.Errorf("invalid path: Windows alternate data stream is not allowed: %s", raw)
	}
	if runtime.GOOS == "windows" {
		for _, seg := range strings.FieldsFunc(scan, func(r rune) bool { return r == '\\' || r == '/' }) {
			if seg == "." || seg == ".." || seg == "" {
				continue
			}
			if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
				return fmt.Errorf("invalid path: trailing dot or space segment is not allowed: %s", raw)
			}
		}
	}
	return nil
}

// NormalizePath validates and normalizes a filesystem path across platforms:
// rejects NUL, Windows device namespaces, ADS, and trailing dot/space segments;
// strips \\?\ prefixes; resolves 8.3 short names on Windows; normalizes NFC on macOS.
func NormalizePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("invalid path: empty")
	}
	if err := hasWindowsDeviceOrADS(p); err != nil {
		return "", err
	}
	cleaned := stripExtendedPrefix(p)
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return "", fmt.Errorf("invalid path %s: %w", p, err)
	}
	abs = stripExtendedPrefix(filepath.Clean(abs))
	return normalizePlatformPath(abs)
}

// CanonicalizePath normalizes p and resolves symlinks / Windows reparse points
// (or the nearest existing ancestor when the target does not yet exist).
func CanonicalizePath(p string) (string, error) {
	norm, err := NormalizePath(p)
	if err != nil {
		return "", err
	}
	if resolved, err := evalPlatformPath(norm); err == nil {
		return normalizePlatformPath(stripExtendedPrefix(filepath.Clean(resolved)))
	} else if errors.Is(err, errUnresolvableReparse) {
		return "", err
	}
	cur := norm
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return norm, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := evalPlatformPath(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return normalizePlatformPath(stripExtendedPrefix(filepath.Clean(filepath.Join(parts...))))
		} else if errors.Is(err, errUnresolvableReparse) {
			return "", err
		}
	}
}

func isCaseInsensitiveOS() bool {
	return runtime.GOOS == "windows" || runtime.GOOS == "darwin"
}

// SamePath reports whether a and b resolve to the same normalized absolute path
// (case-insensitive on Windows/macOS, case-sensitive on Linux).
func SamePath(a, b string) bool {
	aa, err1 := NormalizePath(a)
	if err1 != nil {
		abs, e := filepath.Abs(a)
		if e != nil {
			return false
		}
		aa = stripExtendedPrefix(filepath.Clean(abs))
	}
	bb, err2 := NormalizePath(b)
	if err2 != nil {
		abs, e := filepath.Abs(b)
		if e != nil {
			return false
		}
		bb = stripExtendedPrefix(filepath.Clean(abs))
	}
	if isCaseInsensitiveOS() {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

// IsWithinRoot reports whether target is equal to or nested inside root.
// Case-insensitive on Windows/macOS, case-sensitive on Linux.
func IsWithinRoot(root, target string) bool {
	r := stripExtendedPrefix(filepath.Clean(root))
	t := stripExtendedPrefix(filepath.Clean(target))
	if isCaseInsensitiveOS() {
		r = strings.ToLower(r)
		t = strings.ToLower(t)
	}
	rel, err := filepath.Rel(r, t)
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
