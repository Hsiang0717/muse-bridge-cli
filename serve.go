package main

// File MCP server: muse.read/edit/write/exec + herdr.hc over HTTP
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
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	serveRootMu sync.RWMutex
	serveRoot   string
	serveToken  string

	serveStateMu sync.RWMutex
	serveState   fileMCPState
	serveHTTP    *http.Server
	serveStopCh  chan struct{}

	auditMu sync.Mutex
)

// fileMCPState is what the TUI header/status shows about the file
// MCP in this process. Attempted distinguishes "not started here"
// from "start failed" (usually another muse already owns :8765).
type fileMCPState struct {
	Attempted bool
	Running   bool
	Daemon    bool
	Root      string
	URL       string
	Err       string
}

func getFileMCPState() fileMCPState {
	serveStateMu.RLock()
	defer serveStateMu.RUnlock()
	st := serveState
	if st.Root == "" {
		st.Root = getServeRoot()
	}
	return st
}

func setFileMCPState(st fileMCPState) {
	serveStateMu.Lock()
	serveState = st
	serveStateMu.Unlock()
}

// fileMCPStatusText renders the state for header (short) or the
// welcome block / /status (detailed).
func fileMCPStatusText(detailed bool) string {
	st := getFileMCPState()
	suffix := ""
	if st.Daemon {
		suffix = "（daemon）"
	}
	switch {
	case st.Running && st.URL != "":
		if detailed {
			return "file MCP: 執行中 127.0.0.1:8765" + suffix + " · " + st.URL + " · 根目錄 " + st.Root
		}
		return "file MCP: 執行中 :8765" + suffix
	case st.Running:
		if detailed {
			if st.Daemon {
				return "file MCP: 執行中 127.0.0.1:8765（daemon）· 根目錄 " + st.Root
			}
			return "file MCP: 執行中 127.0.0.1:8765（Tailscale Serve 未啟動）· 根目錄 " + st.Root
		}
		if st.Daemon {
			return "file MCP: 執行中 :8765（daemon）"
		}
		return "file MCP: 執行中 :8765（無 Serve）"
	case st.Attempted && strings.Contains(st.Err, "another muse"):
		if detailed {
			return "file MCP: port 8765 已被占用（可能另一個 muse 執行中）· 根目錄 " + st.Root
		}
		return "file MCP: :8765 已被占用"
	case st.Attempted:
		if detailed {
			return "file MCP: 未啟動（" + st.Err + "）"
		}
		return "file MCP: 未啟動"
	default:
		if detailed {
			return "file MCP: 尚未啟動（雙擊 muse 或執行 muse serve）· 根目錄 " + st.Root
		}
		return "file MCP: 尚未啟動"
	}
}

// setServeRoot switches the file MCP root (project switch). Safe to
// call before the server starts.
func setServeRoot(path string) {
	serveRootMu.Lock()
	serveRoot = path
	serveRootMu.Unlock()
	serveStateMu.Lock()
	serveState.Root = path
	serveStateMu.Unlock()
}

// syncServeRoot updates the local root and, if another muse instance
// (or the background daemon) owns :8765, best-effort notifies it over
// the authenticated local admin endpoint so TUI and Herdr stay in sync.
func syncServeRoot(path string) {
	setServeRoot(path)
	st := getFileMCPState()
	if st.Running && !st.Daemon {
		return
	}
	syncServeRootTo(mcpDefaultURL, readExistingToken(), path)
}

func syncServeRootTo(baseURL, tok, path string) {
	if tok == "" {
		return
	}
	if baseURL == "" {
		baseURL = mcpDefaultURL
	}
	body, err := json.Marshal(map[string]string{"root": path})
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(baseURL, "/")+"/admin/root", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func readExistingToken() string {
	dir := exeDir()
	for _, name := range []string{"muse-token.txt", "muse-agent-token.txt"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			if tok := strings.TrimSpace(string(b)); len(tok) >= 16 {
				return tok
			}
		}
	}
	return ""
}

func ensureServeToken() (tokPath, tok string, err error) {
	dir := exeDir()
	legacy := filepath.Join(dir, "muse-agent-token.txt")
	tokPath = filepath.Join(dir, "muse-token.txt")
	if _, statErr := os.Stat(tokPath); os.IsNotExist(statErr) {
		if _, legErr := os.Stat(legacy); legErr == nil {
			tokPath = legacy
		}
	}
	if b, readErr := os.ReadFile(tokPath); readErr == nil && len(strings.TrimSpace(string(b))) >= 16 {
		return tokPath, strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 24)
	if _, randErr := rand.Read(buf); randErr != nil {
		return "", "", randErr
	}
	tok = hex.EncodeToString(buf)
	if writeErr := os.WriteFile(tokPath, []byte(tok+"\n"), 0o600); writeErr != nil {
		return "", "", writeErr
	}
	return tokPath, tok, nil
}

func fileMCPStopChan() <-chan struct{} {
	serveStateMu.RLock()
	defer serveStateMu.RUnlock()
	return serveStopCh
}

func stopFileMCP() {
	serveStateMu.Lock()
	srv := serveHTTP
	serveHTTP = nil
	ch := serveStopCh
	serveStopCh = nil
	serveState.Running = false
	serveStateMu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ch != nil {
		close(ch)
	}
}

func getServeRoot() string {
	serveRootMu.RLock()
	defer serveRootMu.RUnlock()
	if serveRoot == "" {
		return exeDir()
	}
	return serveRoot
}

func getServeToken() string {
	serveRootMu.RLock()
	defer serveRootMu.RUnlock()
	return serveToken
}

func setServeToken(tok string) {
	serveRootMu.Lock()
	serveToken = tok
	serveRootMu.Unlock()
}

// requireBearerAuth enforces constant-time Bearer token authentication
// shared by the MCP and local admin endpoints.
func requireBearerAuth(w http.ResponseWriter, r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if subtle.ConstantTimeCompare([]byte(auth), []byte("Bearer "+getServeToken())) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

// fileMCPInfo summarizes the running file MCP for the wizard/status.
type fileMCPInfo struct {
	Root      string
	TokenPath string
	ServeURL  string // tailscale serve https URL, "" if unavailable
	ServeErr  string
}

// startFileMCP starts the server in the background and best-effort
// runs `tailscale serve --bg 8765`. Token file lives next to the exe
// (muse-token.txt; legacy muse-agent-token.txt is reused if present
// so an already-registered connector keeps working).
func startFileMCP(rootDir string) (*fileMCPInfo, error) {
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	setServeRoot(abs)
	info := &fileMCPInfo{Root: abs}

	tokPath, tok, err := ensureServeToken()
	if err != nil {
		return nil, err
	}
	info.TokenPath = tokPath
	setServeToken(tok)

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", handleMCP)
	mux.HandleFunc("/admin/root", handleAdminRoot)
	mux.HandleFunc("/admin/status", handleAdminStatus)
	mux.HandleFunc("/admin/shutdown", handleAdminShutdown)
	ln, err := net.Listen("tcp", "127.0.0.1:8765")
	if err != nil {
		wrapped := fmt.Errorf("file MCP port 8765: %w (another muse already running?)", err)
		setFileMCPState(fileMCPState{Attempted: true, Root: abs, Err: wrapped.Error()})
		return info, wrapped
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	serveStateMu.Lock()
	serveHTTP = srv
	serveStopCh = make(chan struct{})
	serveStateMu.Unlock()
	go srv.Serve(ln)
	setFileMCPState(fileMCPState{Attempted: true, Running: true, Root: abs})

	tsCmd := exec.Command("tailscale", "serve", "--bg", "8765")
	hideCmdWindow(tsCmd)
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
	setFileMCPState(fileMCPState{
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

func handleMCP(w http.ResponseWriter, r *http.Request) {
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
		writeResult(w, req.ID, map[string]any{"tools": toolDefs()})
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeErr(w, req.ID, -32602, "bad params")
			return
		}
		text, err := callTool(p.Name, p.Arguments)
		audit(p.Name+" "+auditTarget(p.Arguments), err)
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

func handleAdminRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireBearerAuth(w, r) {
		return
	}
	var req struct {
		Root string `json:"root"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Root) == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	abs, err := filepath.Abs(req.Root)
	if err != nil {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		http.Error(w, "root is not a directory", http.StatusBadRequest)
		return
	}
	setServeRoot(abs)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "root": abs})
}

func handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireBearerAuth(w, r) {
		return
	}
	st := getFileMCPState()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(daemonStatus{
		OK:      true,
		Root:    getServeRoot(),
		Version: buildVersion,
		PID:     os.Getpid(),
		URL:     st.URL,
	})
}

func handleAdminShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireBearerAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go stopFileMCP()
}

// auditTarget is a short, single-line summary of a tool call's
// target for the audit log / TUI activity feed. Never includes
// file contents or message bodies.
func auditTarget(args map[string]any) string {
	projPrefix := ""
	if p := strings.TrimSpace(strArg(args, "project")); p != "" {
		projPrefix = "[" + filepath.Base(p) + "] "
	}
	for _, key := range []string{"path", "command", "args"} {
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

func audit(tool string, err error) {
	auditMu.Lock()
	defer auditMu.Unlock()
	f, e := os.OpenFile(filepath.Join(exeDir(), "muse-audit.log"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if e != nil {
		return
	}
	defer f.Close()
	status := "ok"
	if err != nil {
		status = "error: " + err.Error()
	}
	fmt.Fprintf(f, "%s %s %s\n", time.Now().Format(time.RFC3339), tool, status)
}

func toolDefs() []any {
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "number"}
	proj := map[string]any{"type": "string", "description": "Optional registered project name, path, or git worktree path. Defaults to current serve root."}
	obj := func(props map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	return []any{
		map[string]any{"name": "muse.read", "description": "Read a file or list a directory under the root.",
			"inputSchema": obj(map[string]any{"path": str, "offset": num, "limit": num, "project": proj}, "path")},
		map[string]any{"name": "muse.edit", "description": "Replace first occurrence of old_text with new_text.",
			"inputSchema": obj(map[string]any{"path": str, "old_text": str, "new_text": str, "project": proj}, "path", "old_text", "new_text")},
		map[string]any{"name": "muse.write", "description": "Write a file (overwrite or append), creating parent dirs.",
			"inputSchema": obj(map[string]any{"path": str, "content": str, "mode": str, "project": proj}, "path", "content")},
		map[string]any{"name": "muse.exec", "description": "Run a shell command in the root.",
			"inputSchema": obj(map[string]any{"command": str, "timeout_seconds": num, "project": proj}, "command")},
		map[string]any{"name": "herdr.hc", "description": "Run Herdr hc with an args array (attach rejected). Sends carry the muse source tag; send results append the target foreground program.",
			"inputSchema": obj(map[string]any{
				"args":  map[string]any{"type": "array", "items": str},
				"stdin": str, "timeout_seconds": num, "project": proj}, "args")},
	}
}

// --- tools ---

func resolve(path string) (string, error) {
	return resolveInRoot(getServeRoot(), path)
}

func resolveInRoot(rootDir, path string) (string, error) {
	root := filepath.Clean(rootDir)
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(root, path)
	}
	full = filepath.Clean(full)
	if !isWithinRoot(root, full) {
		return "", fmt.Errorf("path escapes root: %s", path)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root
	}
	realFull, err := evalSymlinksOrAncestor(full)
	if err != nil {
		return "", fmt.Errorf("path escapes root: %s", path)
	}
	if !isWithinRoot(realRoot, realFull) {
		return "", fmt.Errorf("path escapes root via symlink: %s", path)
	}
	return realFull, nil
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// evalSymlinksOrAncestor resolves symlinks on path, or on its nearest
// existing ancestor when creating new files/directories.
func evalSymlinksOrAncestor(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	}
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), nil
		}
	}
}

func strArg(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func callTool(name string, args map[string]any) (string, error) {
	root, err := resolveProjectRoot(strArg(args, "project"))
	if err != nil {
		return "", err
	}
	switch name {
	case "muse.read":
		full, err := resolveInRoot(root, strArg(args, "path"))
		if err != nil {
			return "", err
		}
		info, err := os.Stat(full)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			entries, err := os.ReadDir(full)
			if err != nil {
				return "", err
			}
			var lines []string
			for _, e := range entries {
				kind := "file"
				if e.IsDir() {
					kind = "dir"
				}
				lines = append(lines, kind+"\t"+e.Name())
			}
			return strings.Join(lines, "\n"), nil
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return "", err
		}
		lines := strings.Split(string(b), "\n")
		offset := 1
		if v, ok := args["offset"].(float64); ok && v > 1 {
			offset = int(v)
		}
		if offset > len(lines) {
			return "", nil
		}
		lines = lines[offset-1:]
		if v, ok := args["limit"].(float64); ok && v > 0 && int(v) < len(lines) {
			lines = lines[:int(v)]
		}
		return strings.Join(lines, "\n"), nil
	case "muse.edit":
		full, err := resolveInRoot(root, strArg(args, "path"))
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return "", err
		}
		old := strArg(args, "old_text")
		if !strings.Contains(string(b), old) {
			return "", fmt.Errorf("old_text not found")
		}
		out := strings.Replace(string(b), old, strArg(args, "new_text"), 1)
		if err := os.WriteFile(full, []byte(out), 0o644); err != nil {
			return "", err
		}
		recordDiff(strArg(args, "path"), string(b), out)
		return "edited " + strArg(args, "path"), nil
	case "muse.write":
		full, err := resolveInRoot(root, strArg(args, "path"))
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return "", err
		}
		oldBytes, _ := os.ReadFile(full)
		if strArg(args, "mode") == "append" {
			f, err := os.OpenFile(full, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				return "", err
			}
			defer f.Close()
			if _, err := f.WriteString(strArg(args, "content")); err != nil {
				return "", err
			}
		} else if err := os.WriteFile(full, []byte(strArg(args, "content")), 0o644); err != nil {
			return "", err
		}
		if strArg(args, "mode") == "append" {
			recordDiff(strArg(args, "path"), string(oldBytes), string(oldBytes)+strArg(args, "content"))
		} else {
			recordDiff(strArg(args, "path"), string(oldBytes), strArg(args, "content"))
		}
		return "wrote " + strArg(args, "path"), nil
	case "muse.exec":
		timeout := 60 * time.Second
		if v, ok := args["timeout_seconds"].(float64); ok && v >= 1 && v <= 600 {
			timeout = time.Duration(v) * time.Second
		}
		return runShellInDir(root, strArg(args, "command"), timeout)
	case "herdr.hc":
		raw, _ := args["args"].([]any)
		var argv []string
		for _, a := range raw {
			s, _ := a.(string)
			argv = append(argv, s)
		}
		if len(argv) > 0 && argv[0] == "attach" {
			return "", fmt.Errorf("interactive attach is not supported")
		}
		timeout := 60 * time.Second
		if v, ok := args["timeout_seconds"].(float64); ok && v >= 1 && v <= 600 {
			timeout = time.Duration(v) * time.Second
		}
		cmd := exec.Command("hc", argv...)
		hideCmdWindow(cmd)
		cmd.Dir = root
		// Source tag: with HC_TERMINAL_ID set, hc wraps sends in
		// <hc from="tXX muse"> instead of looking like user input.
		cmd.Env = hcEnv(os.Environ(), museTerminalID())
		if s := strArg(args, "stdin"); s != "" {
			cmd.Stdin = strings.NewReader(s)
		}
		// Warn, never block: attach the target's foreground program
		// to send results so the caller sees what received it
		// (a TUI/agent is not a shell).
		target := parseHCSendTarget(argv)
		info := ""
		if target != "" {
			info = hcTargetInfo(target, cmd.Env)
		}
		out, err := runCmd(cmd, timeout)
		if info != "" {
			if out != "" && !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			out += info + "\n"
		}
		return out, err
	}
	return "", fmt.Errorf("unknown tool: %s", name)
}

func runShell(command string, timeout time.Duration) (string, error) {
	return runShellInDir(getServeRoot(), command, timeout)
}

func runShellInDir(dir, command string, timeout time.Duration) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", command)
	} else {
		cmd = exec.Command("sh", "-c", command)
	}
	hideCmdWindow(cmd)
	cmd.Dir = dir
	return runCmd(cmd, timeout)
}

const maxCmdOutputBytes = 1 << 20 // 1 MiB cap to prevent OOM on runaway commands

type boundedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if b.truncated {
		for len(s) > 0 {
			r, size := utf8.DecodeLastRuneInString(s)
			if r != utf8.RuneError || size != 1 {
				break
			}
			s = s[:len(s)-1]
		}
		s += "\n…（輸出超過 1MB 已截斷）"
	}
	return s
}

func runCmd(cmd *exec.Cmd, timeout time.Duration) (string, error) {
	done := make(chan error, 1)
	out := &boundedBuffer{limit: maxCmdOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		text := out.String()
		if err != nil {
			return text, fmt.Errorf("%v\n%s", err, text)
		}
		return text, nil
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return out.String(), fmt.Errorf("timeout after %s", timeout)
	}
}
