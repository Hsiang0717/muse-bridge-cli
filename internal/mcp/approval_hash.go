package mcp

// Canonical hashing, risk/category classification helpers, deep-copy utilities,
// and single-line [MUSE-APPROVAL-EVENT] formatting for the Approval Gate.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	cfg "muse/internal/config"
)

// herdrReadOnlyAllowlist defines the only herdr.hc invocations permitted without
// interactive confirmation (aligned with `hc --help`). No leading flags or stdin.
var herdrReadOnlySingle = map[string]bool{
	"ls":        true,
	"get":       true,
	"read":      true,
	"templates": true,
	"schema":    true,
}

func isHerdrReadOnly(argv []string, stdin string) bool {
	if len(argv) == 0 || strings.TrimSpace(stdin) != "" {
		return false
	}
	if strings.HasPrefix(argv[0], "-") {
		return false
	}
	sub := strings.ToLower(argv[0])
	if herdrReadOnlySingle[sub] {
		return true
	}
	if len(argv) >= 2 && !strings.HasPrefix(argv[1], "-") {
		sub2 := strings.ToLower(argv[1])
		if (sub == "server" && sub2 == "status") || (sub == "machine" && sub2 == "ls") {
			return true
		}
	}
	return false
}

func hasHerdrAttach(argv []string) bool {
	for _, a := range argv {
		if strings.HasPrefix(a, "-") {
			continue
		}
		return strings.EqualFold(a, "attach")
	}
	return false
}

func isAutoExecTool(tool string) bool {
	switch tool {
	case "muse.job_start", "muse.job_run", "muse.exec":
		return true
	default:
		return false
	}
}

func deepCopyArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	cp := make(map[string]any, len(args))
	for k, v := range args {
		cp[k] = deepCopyValue(v)
	}
	return cp
}

func deepCopyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCopyArgs(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopyValue(item)
		}
		return out
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out
	case []float64:
		out := make([]float64, len(x))
		copy(out, x)
		return out
	case []int:
		out := make([]int, len(x))
		copy(out, x)
		return out
	default:
		return v
	}
}

func sanitizeAutoExecErr(err error) string {
	if err == nil {
		return ""
	}
	s := cfg.RedactSensitiveOutput(err.Error())
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	return s
}

func formatApprovalEvent(p *PendingApproval, state, decision, execExpiresAt, grantID string) string {
	return formatApprovalEventWithJob(p, state, decision, execExpiresAt, grantID, "", "")
}

// formatApprovalEventWithJob builds the single-line [MUSE-APPROVAL-EVENT] wakeup payload.
// Security invariant: NEVER include p.Nonce anywhere in this payload.
func formatApprovalEventWithJob(p *PendingApproval, state, decision, execExpiresAt, grantID, jobID, errMsg string) string {
	proj := filepath.Base(p.Project)
	if proj == "" || proj == "." {
		proj = p.Project
	}
	parts := []string{
		"[MUSE-APPROVAL-EVENT]",
		"id=" + p.ID,
		"state=" + state,
		"decision=" + decision,
		"tool=" + p.Tool,
		"risk=" + p.Risk,
		"project=" + proj,
	}
	if execExpiresAt != "" {
		parts = append(parts, "exec_expires_at="+execExpiresAt)
	}
	if grantID != "" {
		parts = append(parts, "grant_id="+grantID)
	}
	if jobID != "" {
		parts = append(parts, "job_id="+jobID)
	}
	head := strings.Join(parts, " ")
	switch state {
	case EventExecuting:
		return head + " | Auto-started as background job; wait for [MUSE-JOB-EVENT] on completion (do NOT re-call with approval_id)."
	case EventExecFailed:
		if errMsg != "" {
			return head + " error=" + errMsg + " | Approved, but auto-execution did not start; request approval again or inspect policy."
		}
		return head + " | Approved, but auto-execution did not start; request approval again or inspect policy."
	case StateApprovedOnce:
		return head + " | Re-call the same tool with identical parameters plus approval_id=" + p.ID + " before expiry."
	case StateDenied:
		return head + " | User denied this request; do not retry without a new user instruction."
	default:
		if decision == "exec_window_expired" {
			return head + " | Approved execution window expired before re-call; request approval again if still needed."
		}
		return head + " | Approval request expired before user decision; request approval again if still needed."
	}
}

func jobAction(args map[string]any) string {
	return strings.ToLower(strings.TrimSpace(strArg(args, "action")))
}

func isJobReadOnlyAction(action string) bool {
	switch action {
	case "list", "status", "read":
		return true
	default:
		return false
	}
}

func draftAction(args map[string]any) string {
	return strings.ToLower(strings.TrimSpace(strArg(args, "action")))
}

func parseDurOr(raw string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
		return d
	}
	return fallback
}

func toolCategory(tool string) string {
	switch tool {
	case "muse.read":
		return "read"
	case "muse.job_templates":
		return "job_read"
	case "muse.job", "muse.job_draft":
		return "job"
	case "muse.write", "muse.edit":
		return "write"
	case "muse.exec", "muse.job_start", "muse.job_run":
		return "exec"
	case "herdr.hc":
		return "herdr"
	case "muse.batch":
		return "batch"
	default:
		return "unknown"
	}
}

func stricterMode(a, b string) string {
	rank := map[string]int{ModeAllow: 0, ModeAsk: 1, ModeDeny: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func canonicalizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(t))
		for _, k := range keys {
			out[k] = canonicalizeValue(t[k])
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = canonicalizeValue(t[i])
		}
		return out
	default:
		return t
	}
}

func canonicalOpPayload(tool, canonicalRoot string, args map[string]any) map[string]any {
	canonPath := func(raw string) string {
		if raw == "" {
			return ""
		}
		full := raw
		if !filepath.IsAbs(full) && canonicalRoot != "" {
			full = filepath.Join(canonicalRoot, full)
		}
		if c, err := cfg.CanonicalizePath(full); err == nil {
			if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
				return strings.ToLower(c)
			}
			return c
		}
		return filepath.Clean(full)
	}

	rootKey := canonicalRoot
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		rootKey = strings.ToLower(rootKey)
	}

	p := map[string]any{
		"tool":    tool,
		"project": rootKey,
	}
	switch tool {
	case "muse.read":
		p["path"] = canonPath(strArg(args, "path"))
		p["offset"] = args["offset"]
		p["limit"] = args["limit"]
	case "muse.write":
		p["path"] = canonPath(strArg(args, "path"))
		p["content"] = strArg(args, "content")
		p["mode"] = strArg(args, "mode")
	case "muse.edit":
		p["path"] = canonPath(strArg(args, "path"))
		p["old_text"] = strArg(args, "old_text")
		p["new_text"] = strArg(args, "new_text")
		p["if_match"] = strArg(args, "if_match")
		p["replace_all"] = boolArg(args, "replace_all", false)
		p["require_unique"] = boolArg(args, "require_unique", false)
	case "muse.exec", "muse.job_start":
		p["command"] = strArg(args, "command")
		if argv, ok := strSliceArg(args, "argv"); ok {
			p["argv"] = argv
		}
		p["shell"] = strings.ToLower(strings.TrimSpace(strArg(args, "shell")))
		p["cwd"] = canonPath(strArg(args, "cwd"))
		p["stdin"] = strArg(args, "stdin")
		p["reason"] = strings.TrimSpace(strArg(args, "reason"))
		p["scope"] = strings.TrimSpace(strArg(args, "scope"))
		p["risk"] = strings.TrimSpace(strArg(args, "risk"))
		p["expected"] = strings.TrimSpace(strArg(args, "expected"))
		p["timeout_seconds"] = args["timeout_seconds"]
		p["detach_after_seconds"] = args["detach_after_seconds"]
		p["idle_timeout_seconds"] = args["idle_timeout_seconds"]
		p["notify"] = boolArg(args, "notify", true)
		p["notify_session"] = strings.TrimSpace(strArg(args, "notify_session"))
	case "muse.job":
		act := jobAction(args)
		p["action"] = act
		switch act {
		case "read":
			p["job_id"] = strings.TrimSpace(strArg(args, "job_id"))
			p["offset"] = args["offset"]
			p["limit"] = args["limit"]
			p["tail_lines"] = args["tail_lines"]
		case "list":
			p["status"] = strings.TrimSpace(strArg(args, "status"))
		case "status", "kill":
			p["job_id"] = strings.TrimSpace(strArg(args, "job_id"))
		default:
			p["job_id"] = strings.TrimSpace(strArg(args, "job_id"))
			p["status"] = strings.TrimSpace(strArg(args, "status"))
		}
	case "muse.job_templates":
		p["status"] = strings.TrimSpace(strArg(args, "status"))
	case "muse.job_draft":
		act := draftAction(args)
		p["action"] = act
		if act == "set" {
			p["version"] = args["version"]
			p["jobs"] = args["jobs"]
			p["doc"] = args["doc"]
			p["max_concurrent_jobs"] = args["max_concurrent_jobs"]
			p["default_timeout"] = args["default_timeout"]
			p["max_timeout"] = args["max_timeout"]
			p["retain_duration"] = args["retain_duration"]
			p["max_retained"] = args["max_retained"]
		}
	case "muse.job_run":
		p["name"] = strings.TrimSpace(strArg(args, "name"))
		if rawParams, ok := args["params"].(map[string]any); ok {
			p["params"] = rawParams
		}
		p["reason"] = strings.TrimSpace(strArg(args, "reason"))
		p["scope"] = strings.TrimSpace(strArg(args, "scope"))
		p["risk"] = strings.TrimSpace(strArg(args, "risk"))
		p["expected"] = strings.TrimSpace(strArg(args, "expected"))
		p["notify"] = boolArg(args, "notify", true)
		p["notify_session"] = strings.TrimSpace(strArg(args, "notify_session"))
	case "herdr.hc":
		if argv, ok := strSliceArg(args, "args"); ok {
			p["args"] = argv
		}
		p["stdin"] = strArg(args, "stdin")
	case "muse.batch":
		parallel := boolArg(args, "parallel", false)
		stopOnError := !parallel
		if v, ok := args["stop_on_error"].(bool); ok {
			stopOnError = v
		}
		p["parallel"] = parallel
		p["stop_on_error"] = stopOnError
		if rawOps, ok := args["ops"].([]any); ok {
			items := make([]any, 0, len(rawOps))
			for _, raw := range rawOps {
				om, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				tn := strArg(om, "tool")
				subArgs := map[string]any{}
				if ra, ok := om["args"].(map[string]any); ok {
					for k, v := range ra {
						subArgs[k] = v
					}
				}
				subRoot := canonicalRoot
				if sp := strArg(subArgs, "project"); sp != "" {
					if r, err := cfg.ResolveProjectRoot(sp); err == nil {
						subRoot = r
					}
				}
				items = append(items, canonicalOpPayload(tn, subRoot, subArgs))
			}
			p["ops"] = items
		}
	}
	return p
}

// ComputeOpHash computes the SHA-256 hex digest of the canonical semantic/control
// payload for tool. Non-semantic display fields (label, format, approval_id) are excluded.
func ComputeOpHash(tool, canonicalRoot string, args map[string]any) (string, error) {
	payload := canonicalizeValue(canonicalOpPayload(tool, canonicalRoot, args))
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}
