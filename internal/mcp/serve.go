package mcp

// File MCP server: muse.read/edit/write/exec/job + herdr.hc over HTTP
// JSON-RPC on 127.0.0.1:8765, root-confined, bearer serveToken, audit log.
// Exposed to Muse through Tailscale Serve HTTPS.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

// WireConfigHooks binds the config package's project/root/token callbacks to
// the file MCP server state. Call explicitly from the application entrypoint
// (cmd/muse/main.go) or TestMain so importing internal/mcp has no side effects.
func WireConfigHooks() {
	cfg.OnProjectChanged = SyncServeRoot
	cfg.ServeRootFunc = GetServeRoot
	cfg.ServeTokenFunc = GetServeToken
	cfg.AdminTokenFunc = GetAdminToken
}

var (
	serveRootMu sync.RWMutex
	serveRoot   string
	serveToken  string

	serveStateMu sync.RWMutex
	serveState   FileMCPState
	serveHTTP    *http.Server
	adminHTTP    *http.Server
	adminCleanup func()
	serveStopCh  chan struct{}

	auditMu sync.Mutex
)

// FileMCPState is what the TUI header/status shows about the file
// MCP in this process. Attempted distinguishes "not started here"
// from "start failed" (usually another muse already owns :8765).
type FileMCPState struct {
	Attempted bool
	Running   bool
	Daemon    bool
	Root      string
	URL       string
	Err       string
}

func GetFileMCPState() FileMCPState {
	serveStateMu.RLock()
	defer serveStateMu.RUnlock()
	st := serveState
	if st.Root == "" {
		st.Root = GetServeRoot()
	}
	return st
}

func SetFileMCPState(st FileMCPState) {
	serveStateMu.Lock()
	serveState = st
	serveStateMu.Unlock()
}

// FileMCPStatusText renders the state for header (short) or the
// welcome block / /status (detailed).
func FileMCPStatusText(detailed bool) string {
	st := GetFileMCPState()
	suffix := ""
	if st.Daemon {
		suffix = i18n.T("（daemon）")
	}
	switch {
	case st.Running && st.URL != "":
		if detailed {
			return i18n.T("file MCP: 執行中 127.0.0.1:8765") + suffix + " · " + st.URL + i18n.T(" · 根目錄 ") + st.Root
		}
		return i18n.T("file MCP: 執行中 :8765") + suffix
	case st.Running:
		if detailed {
			if st.Daemon {
				return i18n.T("file MCP: 執行中 127.0.0.1:8765（daemon）· 根目錄 ") + st.Root
			}
			return i18n.T("file MCP: 執行中 127.0.0.1:8765（Tailscale Serve 未啟動）· 根目錄 ") + st.Root
		}
		if st.Daemon {
			return i18n.T("file MCP: 執行中 :8765（daemon）")
		}
		return i18n.T("file MCP: 執行中 :8765（無 Serve）")
	case st.Attempted && strings.Contains(st.Err, "another muse"):
		if detailed {
			return i18n.T("file MCP: port 8765 已被占用（可能另一個 muse 執行中）· 根目錄 ") + st.Root
		}
		return i18n.T("file MCP: :8765 已被占用")
	case st.Attempted:
		if detailed {
			return i18n.T("file MCP: 未啟動（") + st.Err + i18n.T("）")
		}
		return i18n.T("file MCP: 未啟動")
	default:
		if detailed {
			return i18n.T("file MCP: 尚未啟動（雙擊 muse 或執行 muse serve）· 根目錄 ") + st.Root
		}
		return i18n.T("file MCP: 尚未啟動")
	}
}

// SetServeRoot switches the file MCP root (project switch). Safe to
// call before the server starts.
func SetServeRoot(path string) {
	serveRootMu.Lock()
	serveRoot = path
	serveRootMu.Unlock()
	serveStateMu.Lock()
	serveState.Root = path
	serveStateMu.Unlock()
}

// SyncServeRoot updates the local root and, if another muse instance
// (or the background daemon) owns :8765, best-effort notifies it over
// the authenticated local admin endpoint so TUI and Herdr stay in sync.
func SyncServeRoot(path string) {
	SetServeRoot(path)
	st := GetFileMCPState()
	if st.Running && !st.Daemon {
		return
	}
	SyncServeRootTo(ReadAdminAddr(), ReadExistingAdminToken(), path)
}

func SyncServeRootTo(baseURL, tok, path string) {
	if tok == "" {
		return
	}
	if baseURL == "" {
		return
	}
	body, err := json.Marshal(map[string]string{"root": path})
	if err != nil {
		return
	}
	client, targetBase := newAdminHTTPClient(baseURL, 500*time.Millisecond)
	req, err := http.NewRequest(http.MethodPost, targetBase+"/admin/root", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func ReadExistingToken() string {
	if b, err := os.ReadFile(filepath.Join(cfg.MuseHomeDir(), "muse-token.txt")); err == nil {
		if tok := strings.TrimSpace(string(b)); len(tok) >= 16 {
			return tok
		}
	}
	return ""
}

func EnsureServeToken() (tokPath, tok string, err error) {
	dir := cfg.EnsureMuseHomeDir()
	tokPath = filepath.Join(dir, "muse-token.txt")
	if b, readErr := os.ReadFile(tokPath); readErr == nil && len(strings.TrimSpace(string(b))) >= 16 {
		_ = cfg.ProtectControlFile(tokPath)
		return tokPath, strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 24)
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

func FileMCPStopChan() <-chan struct{} {
	serveStateMu.RLock()
	defer serveStateMu.RUnlock()
	return serveStopCh
}

func StopFileMCP() {
	DefaultJobManager.StopAll()
	serveStateMu.Lock()
	srv := serveHTTP
	serveHTTP = nil
	adm := adminHTTP
	adminHTTP = nil
	cleanup := adminCleanup
	adminCleanup = nil
	ch := serveStopCh
	serveStopCh = nil
	serveState.Running = false
	serveStateMu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if adm != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = adm.Shutdown(ctx)
		cancel()
	}
	if cleanup != nil {
		cleanup()
	}
	RemoveAdminAddr()
	if ch != nil {
		close(ch)
	}
}

func GetServeRoot() string {
	serveRootMu.RLock()
	defer serveRootMu.RUnlock()
	if serveRoot == "" {
		return cfg.ExeDir()
	}
	return serveRoot
}

func GetServeToken() string {
	serveRootMu.RLock()
	defer serveRootMu.RUnlock()
	return serveToken
}

func SetServeToken(tok string) {
	serveRootMu.Lock()
	serveToken = tok
	serveRootMu.Unlock()
}

// requireBearerAuth enforces constant-time Bearer token authentication
// shared by the MCP and local admin endpoints.
func requireBearerAuth(w http.ResponseWriter, r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+GetServeToken())) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

// FileMCPInfo summarizes the running file MCP for the wizard/status.
type FileMCPInfo struct {
	Root      string
	TokenPath string
	AdminAddr string
	ServeURL  string // tailscale serve https URL, "" if unavailable
	ServeErr  string
}

// StartFileMCP starts the MCP server on 127.0.0.1:8765 (only /mcp), starts
// the physically separated local Admin listener (Windows loopback HTTP port or
// Unix domain socket with peer UID verification), and best-effort runs
// `tailscale serve --bg 8765`.
func StartFileMCP(rootDir string) (*FileMCPInfo, error) {
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	SetServeRoot(abs)
	info := &FileMCPInfo{Root: abs}

	tokPath, tok, err := EnsureServeToken()
	if err != nil {
		return nil, err
	}
	info.TokenPath = tokPath
	SetServeToken(tok)

	_, admTok, err := EnsureAdminToken()
	if err != nil {
		return nil, err
	}
	SetAdminToken(admTok)

	CleanupStalePwshTempFiles()
	DefaultApprovalGate.InitFromDisk()

	// Public (Tailscale-proxied) MCP listener: ONLY /mcp is mounted.
	mcpMux := http.NewServeMux()
	mcpMux.HandleFunc("/mcp", HandleMCP)
	ln, err := net.Listen("tcp", "127.0.0.1:8765")
	if err != nil {
		wrapped := fmt.Errorf("file MCP port 8765: %w (another muse already running?)", err)
		SetFileMCPState(FileMCPState{Attempted: true, Root: abs, Err: wrapped.Error()})
		return info, wrapped
	}

	// Physically separated local-only Admin listener.
	admLn, admAddr, admCleanup, err := listenAdmin()
	if err != nil {
		_ = ln.Close()
		wrapped := fmt.Errorf("local admin listener: %w", err)
		SetFileMCPState(FileMCPState{Attempted: true, Root: abs, Err: wrapped.Error()})
		return info, wrapped
	}
	if err := WriteAdminAddr(admAddr); err != nil {
		admCleanup()
		_ = ln.Close()
		wrapped := fmt.Errorf("write admin.addr: %w", err)
		SetFileMCPState(FileMCPState{Attempted: true, Root: abs, Err: wrapped.Error()})
		return info, wrapped
	}
	info.AdminAddr = admAddr

	srv := &http.Server{Handler: mcpMux, ReadHeaderTimeout: 10 * time.Second}
	admSrv := &http.Server{Handler: NewAdminMux(), ReadHeaderTimeout: 10 * time.Second}
	serveStateMu.Lock()
	serveHTTP = srv
	adminHTTP = admSrv
	adminCleanup = admCleanup
	serveStopCh = make(chan struct{})
	serveStateMu.Unlock()
	go srv.Serve(ln)
	go admSrv.Serve(admLn)
	DefaultJobManager.Init(filepath.Join(cfg.EnsureMuseHomeDir(), "jobs"))
	DefaultJobManager.ResumeNotifications()
	SetFileMCPState(FileMCPState{Attempted: true, Running: true, Root: abs})

	tsCmd := exec.Command("tailscale", "serve", "--bg", "8765")
	cfg.HideCmdWindow(tsCmd)
	if out, err := tsCmd.CombinedOutput(); err == nil {
		if m := regexp.MustCompile(`https://[^\s]+`).FindString(string(out)); m != "" {
			info.ServeURL = m
		}
	} else {
		info.ServeErr = strings.TrimSpace(string(out))
		if info.ServeErr == "" {
			info.ServeErr = err.Error()
		}
	}
	SetFileMCPState(FileMCPState{
		Attempted: true, Running: true, Root: abs,
		URL: info.ServeURL, Err: info.ServeErr,
	})
	return info, nil
}

// --- MCP JSON-RPC ---

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func HandleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireBearerAuth(w, r) {
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	var req rpcReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, nil, -32700, "parse error")
		return
	}
	switch req.Method {
	case "initialize":
		writeResult(w, req.ID, map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "muse", "version": "2.0.0"},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		writeResult(w, req.ID, map[string]any{"tools": ToolDefs()})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeErr(w, req.ID, -32602, "bad params")
			return
		}
		text, err := CallTool(p.Name, p.Arguments)
		Audit(p.Name+" "+AuditTarget(p.Arguments), err)
		if err != nil {
			writeResult(w, req.ID, map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "error: " + err.Error()}},
				"isError": true,
			})
			return
		}
		writeResult(w, req.ID, map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}},
		})
	default:
		writeErr(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

func writeResult(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func writeErr(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg},
	})
}

func HandleAdminRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	var req struct {
		Root string `json:"root"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Root) == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	resolved, err := cfg.ResolveProjectRoot(req.Root)
	if err != nil {
		http.Error(w, "forbidden: "+err.Error(), http.StatusForbidden)
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		http.Error(w, "root is not a directory", http.StatusBadRequest)
		return
	}
	SetServeRoot(resolved)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "root": resolved})
}

func HandleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	st := GetFileMCPState()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(DaemonStatus{
		OK:      true,
		Root:    GetServeRoot(),
		Version: cfg.BuildVersion,
		PID:     os.Getpid(),
		URL:     st.URL,
	})
}

func HandleAdminShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go StopFileMCP()
}

// AuditTarget is a short, single-line summary of a tool call's
// target for the audit log / TUI activity feed. Never includes
// file contents or message bodies.
func AuditTarget(args map[string]any) string {
	projPrefix := ""
	if p := strings.TrimSpace(strArg(args, "project")); p != "" {
		projPrefix = "[" + filepath.Base(p) + "] "
	}
	for _, key := range []string{"path", "command", "argv", "args"} {
		v, ok := args[key]
		if !ok {
			continue
		}
		var text string
		switch t := v.(type) {
		case string:
			text = t
		case []any:
			parts := make([]string, 0, len(t))
			for _, e := range t {
				if s, ok := e.(string); ok {
					parts = append(parts, s)
				}
			}
			text = strings.Join(parts, " ")
		}
		text = strings.Join(strings.Fields(text), " ")
		if len(text) > 80 {
			text = text[:80] + "…"
		}
		if text != "" {
			return projPrefix + text
		}
	}
	return strings.TrimSpace(projPrefix)
}

func Audit(tool string, err error) {
	auditMu.Lock()
	defer auditMu.Unlock()
	p := filepath.Join(cfg.EnsureMuseHomeDir(), "muse-audit.log")
	f, e := cfg.OpenFileNoFollow(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if e != nil {
		return
	}
	defer f.Close()
	status := "ok"
	if err != nil {
		status = "error: " + cfg.RedactSensitiveOutput(err.Error())
	}
	cleanTool := cfg.RedactSensitiveOutput(tool)
	fmt.Fprintf(f, "%s %s %s\n", time.Now().Format(time.RFC3339), cleanTool, status)
}
