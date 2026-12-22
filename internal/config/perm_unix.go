//go:build !windows

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ProtectControlDir verifies dir is not a symlink, is owned by the current UID,
// and sets mode 0o700.
func ProtectControlDir(dir string) error {
	return protectUnixPath(dir, 0o700)
}

// ProtectControlFile verifies path is not a symlink, is owned by the current UID,
// and sets mode 0o600.
func ProtectControlFile(path string) error {
	return protectUnixPath(path, 0o600)
}

func protectUnixPath(path string, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink control path: %s", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != uint32(os.Getuid()) {
			return fmt.Errorf("control path %s is owned by uid %d, expected %d", path, st.Uid, os.Getuid())
		}
	}
	return os.Chmod(path, mode)
}

// OpenFileNoFollow opens path with O_NOFOLLOW to prevent symlink following.
func OpenFileNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
}

// CheckHardlinkCount returns the POSIX link count (nlink) of path.
func CheckHardlinkCount(path string) (uint64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink), nil
	}
	return 1, nil
}

// WarnIfSharedMuseHome warns if dir resides in /tmp or exposes group/other bits.
func WarnIfSharedMuseHome(dir string) string {
	clean := filepath.Clean(dir)
	if clean == "/tmp" || strings.HasPrefix(clean, "/tmp/") || clean == "/var/tmp" || strings.HasPrefix(clean, "/var/tmp/") {
		return fmt.Sprintf("MUSE_HOME (%s) is inside a shared temporary directory", dir)
	}
	if info, err := os.Lstat(clean); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Sprintf("MUSE_HOME (%s) is a symlink", dir)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Sprintf("MUSE_HOME (%s) has overly permissive mode %04o (expected 0700)", dir, info.Mode().Perm())
		}
	}
	return ""
}
