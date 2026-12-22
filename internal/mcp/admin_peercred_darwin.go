//go:build darwin

package mcp

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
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
	var xu *unix.Xucred
	if err := raw.Control(func(fd uintptr) {
		xu, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if int(xu.Uid) != os.Getuid() {
		return fmt.Errorf("peer uid %d != %d", xu.Uid, os.Getuid())
	}
	return nil
}
