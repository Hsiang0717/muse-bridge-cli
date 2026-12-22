package mcp

// Local admin HTTP handlers and client helpers for Approval Gate IPC.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// AdminPolicyResponse is returned by GET/PUT /admin/approvals/policy.
type AdminPolicyResponse struct {
	OK           bool             `json:"ok"`
	Status       string           `json:"status,omitempty"`
	SHA256       string           `json:"sha256,omitempty"`
	BaselineHash string           `json:"baseline_hash,omitempty"`
	Policy       ApprovalPolicy   `json:"policy,omitempty"`
	Diff         []PolicyDiffItem `json:"diff,omitempty"`
	Issues       []PolicyIssue    `json:"issues,omitempty"`
	Error        string           `json:"error,omitempty"`
}

// PutPolicyRequest is the envelope payload for CAS-protected PUT /admin/approvals/policy.
type PutPolicyRequest struct {
	BaseSHA256 string          `json:"base_sha256,omitempty"`
	Policy     json.RawMessage `json:"policy"`
}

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
		_ = json.NewEncoder(w).Encode(DefaultApprovalGate.PolicySnapshot())
	case http.MethodPut:
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		baseSHA := strings.TrimSpace(strings.Trim(r.Header.Get("If-Match"), `"`))
		policyRaw := raw
		var env PutPolicyRequest
		if json.Unmarshal(raw, &env) == nil && len(bytes.TrimSpace(env.Policy)) > 0 {
			policyRaw = env.Policy
			if env.BaseSHA256 != "" {
				baseSHA = env.BaseSHA256
			}
		}
		val, newHash, err := DefaultApprovalGate.ApplyPolicyBytesCAS(policyRaw, baseSHA)
		if errors.Is(err, ErrPolicyConflict) {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(AdminPolicyResponse{
				OK:     false,
				SHA256: newHash,
				Error:  "policy_conflict",
			})
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(AdminPolicyResponse{
				OK:     false,
				Issues: val.Issues,
				Error:  err.Error(),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(AdminPolicyResponse{
			OK:           true,
			Status:       "ok",
			SHA256:       newHash,
			BaselineHash: newHash,
			Issues:       val.Issues,
		})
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

func FetchAdminApprovalsPolicy() (AdminPolicyResponse, error) {
	var resp AdminPolicyResponse
	err := adminDoJSON(http.MethodGet, "/admin/approvals/policy", nil, &resp, 2*time.Second)
	return resp, err
}

func PutAdminApprovalsPolicy(policy ApprovalPolicy, baseSHA256 string) (AdminPolicyResponse, error) {
	rawPolicy, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		return AdminPolicyResponse{}, err
	}
	rawPolicy = append(rawPolicy, '\n')
	env := PutPolicyRequest{
		BaseSHA256: baseSHA256,
		Policy:     rawPolicy,
	}
	var resp AdminPolicyResponse
	err = adminDoJSON(http.MethodPut, "/admin/approvals/policy", env, &resp, 3*time.Second)
	return resp, err
}

// KillAdminJob requests forced termination of a background job via the local admin IPC.
func KillAdminJob(id string) (JobSnapshot, string, error) {
	var resp struct {
		OK      bool        `json:"ok"`
		Outcome string      `json:"outcome"`
		Job     JobSnapshot `json:"job"`
		Error   string      `json:"error"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/jobs/"+id+"/kill", nil, &resp, 6*time.Second)
	if err != nil {
		return JobSnapshot{}, "", err
	}
	if !resp.OK {
		return JobSnapshot{}, "", fmt.Errorf("%s", resp.Error)
	}
	return resp.Job, resp.Outcome, nil
}
