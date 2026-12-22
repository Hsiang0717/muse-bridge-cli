//go:build linux

package mcp

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

func verifyPeerCred(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("expected unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var credErr error
	var ucred *syscall.Ucred
	if err := raw.Control(func(fd uintptr) {
		ucred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if int(ucred.Uid) != os.Getuid() {
		return fmt.Errorf("peer uid %d != %d", ucred.Uid, os.Getuid())
	}
	return nil
}
