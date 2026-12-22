//go:build windows

package config

import (
	"fmt"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

func winLongPathName(p string) (string, error) {
	u16, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return p, err
	}
	buf := make([]uint16, 260)
	n, err := windows.GetLongPathName(u16, &buf[0], uint32(len(buf)))
	if err != nil {
		return p, err
	}
	if n > uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetLongPathName(u16, &buf[0], uint32(len(buf)))
		if err != nil {
			return p, err
		}
	}
	return syscall.UTF16ToString(buf[:n]), nil
}

func winFullPathName(p string) (string, error) {
	u16, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return p, err
	}
	buf := make([]uint16, 260)
	n, err := windows.GetFullPathName(u16, uint32(len(buf)), &buf[0], nil)
	if err != nil {
		return p, err
	}
	if n > uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetFullPathName(u16, uint32(len(buf)), &buf[0], nil)
		if err != nil {
			return p, err
		}
	}
	return syscall.UTF16ToString(buf[:n]), nil
}

func isWindowsReparsePoint(p string) bool {
	u16, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(u16)
	return err == nil && attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// winFinalPathName opens p for metadata only (never hydrating cloud stubs) and
// resolves NTFS directory junctions, symlinks, mount points, and 8.3 short names.
func winFinalPathName(p string) (string, error) {
	u16, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(
		u16,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 260)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	if n > uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
	}
	return stripExtendedPrefix(filepath.Clean(syscall.UTF16ToString(buf[:n]))), nil
}

func evalPlatformPath(p string) (string, error) {
	if resolved, err := winFinalPathName(p); err == nil && resolved != "" {
		return resolved, nil
	} else if isWindowsReparsePoint(p) {
		return "", fmt.Errorf("%w: %s: %v", errUnresolvableReparse, p, err)
	} else {
		return "", err
	}
}

func normalizePlatformPath(abs string) (string, error) {
	if full, err := winFullPathName(abs); err == nil && full != "" {
		abs = stripExtendedPrefix(filepath.Clean(full))
	}
	if long, err := winLongPathName(abs); err == nil && long != "" {
		return stripExtendedPrefix(filepath.Clean(long)), nil
	}
	// Target may not exist yet: expand nearest existing ancestor.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if long, err := winLongPathName(cur); err == nil && long != "" {
			parts := append([]string{stripExtendedPrefix(filepath.Clean(long))}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}
