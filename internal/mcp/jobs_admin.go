package mcp

// Local admin HTTP handler and IPC client helper for clearing finished jobs:
//   - POST /admin/jobs/clear

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type clearJobsRequest struct {
	Project string `json:"project,omitempty"`
	Filter  string `json:"filter,omitempty"`
}

func isValidJobFilter(f string) bool {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "", JobFilterBG, JobFilterAll, JobFilterRunning, JobFilterFailed, JobFilterDone:
		return true
	default:
		return false
	}
}

// HandleAdminJobsClear deletes finished jobs (status != "running") matching
// the requested filter ("bg"|"all"|"running"|"failed"|"done"). Empty filter
// defaults to "bg" (matching the TUI default view).
func HandleAdminJobsClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireAdminAuth(w, r) {
		return
	}
	var req clearJobsRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil && err != io.EOF {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid json body"})
			return
		}
	}
	filter := strings.ToLower(strings.TrimSpace(req.Filter))
	if filter == "" {
		filter = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter")))
	}
	if !isValidJobFilter(filter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid filter (expected bg|all|running|failed|done)"})
		return
	}
	if filter == "" {
		filter = JobFilterBG
	}
	cleared := DefaultJobManager.ClearFinished(req.Project, filter)
	Audit(fmt.Sprintf("admin.jobs_clear filter=%s cleared=%d", filter, cleared), nil)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"cleared": cleared,
	})
}

// --- Client IPC helper (used by TUI) ---

// ClearAdminJobs removes finished jobs matching filter via the local admin IPC.
func ClearAdminJobs(project, filter string) (int, error) {
	var resp struct {
		OK      bool `json:"ok"`
		Cleared int  `json:"cleared"`
	}
	body := clearJobsRequest{Project: project, Filter: filter}
	err := adminDoJSON(http.MethodPost, "/admin/jobs/clear", body, &resp, 5*time.Second)
	return resp.Cleared, err
}
