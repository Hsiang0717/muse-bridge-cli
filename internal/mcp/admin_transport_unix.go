//go:build !windows

package mcp

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	cfg "muse/internal/config"
)

func maxUnixSockPathLen() int {
	if runtime.GOOS == "darwin" {
		return 100 // macOS sun_path is 104 bytes incl. NUL
	}
	return 104 // Linux sun_path is 108 bytes incl. NUL
}

func chooseAdminSocketPath() (string, error) {
	uid := strconv.Itoa(os.Getuid())
	var candidates []string
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" && runtime.GOOS != "darwin" {
		candidates = append(candidates, filepath.Join(xdg, "muse", "admin.sock"))
	}
	candidates = append(candidates, filepath.Join(cfg.MuseHomeDir(), "admin.sock"))
	tmpDir := os.TempDir()
	candidates = append(candidates, filepath.Join(tmpDir, "muse-"+uid, "admin.sock"))
	for _, c := range candidates {
		if len(c) <= maxUnixSockPathLen() {
			return c, nil
		}
	}
	return "", fmt.Errorf("no unix socket path fits within %d bytes", maxUnixSockPathLen())
}

type peerCredListener struct {
	net.Listener
}

func (l *peerCredListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := verifyPeerCred(conn); err != nil {
			_ = conn.Close()
			continue
		}
		return conn, nil
	}
}

func listenAdmin() (net.Listener, string, func(), error) {
	sockPath, err := chooseAdminSocketPath()
	if err != nil {
		return nil, "", func() {}, err
	}
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", func() {}, err
	}
	if err := cfg.ProtectControlDir(dir); err != nil {
		return nil, "", func() {}, err
	}
	if info, lerr := os.Lstat(sockPath); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, "", func() {}, errors.New("refusing symlink admin socket path")
		}
		_ = os.Remove(sockPath)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, "", func() {}, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return nil, "", func() {}, err
	}
	wrapped := &peerCredListener{Listener: ln}
	cleanup := func() {
		_ = wrapped.Close()
		_ = os.Remove(sockPath)
	}
	return wrapped, "unix://" + sockPath, cleanup, nil
}
