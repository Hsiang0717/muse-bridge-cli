package mcp

// Physically separated local admin control plane:
//   - Windows: dedicated loopback HTTP port (127.0.0.1:8766 default, dynamic
//     fallback) persisted to DACL-protected MUSE_HOME/admin.addr.
//   - Unix (macOS/Linux): Unix Domain Socket (0o600, parent 0o700) with peer
//     UID verification (SO_PEERCRED / LOCAL_PEERCRED).
// Every /admin/* endpoint requires the separate admin-token.txt bearer token,
// rejects browser Origin and proxy/Tailscale headers, and enforces loopback Host
// on TCP listeners.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cfg "muse/internal/config"
)

const (
	AdminTokenFileName = "admin-token.txt"
	AdminAddrFileName  = "admin.addr"
	AdminDefaultAddr   = "127.0.0.1:8766"
)

var (
	adminTokenMu sync.RWMutex
	adminToken   string
)

// GetAdminToken returns the active in-memory admin token.
func GetAdminToken() string {
	adminTokenMu.RLock()
	defer adminTokenMu.RUnlock()
	return adminToken
}

// SetAdminToken sets the active in-memory admin token.
func SetAdminToken(tok string) {
	adminTokenMu.Lock()
	adminToken = tok
	adminTokenMu.Unlock()
}

// ReadExistingAdminToken reads MUSE_HOME/admin-token.txt if present and valid.
func ReadExistingAdminToken() string {
	p := filepath.Join(cfg.MuseHomeDir(), AdminTokenFileName)
	f, err := cfg.OpenFileNoFollow(p, os.O_RDONLY, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 256)
	n, _ := f.Read(buf)
	if tok := strings.TrimSpace(string(buf[:n])); len(tok) >= 16 {
		return tok
	}
	return ""
}

// EnsureAdminToken loads or generates MUSE_HOME/admin-token.txt with strict OS
// permissions (Windows DACL / Unix 0o600).
func EnsureAdminToken() (tokPath, tok string, err error) {
	dir := cfg.EnsureMuseHomeDir()
	tokPath = filepath.Join(dir, AdminTokenFileName)
	if existing := ReadExistingAdminToken(); existing != "" {
		_ = cfg.ProtectControlFile(tokPath)
		return tokPath, existing, nil
	}
	buf := make([]byte, 32)
	if _, randErr := rand.Read(buf); randErr != nil {
		return "", "", randErr
	}
	tok = hex.EncodeToString(buf)
	if writeErr := cfg.WriteFileAtomic(tokPath, []byte(tok+"\n"), 0o600); writeErr != nil {
		return "", "", writeErr
	}
	_ = cfg.ProtectControlFile(tokPath)
	return tokPath, tok, nil
}

// WriteAdminAddr persists the active admin listener endpoint atomically.
func WriteAdminAddr(addr string) error {
	dir := cfg.EnsureMuseHomeDir()
	p := filepath.Join(dir, AdminAddrFileName)
	if err := cfg.WriteFileAtomic(p, []byte(strings.TrimSpace(addr)+"\n"), 0o600); err != nil {
		return err
	}
	_ = cfg.ProtectControlFile(p)
	return nil
}

// RemoveAdminAddr deletes MUSE_HOME/admin.addr on daemon shutdown.
func RemoveAdminAddr() {
	_ = os.Remove(filepath.Join(cfg.MuseHomeDir(), AdminAddrFileName))
}

// ReadAdminAddr returns the persisted admin listener endpoint (e.g.
// "http://127.0.0.1:8766" or "unix:///.../admin.sock"), or "".
func ReadAdminAddr() string {
	p := filepath.Join(cfg.MuseHomeDir(), AdminAddrFileName)
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// isLoopbackHost reports whether hostHeader (with optional port) names a
// loopback address (127.0.0.1, localhost, or ::1).
func isLoopbackHost(hostHeader string) bool {
	h := strings.TrimSpace(hostHeader)
	if h == "" {
		return false
	}
	if parsed, _, err := net.SplitHostPort(h); err == nil {
		h = parsed
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// hasForbiddenProxyOrOriginHeaders rejects browser Origin and any proxy/Tailscale
// forwarding headers on the local admin listener.
func hasForbiddenProxyOrOriginHeaders(h http.Header) bool {
	if strings.TrimSpace(h.Get("Origin")) != "" {
		return true
	}
	if strings.TrimSpace(h.Get("Forwarded")) != "" {
		return true
	}
	for k := range h {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "tailscale-") || strings.HasPrefix(lk, "x-forwarded-") {
			return true
		}
	}
	return false
}

// isUnixSocketRequest reports whether r arrived over a Unix domain socket.
func isUnixSocketRequest(r *http.Request) bool {
	return r.RemoteAddr == "@" || strings.HasPrefix(r.RemoteAddr, "/") ||
		strings.Contains(r.RemoteAddr, ".sock")
}

// requireAdminAuth enforces strict local-only admin authentication:
//   - rejects Origin / Forwarded / Tailscale-* / X-Forwarded-* headers (403)
//   - requires loopback Host on TCP listeners (403)
//   - requires constant-time Bearer match against admin-token.txt (401)
func requireAdminAuth(w http.ResponseWriter, r *http.Request) bool {
	if hasForbiddenProxyOrOriginHeaders(r.Header) {
		http.Error(w, "forbidden: proxy or origin header rejected", http.StatusForbidden)
		return false
	}
	if !isUnixSocketRequest(r) && !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden: non-loopback host rejected", http.StatusForbidden)
		return false
	}
	want := GetAdminToken()
	if len(want) < 16 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	auth := r.Header.Get("Authorization")
	if subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+want)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

// newAdminHTTPClient builds an HTTP client targeting either a unix:// socket
// endpoint or an http://127.0.0.1:<port> endpoint, returning (client, baseURL).
func newAdminHTTPClient(endpoint string, timeout time.Duration) (*http.Client, string) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if strings.HasPrefix(endpoint, "unix://") {
		sockPath := strings.TrimPrefix(endpoint, "unix://")
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		}
		return &http.Client{Transport: tr, Timeout: timeout}, "http://localhost"
	}
	return &http.Client{Timeout: timeout}, strings.TrimRight(endpoint, "/")
}

// NewAdminMux mounts all local admin routes. Never mounted on the :8765 MCP listener.
func NewAdminMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/admin/root", HandleAdminRoot)
	mux.HandleFunc("/admin/status", HandleAdminStatus)
	mux.HandleFunc("/admin/jobs", HandleAdminJobs)
	mux.HandleFunc("/admin/jobs/audit", HandleAdminJobsAudit)
	mux.HandleFunc("/admin/jobs/", HandleAdminJobKill)
	mux.HandleFunc("/admin/closed-jobs", HandleAdminClosedJobs)
	mux.HandleFunc("/admin/closed-jobs/draft", HandleAdminClosedJobsDraft)
	mux.HandleFunc("/admin/closed-jobs/seal", HandleAdminClosedJobsSeal)
	mux.HandleFunc("/admin/closed-jobs/unseal", HandleAdminClosedJobsUnseal)
	mux.HandleFunc("/admin/closed-jobs/run", HandleAdminClosedJobsRun)
	mux.HandleFunc("/admin/closed-jobs/import-legacy", HandleAdminClosedJobsImportLegacy)
	mux.HandleFunc("/admin/outbox", HandleAdminOutbox)
	mux.HandleFunc("/admin/outbox/", HandleAdminOutboxAction)
	mux.HandleFunc("/admin/shutdown", HandleAdminShutdown)
	mux.HandleFunc("/admin/approvals/pending", HandleAdminApprovalsPending)
	mux.HandleFunc("/admin/approvals/decide", HandleAdminApprovalsDecide)
	mux.HandleFunc("/admin/approvals/grants", HandleAdminApprovalsGrants)
	mux.HandleFunc("/admin/approvals/grants/", HandleAdminApprovalsGrants)
	mux.HandleFunc("/admin/approvals/policy", HandleAdminApprovalsPolicy)
	mux.HandleFunc("/admin/approvals/policy/ack-reload", HandleAdminApprovalsAckReload)
	mux.HandleFunc("/admin/approvals/mode", HandleAdminApprovalsMode)
	mux.HandleFunc("/admin/approvals/heartbeat", HandleAdminApprovalsHeartbeat)
	return mux
}
