//go:build !windows

package mcp

import (
	"errors"

	"muse/internal/i18n"
)

func setAutostart(exePath string, on bool) error {
	return errors.New(i18n.T("開機自啟目前只支援 Windows"))
}

func autostartEnabled() (bool, error) {
	return false, errors.New(i18n.T("開機自啟目前只支援 Windows"))
}
