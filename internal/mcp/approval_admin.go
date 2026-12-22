package mcp

// Local admin HTTP handlers and client helpers for Approval Gate IPC.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

func matchRegexSafe(pattern, text string) (bool, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return false, err
	}
	return re.MatchString(text), nil
}

func HandleAdminApprovalsPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	DefaultApprovalGate.TouchTUIHeartbeat()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(DefaultApprovalGate.AdminState())
}

func HandleAdminApprovalsHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	DefaultApprovalGate.TouchTUIHeartbeat()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func HandleAdminApprovalsDecide(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	var req DecideRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	res := DefaultApprovalGate.Decide(req)
	w.Header().Set("Content-Type", "application/json")
	if !res.OK {
		w.WriteHeader(http.StatusConflict)
	}
	_ = json.NewEncoder(w).Encode(res)
}

func HandleAdminApprovalsGrants(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuth(w, r) {
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/admin/approvals/grants")
	id = strings.TrimPrefix(id, "/")
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "grants": DefaultApprovalGate.ListGrants()})
	case http.MethodDelete:
		ok := DefaultApprovalGate.RevokeGrant(id)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": ok})
	default:
		http.Error(w, "GET or DELETE only", http.StatusMethodNotAllowed)
	}
}

func HandleAdminApprovalsPolicy(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		DefaultApprovalGate.mu.Lock()
		DefaultApprovalGate.ensureInitLocked()
		p := DefaultApprovalGate.policy
		st := DefaultApprovalGate.policyStatus
		diff := DefaultApprovalGate.policyDiff
		issues := DefaultApprovalGate.policyIssues
		DefaultApprovalGate.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"status": st,
			"policy": p,
			"diff":   diff,
			"issues": issues,
		})
	case http.MethodPut:
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		val, err := DefaultApprovalGate.ApplyPolicyBytes(raw)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "issues": val.Issues})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "issues": val.Issues})
	default:
		http.Error(w, "GET or PUT only", http.StatusMethodNotAllowed)
	}
}

func HandleAdminApprovalsAckReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := DefaultApprovalGate.AckPolicyReload(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func HandleAdminApprovalsMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	var req struct {
		Profile      string `json:"profile,omitempty"`
		PauseMinutes int    `json:"pause_minutes,omitempty"`
		Locked       *bool  `json:"locked,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := DefaultApprovalGate.SetMode(req.Profile, req.PauseMinutes, req.Locked); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(DefaultApprovalGate.AdminState())
}

// --- Client helpers for TUI and CLI ---

func adminDoJSON(method, path string, body any, out any, timeout time.Duration) error {
	addr := ReadAdminAddr()
	tok := ReadExistingAdminToken()
	if addr == "" || tok == "" {
		return fmt.Errorf("local admin daemon not reachable")
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	client, base := newAdminHTTPClient(addr, timeout)
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if out != nil && json.Unmarshal(raw, out) == nil {
			return fmt.Errorf("admin %s %s: status %d", method, path, resp.StatusCode)
		}
		return fmt.Errorf("admin %s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// FetchAdminApprovalsState retrieves pending local approvals (including nonces)
// and updates the daemon's TUI online heartbeat.
func FetchAdminApprovalsState() (AdminApprovalsState, error) {
	var st AdminApprovalsState
	err := adminDoJSON(http.MethodGet, "/admin/approvals/pending", nil, &st, 2*time.Second)
	return st, err
}

func SendAdminApprovalDecision(req DecideRequest) (DecideResult, error) {
	var res DecideResult
	err := adminDoJSON(http.MethodPost, "/admin/approvals/decide", req, &res, 3*time.Second)
	return res, err
}

func SetAdminApprovalMode(profile string, pauseMinutes int, locked *bool) (AdminApprovalsState, error) {
	var st AdminApprovalsState
	body := map[string]any{
		"profile":       profile,
		"pause_minutes": pauseMinutes,
	}
	if locked != nil {
		body["locked"] = *locked
	}
	err := adminDoJSON(http.MethodPost, "/admin/approvals/mode", body, &st, 2*time.Second)
	return st, err
}

func RevokeAdminApprovalGrants(id string) error {
	path := "/admin/approvals/grants"
	if id != "" {
		path += "/" + id
	}
	return adminDoJSON(http.MethodDelete, path, nil, nil, 2*time.Second)
}

func AckAdminPolicyReload() error {
	return adminDoJSON(http.MethodPost, "/admin/approvals/policy/ack-reload", nil, nil, 2*time.Second)
}
