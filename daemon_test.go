package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestAdminStatusAndShutdown(t *testing.T) {
	prevTok := serveToken
	prevRoot := getServeRoot()
	prevState := getFileMCPState()
	serveToken = "daemon-test-token-123456"
	root := t.TempDir()
	setServeRoot(root)
	setFileMCPState(fileMCPState{Attempted: true, Running: true, Root: root, URL: "https://example.ts.net"})
	serveStateMu.Lock()
	stopCh := make(chan struct{})
	serveStopCh = stopCh
	serveStateMu.Unlock()
	defer func() {
		serveToken = prevTok
		setServeRoot(prevRoot)
		setFileMCPState(prevState)
		serveStateMu.Lock()
		serveStopCh = nil
		serveStateMu.Unlock()
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/status", handleAdminStatus)
	mux.HandleFunc("/admin/shutdown", handleAdminShutdown)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Unauthorized status probe falls back to Legacy=true (HTTP answered 401).
	unauth := probeFileMCPDetail(srv.URL, "wrong-token")
	if !unauth.Reachable || !unauth.Legacy {
		t.Fatalf("expected Reachable+Legacy on 401, got %+v", unauth)
	}

	// Authorized status probe returns daemon details.
	ok := probeFileMCPDetail(srv.URL, serveToken)
	if !ok.Reachable || ok.Legacy || !ok.Status.OK || ok.Status.Root != root || ok.Status.URL != "https://example.ts.net" {
		t.Fatalf("unexpected status probe: %+v", ok)
	}

	// Unauthorized shutdown must be rejected.
	if requestDaemonShutdown(srv.URL, "wrong-token") {
		t.Fatal("unauthorized shutdown should return false")
	}

	// Authorized shutdown succeeds and closes fileMCPStopChan.
	if !requestDaemonShutdown(srv.URL, serveToken) {
		t.Fatal("authorized shutdown should return true")
	}
	select {
	case <-stopCh:
	case <-time.After(2 * time.Second):
		t.Fatal("stopCh was not closed by /admin/shutdown")
	}
}

func TestEnsureFileMCPDaemonReusesExisting(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	prevTok := serveToken
	prevRoot := getServeRoot()
	prevState := getFileMCPState()
	defer func() {
		serveToken = prevTok
		setServeRoot(prevRoot)
		setFileMCPState(prevState)
	}()

	_, tok, err := ensureServeToken()
	if err != nil {
		t.Fatal(err)
	}
	serveToken = tok

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/status", handleAdminStatus)
	mux.HandleFunc("/admin/root", handleAdminRoot)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	targetRoot := t.TempDir()
	spawned := false
	info, err := ensureFileMCPDaemonWith(targetRoot, srv.URL, "muse.exe", func(exe, root string) error {
		spawned = true
		return nil
	}, 2*time.Second, true)
	if err != nil {
		t.Fatalf("ensureFileMCPDaemonWith: %v", err)
	}
	if spawned {
		t.Fatal("should reuse existing daemon, not spawn a new one")
	}
	absTarget, _ := filepath.Abs(targetRoot)
	if info.Root != absTarget || getServeRoot() != absTarget {
		t.Fatalf("root not synced: info=%q serveRoot=%q want=%q", info.Root, getServeRoot(), absTarget)
	}
	st := getFileMCPState()
	if !st.Running || !st.Daemon {
		t.Fatalf("expected Running+Daemon state, got %+v", st)
	}
}

func TestEnsureFileMCPDaemonSpawnsWhenDown(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	prevTok := serveToken
	prevRoot := getServeRoot()
	prevState := getFileMCPState()
	defer func() {
		serveToken = prevTok
		setServeRoot(prevRoot)
		setFileMCPState(prevState)
	}()

	_, tok, err := ensureServeToken()
	if err != nil {
		t.Fatal(err)
	}
	serveToken = tok

	var online atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/status", func(w http.ResponseWriter, r *http.Request) {
		if !online.Load() {
			// Close connection abruptly before spawn completes to simulate not ready.
			hj, ok := w.(http.Hijacker)
			if ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		handleAdminStatus(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	spawnCalls := 0
	targetRoot := t.TempDir()
	_, err = ensureFileMCPDaemonWith(targetRoot, srv.URL, "muse.exe", func(exe, root string) error {
		spawnCalls++
		go func() {
			time.Sleep(100 * time.Millisecond)
			online.Store(true)
		}()
		return nil
	}, 3*time.Second, true)
	if err != nil {
		t.Fatalf("expected daemon to come online after spawn: %v", err)
	}
	if spawnCalls != 1 {
		t.Fatalf("spawnCalls = %d, want 1", spawnCalls)
	}
}

func TestRestartFileMCPDaemonGracefulCycle(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	prevTok := serveToken
	serveToken = "restart-test-token-123456"
	defer func() { serveToken = prevTok }()

	var online atomic.Bool
	online.Store(true)
	var shutdownCalled atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/status", func(w http.ResponseWriter, r *http.Request) {
		if !online.Load() {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
			return
		}
		handleAdminStatus(w, r)
	})
	mux.HandleFunc("/admin/shutdown", func(w http.ResponseWriter, r *http.Request) {
		shutdownCalled.Store(true)
		w.WriteHeader(http.StatusOK)
		go func() {
			time.Sleep(50 * time.Millisecond)
			online.Store(false)
		}()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	spawned := false
	hcRun := func(args ...string) (string, error) { return "", nil }
	err := restartFileMCPDaemonWith(srv.URL, serveToken, "muse.exe", hcRun, func(exe, root string) error {
		spawned = true
		go func() {
			time.Sleep(80 * time.Millisecond)
			online.Store(true)
		}()
		return nil
	}, 3*time.Second)
	if err != nil {
		t.Fatalf("restartFileMCPDaemonWith failed: %v", err)
	}
	if !shutdownCalled.Load() {
		t.Fatal("expected graceful /admin/shutdown to be called")
	}
	if !spawned {
		t.Fatal("expected new daemon to be spawned")
	}
}

func TestRestartFileMCPDaemonLegacyPortBusy(t *testing.T) {
	// Simulate an older muse binary without /admin/status or /admin/shutdown.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	hcRun := func(args ...string) (string, error) { return "", nil }
	err := restartFileMCPDaemonWith(srv.URL, "any-token-123456", "muse.exe", hcRun, func(exe, root string) error {
		t.Fatal("should not spawn while legacy port is still busy")
		return nil
	}, time.Second)
	if !errors.Is(err, errLegacyPortBusy) {
		t.Fatalf("expected errLegacyPortBusy, got %v", err)
	}
}

func TestEnvWithoutStripsCaseInsensitively(t *testing.T) {
	in := []string{"PATH=/usr/bin", "HC_TERMINAL_ID=t87", "hc_terminal_id=t92", "HOME=/root"}
	got := envWithout(in, "HC_TERMINAL_ID")
	if len(got) != 2 || got[0] != "PATH=/usr/bin" || got[1] != "HOME=/root" {
		t.Fatalf("envWithout = %v", got)
	}
}
