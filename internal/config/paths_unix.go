//go:build !windows

package config

import (
	"path/filepath"
	"runtime"

	"golang.org/x/text/unicode/norm"
)

func evalPlatformPath(p string) (string, error) {
	return filepath.EvalSymlinks(p)
}

func normalizePlatformPath(abs string) (string, error) {
	if runtime.GOOS == "darwin" {
		return norm.NFC.String(abs), nil
	}
	return abs, nil
}
