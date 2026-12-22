//go:build !windows && !linux && !darwin

package mcp

import "net"

func verifyPeerCred(conn net.Conn) error {
	return nil
}
