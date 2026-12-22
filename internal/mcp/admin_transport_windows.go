//go:build windows

package mcp

import (
	"net"
)

func listenAdmin() (net.Listener, string, func(), error) {
	ln, err := net.Listen("tcp", AdminDefaultAddr)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, "", func() {}, err
		}
	}
	addr := "http://" + ln.Addr().String()
	cleanup := func() { _ = ln.Close() }
	return ln, addr, cleanup, nil
}
