//go:build !windows

package main

import "errors"

func setAutostart(exePath string, on bool) error {
	return errors.New(tr("開機自啟目前只支援 Windows"))
}

func autostartEnabled() (bool, error) {
	return false, errors.New(tr("開機自啟目前只支援 Windows"))
}
