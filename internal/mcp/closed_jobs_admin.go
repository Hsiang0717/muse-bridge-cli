package mcp

// Local admin HTTP handlers and IPC client helpers for Closed Jobs redesign:
//   - GET  /admin/closed-jobs
//   - PUT  /admin/closed-jobs/draft
//   - POST /admin/closed-jobs/seal
//   - POST /admin/closed-jobs/unseal
//   - POST /admin/closed-jobs/run
//   - POST /admin/closed-jobs/import-legacy
//   - GET  /admin/outbox
//   - POST /admin/outbox/{event_id}/ack
//   - POST /admin/outbox/{event_id}/retry
//   - GET  /admin/jobs/audit

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	cfg "muse/internal/config"
)

func HandleAdminClosedJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	dir := cfg.EnsureMuseHomeDir()
	st := GetClosedJobsState(dir)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "state": st})
}

func HandleAdminClosedJobsDraft(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "PUT only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	var doc ClosedJobsDraftDoc
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&doc); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	dir := cfg.EnsureMuseHomeDir()
	issues, err := SaveClosedJobsDraft(dir, doc, "tui")
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error(), "issues": issues})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "issues": issues, "state": GetClosedJobsState(dir)})
}

func HandleAdminClosedJobsSeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	dir := cfg.EnsureMuseHomeDir()
	st, err := SealClosedJobs(dir)
	DefaultApprovalGate.ReloadSealedClosedJobs()
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error(), "state": st})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "state": st})
}

func HandleAdminClosedJobsUnseal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	dir := cfg.EnsureMuseHomeDir()
	st, err := UnsealClosedJobs(dir)
	DefaultApprovalGate.ReloadSealedClosedJobs()
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "state": st})
}

func HandleAdminClosedJobsImportLegacy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	dir := cfg.EnsureMuseHomeDir()
	pol := DefaultApprovalGate.BasePolicySnapshot()
	var req struct {
		Overwrite bool `json:"overwrite"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	n, _, err := ImportLegacyClosedJobsToDraft(dir, pol.ClosedJobs, req.Overwrite)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "imported": n, "state": GetClosedJobsState(dir)})
}

type AdminRunClosedJobRequest struct {
	Name          string         `json:"name"`
	Params        map[string]any `json:"params,omitempty"`
	Label         string         `json:"label,omitempty"`
	Project       string         `json:"project,omitempty"`
	Notify        *bool          `json:"notify,omitempty"`
	NotifySession string         `json:"notify_session,omitempty"`
}

func HandleAdminClosedJobsRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	var req AdminRunClosedJobRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	root, err := cfg.ResolveProjectRoot(req.Project)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	pol, sealedStatus, sealedSHA := DefaultApprovalGate.ActiveClosedJobsPolicyWithSeal()
	if sealedStatus == ClosedJobsStatusTampered {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "sealed closed jobs hash mismatch (tampered)"})
		return
	}
	resolved, rerr := ResolveClosedJob(pol, root, req.Name, req.Params)
	if rerr != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": rerr.Error()})
		return
	}
	notify := true
	if req.Notify != nil {
		notify = *req.Notify
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = resolved.Name
	}
	maxConc := 0
	if pol.ClosedJobs != nil {
		maxConc = pol.ClosedJobs.MaxConcurrentJobs
	}
	snap, serr := DefaultJobManager.StartOrEnqueue(JobSpec{
		Exec: ExecSpec{
			Argv:       resolved.Argv,
			Dir:        resolved.Cwd,
			Timeout:    resolved.Timeout,
			Env:        resolved.Env,
			ReplaceEnv: len(resolved.Template.EnvAllowlist) > 0,
		},
		ProjectRoot:   root,
		Label:         label,
		JobName:       resolved.Name,
		Params:        resolved.Params,
		Cwd:           resolved.Cwd,
		PolicyHash:    DefaultApprovalGate.ActivePolicyHash(),
		SealedSHA256:  sealedSHA,
		TriggerSource: "tui",
		Timeout:       resolved.Timeout,
		IdleTimeout:   resolved.IdleTimeout,
		Notify:        notify,
		NotifySession: req.NotifySession,
	}, maxConc)
	w.Header().Set("Content-Type", "application/json")
	if serr != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": serr.Error()})
		return
	}
	RecordApprovalAudit(ApprovalAuditRecord{
		Event:   "closed_jobs_run",
		Tool:    "tui.job_run",
		Project: root,
		Summary: fmt.Sprintf("manual trigger %s -> %s (%s)", resolved.Name, snap.JobID, snap.Status),
	})
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "job": snap})
}

func HandleAdminOutbox(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"events": DefaultJobManager.ListOutbox(),
	})
}

func HandleAdminOutboxAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/admin/outbox/")
	w.Header().Set("Content-Type", "application/json")
	if id, ok := strings.CutSuffix(rest, "/ack"); ok && strings.TrimSpace(id) != "" {
		ev, found := DefaultJobManager.AckOutboxEvent(strings.TrimSpace(id))
		if !found {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "event not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "event": ev})
		return
	}
	if id, ok := strings.CutSuffix(rest, "/retry"); ok && strings.TrimSpace(id) != "" {
		ev, found := DefaultJobManager.RetryOutboxEvent(strings.TrimSpace(id))
		if !found {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "event not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "event": ev})
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "expected /admin/outbox/{event_id}/ack|retry"})
}

// ReadApprovalAuditTail reads up to the last limit audit entries from disk.
func ReadApprovalAuditTail(dir string, limit int) []ApprovalAuditRecord {
	if limit <= 0 {
		limit = 50
	}
	raw, err := os.ReadFile(approvalAuditPath(dir))
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	var out []ApprovalAuditRecord
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var rec ApprovalAuditRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func HandleAdminJobsAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"entries": ReadApprovalAuditTail(cfg.EnsureMuseHomeDir(), limit),
	})
}

// --- Client IPC helpers (used by TUI) ---

func FetchAdminClosedJobs() (ClosedJobsState, error) {
	var resp struct {
		OK    bool            `json:"ok"`
		State ClosedJobsState `json:"state"`
	}
	err := adminDoJSON(http.MethodGet, "/admin/closed-jobs", nil, &resp, 5*time.Second)
	return resp.State, err
}

func SaveAdminClosedJobsDraft(doc ClosedJobsDraftDoc) (ClosedJobsState, error) {
	var resp struct {
		OK    bool            `json:"ok"`
		State ClosedJobsState `json:"state"`
	}
	err := adminDoJSON(http.MethodPut, "/admin/closed-jobs/draft", doc, &resp, 5*time.Second)
	return resp.State, err
}

func SealAdminClosedJobs() (ClosedJobsState, error) {
	var resp struct {
		OK    bool            `json:"ok"`
		State ClosedJobsState `json:"state"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/closed-jobs/seal", nil, &resp, 5*time.Second)
	return resp.State, err
}

func UnsealAdminClosedJobs() (ClosedJobsState, error) {
	var resp struct {
		OK    bool            `json:"ok"`
		State ClosedJobsState `json:"state"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/closed-jobs/unseal", nil, &resp, 5*time.Second)
	return resp.State, err
}

func ImportLegacyAdminClosedJobs(overwrite bool) (int, ClosedJobsState, error) {
	var resp struct {
		OK       bool            `json:"ok"`
		Imported int             `json:"imported"`
		State    ClosedJobsState `json:"state"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/closed-jobs/import-legacy", map[string]bool{"overwrite": overwrite}, &resp, 5*time.Second)
	return resp.Imported, resp.State, err
}

func RunAdminClosedJob(req AdminRunClosedJobRequest) (JobSnapshot, error) {
	var resp struct {
		OK  bool        `json:"ok"`
		Job JobSnapshot `json:"job"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/closed-jobs/run", req, &resp, 5*time.Second)
	return resp.Job, err
}

func FetchAdminOutbox() ([]OutboxEvent, error) {
	var resp struct {
		OK     bool          `json:"ok"`
		Events []OutboxEvent `json:"events"`
	}
	err := adminDoJSON(http.MethodGet, "/admin/outbox", nil, &resp, 5*time.Second)
	return resp.Events, err
}

func AckAdminOutbox(eventID string) (OutboxEvent, error) {
	var resp struct {
		OK    bool        `json:"ok"`
		Event OutboxEvent `json:"event"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/outbox/"+eventID+"/ack", nil, &resp, 5*time.Second)
	return resp.Event, err
}

func RetryAdminOutbox(eventID string) (OutboxEvent, error) {
	var resp struct {
		OK    bool        `json:"ok"`
		Event OutboxEvent `json:"event"`
	}
	err := adminDoJSON(http.MethodPost, "/admin/outbox/"+eventID+"/retry", nil, &resp, 5*time.Second)
	return resp.Event, err
}

func FetchAdminJobsAudit(limit int) ([]ApprovalAuditRecord, error) {
	var resp struct {
		OK      bool                  `json:"ok"`
		Entries []ApprovalAuditRecord `json:"entries"`
	}
	err := adminDoJSON(http.MethodGet, fmt.Sprintf("/admin/jobs/audit?limit=%d", limit), nil, &resp, 5*time.Second)
	return resp.Entries, err
}
