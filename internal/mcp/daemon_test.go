package mcp

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func TestAdminStatusAndShutdown(t *testing.T) {
	const tok = "daemon-test-token-123456"
	withAdminToken(t, tok)
	root := t.TempDir()
	withServeRoot(t, root)
	withFileMCPState(t, FileMCPState{Attempted: true, Running: true, Root: root, URL: "https://example.ts.net"})
	serveStateMu.Lock()
	stopCh := make(chan struct{})
	serveStopCh = stopCh
	serveStateMu.Unlock()
	t.Cleanup(func() {
		serveStateMu.Lock()
		serveStopCh = nil
		serveStateMu.Unlock()
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/status", HandleAdminStatus)
	mux.HandleFunc("/admin/shutdown", HandleAdminShutdown)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Unauthorized status probe falls back to Legacy=true (HTTP answered 401).
	unauth := ProbeFileMCPDetail(srv.URL, "wrong-token")
	if !unauth.Reachable || !unauth.Legacy {
		t.Fatalf("expected Reachable+Legacy on 401, got %+v", unauth)
	}

	// Authorized status probe returns daemon details.
	ok := ProbeFileMCPDetail(srv.URL, tok)
	if !ok.Reachable || ok.Legacy || !ok.Status.OK || ok.Status.Root != root || ok.Status.URL != "https://example.ts.net" {
		t.Fatalf("unexpected status probe: %+v", ok)
	}

	// Unauthorized shutdown must be rejected.
	if RequestDaemonShutdown(srv.URL, "wrong-token") {
		t.Fatal("unauthorized shutdown should return false")
	}

	// Authorized shutdown succeeds and closes FileMCPStopChan.
	if !RequestDaemonShutdown(srv.URL, tok) {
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
	withServeRoot(t, GetServeRoot())
	withFileMCPState(t, GetFileMCPState())

	_, tok, err := EnsureAdminToken()
	if err != nil {
		t.Fatal(err)
	}
	withAdminToken(t, tok)

	mux := http.NewServeMux()
	mux.HandleFunc("/admin/status", HandleAdminStatus)
	mux.HandleFunc("/admin/root", HandleAdminRoot)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	targetRoot := t.TempDir()
	cfg.MutateForTest(func(c *cfg.Config) {
		c.Projects = append(c.Projects, cfg.Project{Name: "target", Path: targetRoot})
	})
	spawned := false
	info, err := EnsureFileMCPDaemonWith(targetRoot, srv.URL, "muse.exe", func(exe, root string) error {
		spawned = true
		return nil
	}, 2*time.Second, true)
	if err != nil {
		t.Fatalf("EnsureFileMCPDaemonWith: %v", err)
	}
	if spawned {
		t.Fatal("should reuse existing daemon, not spawn a new one")
	}
	if !cfg.SamePath(info.Root, targetRoot) || !cfg.SamePath(GetServeRoot(), targetRoot) {
		t.Fatalf("root not synced: info=%q serveRoot=%q want=%q", info.Root, GetServeRoot(), targetRoot)
	}
	st := GetFileMCPState()
	if !st.Running || !st.Daemon {
		t.Fatalf("expected Running+Daemon state, got %+v", st)
	}
}

func TestEnsureFileMCPDaemonSpawnsWhenDown(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, GetServeRoot())
	withFileMCPState(t, GetFileMCPState())

	_, tok, err := EnsureAdminToken()
	if err != nil {
		t.Fatal(err)
	}
	withAdminToken(t, tok)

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
		HandleAdminStatus(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	spawnCalls := 0
	targetRoot := t.TempDir()
	_, err = EnsureFileMCPDaemonWith(targetRoot, srv.URL, "muse.exe", func(exe, root string) error {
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
	const tok = "restart-test-token-123456"
	withAdminToken(t, tok)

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
		HandleAdminStatus(w, r)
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
	err := RestartFileMCPDaemonWith(srv.URL, tok, "muse.exe", hcRun, func(exe, root string) error {
		spawned = true
		go func() {
			time.Sleep(80 * time.Millisecond)
			online.Store(true)
		}()
		return nil
	}, 3*time.Second)
	if err != nil {
		t.Fatalf("RestartFileMCPDaemonWith failed: %v", err)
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
	err := RestartFileMCPDaemonWith(srv.URL, "any-token-123456", "muse.exe", hcRun, func(exe, root string) error {
		t.Fatal("should not spawn while legacy port is still busy")
		return nil
	}, time.Second)
	if !errors.Is(err, ErrLegacyPortBusy) {
		t.Fatalf("expected ErrLegacyPortBusy, got %v", err)
	}
}

func TestEnvWithoutStripsCaseInsensitively(t *testing.T) {
	in := []string{"PATH=/usr/bin", "HC_TERMINAL_ID=t87", "hc_terminal_id=t92", "HOME=/root"}
	got := EnvWithout(in, "HC_TERMINAL_ID")
	if len(got) != 2 || got[0] != "PATH=/usr/bin" || got[1] != "HOME=/root" {
		t.Fatalf("EnvWithout = %v", got)
	}
}
