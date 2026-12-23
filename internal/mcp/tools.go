package mcp

// File MCP tool schema and handlers (muse.read/edit/write/exec + herdr.hc).
// Every call resolves its allowed project root via cfg.ResolveProjectRoot and
// enforces root/symlink confinement via ResolveInRoot (exec.go).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	cfg "muse/internal/config"
	sess "muse/internal/session"
)

const MaxReadFileBytes = 8 << 20 // 8 MiB cap for muse.read to avoid daemon OOM

func ToolDefs() []any {
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "number"}
	boolean := map[string]any{"type": "boolean"}
	strArr := map[string]any{"type": "array", "items": str}
	proj := map[string]any{"type": "string", "description": "Optional registered project name, path, or git worktree path. Defaults to current serve root."}
	approvalID := map[string]any{"type": "string", "description": "Optional approval_id returned by a prior approval_required response after the user approves locally (for re-call tools such as muse.read/write/edit/batch/herdr.hc; muse.exec/job_start/job_run auto-execute on approval)."}
	notifySess := map[string]any{"type": "string", "description": "Optional session id (or \"main\") to wake with [MUSE-APPROVAL-EVENT] after local approval decision/expiry."}
	reasonDesc := map[string]any{"type": "string", "description": "REQUIRED: Why this command is needed (min 3 chars)."}
	scopeDesc := map[string]any{"type": "string", "description": "REQUIRED: Exact files, processes, or network affected (min 3 chars)."}
	riskDesc := map[string]any{"type": "string", "description": "REQUIRED: Self-assessed risk and how to undo/recover (min 3 chars)."}
	expectedDesc := map[string]any{"type": "string", "description": "REQUIRED: Expected outcome (min 3 chars)."}
	obj := func(props map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	all := []any{
		map[string]any{"name": "muse.read", "description": "Read a file or list a directory under the root. Set format=\"json\" to include sha256 and line metadata.",
			"inputSchema": obj(map[string]any{"path": str, "offset": num, "limit": num, "format": str, "project": proj, "approval_id": approvalID, "notify_session": notifySess}, "path")},
		map[string]any{"name": "muse.edit", "description": "Replace old_text with new_text atomically. Supports if_match (sha256), replace_all, and require_unique.",
			"inputSchema": obj(map[string]any{
				"path": str, "old_text": str, "new_text": str,
				"if_match": str, "replace_all": boolean, "require_unique": boolean,
				"project": proj, "approval_id": approvalID, "notify_session": notifySess}, "path", "old_text", "new_text")},
		map[string]any{"name": "muse.write", "description": "Write a file (overwrite atomically or append), creating parent dirs.",
			"inputSchema": obj(map[string]any{"path": str, "content": str, "mode": str, "project": proj, "approval_id": approvalID, "notify_session": notifySess}, "path", "content")},
		map[string]any{"name": "muse.exec", "description": "Run a bounded command in the root. Pass either command (with optional shell: cmd|pwsh|sh) or argv array (no shell). REQUIRED on EVERY call: reason, scope, risk, expected. Commands exceeding detach_after_seconds (default 20s; 0 disables) are handed off to the local job harness and notify on completion. Always pass notify_session with your own session id. Set format=\"json\" for structured output.",
			"inputSchema": obj(map[string]any{
				"command": str, "argv": strArr, "shell": str, "cwd": str, "stdin": str,
				"reason": reasonDesc, "scope": scopeDesc, "risk": riskDesc, "expected": expectedDesc,
				"timeout_seconds": num, "detach_after_seconds": num, "idle_timeout_seconds": num,
				"notify": boolean, "notify_session": str, "label": str,
				"format": str, "project": proj, "approval_id": approvalID}, "reason", "scope", "risk", "expected")},
		map[string]any{"name": "muse.job_start", "description": "Start a long-running background job managed natively by muse serve (no hc required). REQUIRED on EVERY call: reason, scope, risk, expected. Wakes the Muse session once on completion/failure/timeout/stall when notify=true (default). Always pass notify_session with your own session id.",
			"inputSchema": obj(map[string]any{
				"command": str, "argv": strArr, "shell": str, "cwd": str, "stdin": str,
				"reason": reasonDesc, "scope": scopeDesc, "risk": riskDesc, "expected": expectedDesc,
				"label": str, "timeout_seconds": num, "idle_timeout_seconds": num,
				"notify": boolean, "notify_session": str, "project": proj, "approval_id": approvalID}, "reason", "scope", "risk", "expected")},
		map[string]any{"name": "muse.job", "description": "Manage background jobs (scoped to project). action: \"list\" | \"status\" | \"read\" | \"kill\". list/status/read are read-only; kill terminates a job and its process tree.",
			"inputSchema": obj(map[string]any{
				"action":         map[string]any{"type": "string", "enum": []string{"list", "status", "read", "kill"}, "description": "REQUIRED: list | status | read | kill."},
				"job_id":         str,
				"status":         str,
				"offset":         num,
				"limit":          num,
				"tail_lines":     num,
				"project":        proj,
				"approval_id":    approvalID,
				"notify_session": notifySess,
			}, "action")},
		map[string]any{"name": "muse.job_templates", "description": "List available user-defined closed job templates and their parameter schemas (read-only).",
			"inputSchema": obj(map[string]any{"project": proj, "approval_id": approvalID, "notify_session": notifySess})},
		map[string]any{"name": "muse.job_draft", "description": "Read or update the co-editable closed-jobs draft (human must seal in /jobs before templates can execute). action: \"get\" | \"set\".",
			"inputSchema": obj(map[string]any{
				"action":              map[string]any{"type": "string", "enum": []string{"get", "set"}, "description": "REQUIRED: get | set."},
				"doc":                 map[string]any{"type": "object"},
				"jobs":                map[string]any{"type": "object"},
				"max_concurrent_jobs": num,
				"default_timeout":     str,
				"max_timeout":         str,
				"retain_duration":     str,
				"max_retained":        num,
				"project":             proj,
			}, "action")},
		map[string]any{"name": "muse.job_run", "description": "Run a user-defined closed job template by name with validated parameters (argv-only, no shell). Mutating jobs require single-use local approval.",
			"inputSchema": obj(map[string]any{
				"name": str, "params": map[string]any{"type": "object"},
				"reason": str, "scope": str, "risk": str, "expected": str,
				"label": str, "notify": boolean, "notify_session": str,
				"project": proj, "approval_id": approvalID}, "name")},
		map[string]any{"name": "muse.batch", "description": "Run multiple MCP tool calls in a single round trip with atomic pre-flight approval check (sequential by default; set parallel=true for pure read-only ops: muse.read, muse.job with action=list|status|read).",
			"inputSchema": obj(map[string]any{
				"ops":             map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"parallel":        boolean,
				"stop_on_error":   boolean,
				"timeout_seconds": num,
				"project":         proj,
				"approval_id":     approvalID,
				"notify_session":  notifySess}, "ops")},
		map[string]any{"name": "herdr.hc", "description": "Run Herdr hc with an args array (attach rejected). Read-only allowlist runs directly; control/send requires single-use local approval.",
			"inputSchema": obj(map[string]any{
				"args": strArr, "stdin": str, "timeout_seconds": num, "project": proj, "approval_id": approvalID, "notify_session": notifySess}, "args")},
	}
	out := make([]any, 0, len(all))
	for _, item := range all {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		if DefaultApprovalGate.IsToolExposed(name) {
			out = append(out, item)
		}
	}
	return out
}

func strArg(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func strSliceArg(args map[string]any, key string) ([]string, bool) {
	raw, ok := args[key].([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out, true
}

func boolArg(args map[string]any, key string, fallback bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return fallback
}

func timeoutArg(args map[string]any, fallback time.Duration) time.Duration {
	if v, ok := args["timeout_seconds"].(float64); ok && v >= 1 && v <= 600 {
		return time.Duration(v) * time.Second
	}
	return fallback
}

func durationArg(args map[string]any, key string, fallback, max time.Duration) time.Duration {
	if v, ok := args[key].(float64); ok && v > 0 {
		d := time.Duration(v * float64(time.Second))
		if d > max {
			return max
		}
		return d
	}
	return fallback
}

func CallTool(name string, args map[string]any) (string, error) {
	if !DefaultApprovalGate.IsToolExposed(name) {
		return "", fmt.Errorf("unknown tool: %s", name)
	}
	if name == "muse.batch" {
		return toolBatch(strArg(args, "project"), args)
	}
	root, err := cfg.ResolveProjectRoot(strArg(args, "project"))
	if err != nil {
		return "", err
	}
	if name == "muse.job_run" {
		resolved, pol, polHash, err := DefaultApprovalGate.EvaluateAndGateClosedJob(root, args)
		if err != nil {
			return "", err
		}
		opHash, _ := ComputeOpHash("muse.job_run", root, args)
		snap, err := startResolvedClosedJob(pol, polHash, root, *resolved, args, strArg(args, "approval_id"), opHash, false)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(snap)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if err := DefaultApprovalGate.EvaluateAndGate(name, root, args); err != nil {
		return "", err
	}
	return callToolDirect(name, root, args)
}

func callToolDirect(name, root string, args map[string]any) (string, error) {
	switch name {
	case "muse.read":
		return toolRead(root, args)
	case "muse.edit":
		return toolEdit(root, args)
	case "muse.write":
		return toolWrite(root, args)
	case "muse.exec":
		return toolExec(root, args)
	case "muse.job_start":
		return toolJobStart(root, args)
	case "muse.job":
		return toolJob(root, args)
	case "muse.job_templates":
		return toolJobTemplates(root, args)
	case "muse.job_draft":
		return toolJobDraft(root, args)
	case "muse.job_run":
		return toolJobRun(root, args)
	case "herdr.hc":
		return toolHerdrHC(root, args)
	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeFileAtomic(full string, data []byte, perm os.FileMode) error {
	return cfg.WriteFileAtomic(full, data, perm)
}

func toolRead(root string, args map[string]any) (string, error) {
	path := strArg(args, "path")
	full, err := ResolveInRoot(root, path)
	if err != nil {
		return "", err
	}
	if err := cfg.CheckSensitiveFileAccess(root, path, full); err != nil {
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
	if info.Size() > MaxReadFileBytes {
		return "", fmt.Errorf("file too large for muse.read (%d bytes > %d limit); use muse.exec or muse.job (action=read) instead", info.Size(), MaxReadFileBytes)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	allLines := strings.Split(string(b), "\n")
	totalLines := len(allLines)
	offset := 1
	if v, ok := args["offset"].(float64); ok && v > 1 {
		offset = int(v)
	}
	var content string
	if offset <= len(allLines) {
		lines := allLines[offset-1:]
		if v, ok := args["limit"].(float64); ok && v > 0 && int(v) < len(lines) {
			lines = lines[:int(v)]
		}
		content = strings.Join(lines, "\n")
	}
	if strings.EqualFold(strArg(args, "format"), "json") {
		out, err := json.Marshal(map[string]any{
			"path":        path,
			"sha256":      sha256Hex(b),
			"size_bytes":  len(b),
			"total_lines": totalLines,
			"offset":      offset,
			"content":     content,
		})
		if err != nil {
			return "", err
		}
		return string(out), nil
	}
	return content, nil
}

func toolEdit(root string, args map[string]any) (string, error) {
	path := strArg(args, "path")
	full, err := ResolveInRoot(root, path)
	if err != nil {
		return "", err
	}
	if err := cfg.CheckSensitiveFileAccess(root, path, full); err != nil {
		return "", err
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	if wantHash := strings.TrimSpace(strArg(args, "if_match")); wantHash != "" {
		actual := sha256Hex(b)
		if !strings.EqualFold(wantHash, actual) {
			return "", fmt.Errorf("hash mismatch for %s: expected %s, actual %s", path, wantHash, actual)
		}
	}
	old := strArg(args, "old_text")
	if old == "" {
		return "", fmt.Errorf("old_text must not be empty")
	}
	src := string(b)
	count := strings.Count(src, old)
	if count == 0 {
		return "", fmt.Errorf("old_text not found")
	}
	replaceAll := boolArg(args, "replace_all", false)
	requireUnique := boolArg(args, "require_unique", false)
	if requireUnique && !replaceAll && count > 1 {
		return "", fmt.Errorf("old_text matched %d times in %s; provide more context or set replace_all=true", count, path)
	}
	var out string
	if replaceAll {
		out = strings.ReplaceAll(src, old, strArg(args, "new_text"))
	} else {
		out = strings.Replace(src, old, strArg(args, "new_text"), 1)
	}
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o644
	}
	if err := writeFileAtomic(full, []byte(out), perm); err != nil {
		return "", err
	}
	RecordDiff(path, src, out)
	if replaceAll {
		return fmt.Sprintf("edited %s (%d replacements)", path, count), nil
	}
	return "edited " + path, nil
}

func toolWrite(root string, args map[string]any) (string, error) {
	path := strArg(args, "path")
	full, err := ResolveInRoot(root, path)
	if err != nil {
		return "", err
	}
	if err := cfg.CheckSensitiveFileAccess(root, path, full); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	oldBytes, _ := os.ReadFile(full)
	content := strArg(args, "content")
	if strArg(args, "mode") == "append" {
		f, err := os.OpenFile(full, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return "", err
		}
		defer f.Close()
		if _, err := f.WriteString(content); err != nil {
			return "", err
		}
		RecordDiff(path, string(oldBytes), string(oldBytes)+content)
	} else {
		if err := writeFileAtomic(full, []byte(content), 0o644); err != nil {
			return "", err
		}
		RecordDiff(path, string(oldBytes), content)
	}
	return "wrote " + path, nil
}

func resolveExecDir(root string, args map[string]any) (string, error) {
	cwd := strings.TrimSpace(strArg(args, "cwd"))
	if cwd == "" {
		return root, nil
	}
	resolved, err := ResolveInRoot(root, cwd)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("cwd does not exist: %s", cwd)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("cwd is not a directory: %s", cwd)
	}
	return resolved, nil
}

func parseExecSpec(root string, args map[string]any, timeout time.Duration) (ExecSpec, error) {
	dir, err := resolveExecDir(root, args)
	if err != nil {
		return ExecSpec{}, err
	}
	argv, _ := strSliceArg(args, "argv")
	return ExecSpec{
		Command: strArg(args, "command"),
		Argv:    argv,
		Shell:   strArg(args, "shell"),
		Dir:     dir,
		Stdin:   strArg(args, "stdin"),
		Timeout: timeout,
	}, nil
}

func resolveExecDetachAfter(args map[string]any, timeout time.Duration) time.Duration {
	_, hasExplicitTimeout := args["timeout_seconds"].(float64)
	if raw, ok := args["detach_after_seconds"].(float64); ok {
		if raw <= 0 {
			return 0
		}
		d := time.Duration(raw * float64(time.Second))
		if d > 600*time.Second {
			d = 600 * time.Second
		}
		return d
	}
	if hasExplicitTimeout && timeout <= DefaultExecDetachAfter {
		return 0
	}
	return DefaultExecDetachAfter
}

func toolExec(root string, args map[string]any) (string, error) {
	timeout := timeoutArg(args, 60*time.Second)
	jobTimeout := DefaultJobTimeout
	if _, hasExplicit := args["timeout_seconds"].(float64); hasExplicit {
		jobTimeout = timeout
	}
	spec, err := parseExecSpec(root, args, timeout)
	if err != nil {
		return "", err
	}
	detachAfter := resolveExecDetachAfter(args, timeout)
	res, err := RunExecSpecWithAutoDetach(spec, AutoDetachOpts{
		Manager:       DefaultJobManager,
		DetachAfter:   detachAfter,
		JobTimeout:    jobTimeout,
		IdleTimeout:   durationArg(args, "idle_timeout_seconds", 0, MaxJobTimeout),
		ProjectRoot:   root,
		Label:         strArg(args, "label"),
		Notify:        boolArg(args, "notify", true),
		NotifySession: strArg(args, "notify_session"),
	})
	if err != nil {
		return "", err
	}
	if strings.EqualFold(strArg(args, "format"), "json") {
		b, err := json.Marshal(res)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if res.Detached {
		notifyTarget := strArg(args, "notify_session")
		if notifyTarget == "" {
			notifyTarget = "(unset: project default session)"
		}
		return fmt.Sprintf("[AUTO-DETACHED] job_id=%s notify=%v notify_session=%s log=%s\n%s\nUse muse.job (action: status|read|kill) if needed.",
			res.JobID, res.Notify, notifyTarget, res.LogPath, res.Message), nil
	}
	// Legacy plain-text mode: combine stdout + stderr and surface errors.
	combined := res.Stdout
	if res.Stderr != "" {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += res.Stderr
	}
	if res.TimedOut {
		return combined, fmt.Errorf("timeout after %s", timeout)
	}
	if res.ExitCode != 0 {
		return combined, fmt.Errorf("exit status %d\n%s", res.ExitCode, combined)
	}
	return combined, nil
}

func deriveExecJobLabel(spec ExecSpec, explicit string) string {
	label := strings.TrimSpace(explicit)
	if label != "" {
		return label
	}
	if spec.Command != "" {
		label = strings.Join(strings.Fields(spec.Command), " ")
	} else if len(spec.Argv) > 0 {
		label = strings.Join(spec.Argv, " ")
	}
	label = cfg.RedactSensitiveOutput(label)
	if r := []rune(label); len(r) > 40 {
		label = string(r[:40])
	}
	return label
}

func startJobFromArgs(root string, args map[string]any, approvalID, opHash string) (JobSnapshot, error) {
	timeout := durationArg(args, "timeout_seconds", DefaultJobTimeout, MaxJobTimeout)
	idleTimeout := durationArg(args, "idle_timeout_seconds", 0, MaxJobTimeout)
	execSpecVal, err := parseExecSpec(root, args, timeout)
	if err != nil {
		return JobSnapshot{}, err
	}
	return DefaultJobManager.Start(JobSpec{
		Exec:          execSpecVal,
		ProjectRoot:   root,
		Label:         strArg(args, "label"),
		ApprovalID:    strings.TrimSpace(approvalID),
		OpHash:        strings.TrimSpace(opHash),
		Timeout:       timeout,
		IdleTimeout:   idleTimeout,
		Notify:        boolArg(args, "notify", true),
		NotifySession: strArg(args, "notify_session"),
	})
}

func startExecJobFromArgs(root string, args map[string]any, approvalID, opHash string) (JobSnapshot, error) {
	jobTimeout := DefaultJobTimeout
	if _, hasExplicit := args["timeout_seconds"].(float64); hasExplicit {
		jobTimeout = timeoutArg(args, 60*time.Second)
	}
	idleTimeout := durationArg(args, "idle_timeout_seconds", 0, MaxJobTimeout)
	execSpecVal, err := parseExecSpec(root, args, jobTimeout)
	if err != nil {
		return JobSnapshot{}, err
	}
	return DefaultJobManager.Start(JobSpec{
		Exec:          execSpecVal,
		ProjectRoot:   root,
		Label:         deriveExecJobLabel(execSpecVal, strArg(args, "label")),
		ApprovalID:    strings.TrimSpace(approvalID),
		OpHash:        strings.TrimSpace(opHash),
		Timeout:       jobTimeout,
		IdleTimeout:   idleTimeout,
		Notify:        boolArg(args, "notify", true),
		NotifySession: strArg(args, "notify_session"),
	})
}

func startResolvedClosedJob(pol ApprovalPolicy, policyHash, root string, resolved ResolvedClosedJob, args map[string]any, approvalID, opHash string, denyOnPolicy bool) (JobSnapshot, error) {
	if denyOnPolicy {
		if resolved.Approval == ModeDeny {
			return JobSnapshot{}, fmt.Errorf("closed job %q is now denied by policy", resolved.Name)
		}
		if ov, ok := pol.Tools["muse.job_run"]; ok && ov.Mode == ModeDeny {
			return JobSnapshot{}, fmt.Errorf("muse.job_run is now denied by policy")
		}
	}
	label := strings.TrimSpace(strArg(args, "label"))
	if label == "" {
		label = resolved.Name
	}
	maxConc := 0
	if pol.ClosedJobs != nil {
		maxConc = pol.ClosedJobs.MaxConcurrentJobs
	}
	_, _, sealedSHA := DefaultApprovalGate.ActiveClosedJobsPolicyWithSeal()
	return DefaultJobManager.StartOrEnqueue(JobSpec{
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
		PolicyHash:    policyHash,
		SealedSHA256:  sealedSHA,
		ApprovalID:    strings.TrimSpace(approvalID),
		OpHash:        strings.TrimSpace(opHash),
		TriggerSource: "mcp",
		Timeout:       resolved.Timeout,
		IdleTimeout:   resolved.IdleTimeout,
		Notify:        boolArg(args, "notify", true),
		NotifySession: strArg(args, "notify_session"),
	}, maxConc)
}

func startClosedJobFromArgs(pol ApprovalPolicy, policyHash, root string, args map[string]any, approvalID, opHash string, denyOnPolicy bool) (JobSnapshot, error) {
	rawParams, _ := args["params"].(map[string]any)
	resolved, err := ResolveClosedJob(pol, root, strArg(args, "name"), rawParams)
	if err != nil {
		return JobSnapshot{}, err
	}
	return startResolvedClosedJob(pol, policyHash, root, resolved, args, approvalID, opHash, denyOnPolicy)
}

func toolJobStart(root string, args map[string]any) (string, error) {
	opHash, _ := ComputeOpHash("muse.job_start", root, args)
	snap, err := startJobFromArgs(root, args, strArg(args, "approval_id"), opHash)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJob(root string, args map[string]any) (string, error) {
	act := jobAction(args)
	switch act {
	case "list":
		return toolJobList(root, args)
	case "status":
		return toolJobStatus(root, args)
	case "read":
		return toolJobRead(root, args)
	case "kill":
		return toolJobKill(root, args)
	case "":
		return "", fmt.Errorf("action is required for muse.job (list|status|read|kill)")
	default:
		return "", fmt.Errorf("invalid action %q for muse.job (expected list|status|read|kill)", act)
	}
}

func toolJobDraft(root string, args map[string]any) (string, error) {
	act := draftAction(args)
	switch act {
	case "get":
		return toolJobDraftGet(root, args)
	case "set":
		return toolJobDraftSet(root, args)
	case "":
		return "", fmt.Errorf("action is required for muse.job_draft (get|set)")
	default:
		return "", fmt.Errorf("invalid action %q for muse.job_draft (expected get|set)", act)
	}
}

func toolJobStatus(root string, args map[string]any) (string, error) {
	id := strings.TrimSpace(strArg(args, "job_id"))
	if id == "" {
		return "", fmt.Errorf("job_id is required")
	}
	snap, ok := DefaultJobManager.Get(id)
	if !ok || (root != "" && !cfg.SamePath(snap.Project, root)) {
		return "", fmt.Errorf("job not found: %s", id)
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobRead(root string, args map[string]any) (string, error) {
	id := strings.TrimSpace(strArg(args, "job_id"))
	if id == "" {
		return "", fmt.Errorf("job_id is required")
	}
	snap, ok := DefaultJobManager.Get(id)
	if !ok || (root != "" && !cfg.SamePath(snap.Project, root)) {
		return "", fmt.Errorf("job not found: %s", id)
	}
	offset := int64(-1)
	if v, ok := args["offset"].(float64); ok {
		offset = int64(v)
	}
	limit := 0
	if v, ok := args["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	tailLines := 80
	if v, ok := args["tail_lines"].(float64); ok && v > 0 {
		tailLines = int(v)
	}
	res, err := DefaultJobManager.ReadLog(id, offset, limit, tailLines)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobKill(root string, args map[string]any) (string, error) {
	id := strings.TrimSpace(strArg(args, "job_id"))
	if id == "" {
		return "", fmt.Errorf("job_id is required")
	}
	if snap, ok := DefaultJobManager.Get(id); !ok || (root != "" && !cfg.SamePath(snap.Project, root)) {
		return "", fmt.Errorf("job not found: %s", id)
	}
	snap, err := DefaultJobManager.Kill(id)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobList(root string, args map[string]any) (string, error) {
	// Always scope to resolved project root to prevent cross-project job leakage.
	projFilter := root
	jobs := DefaultJobManager.List(projFilter, strArg(args, "status"))
	if jobs == nil {
		jobs = []JobSnapshot{}
	}
	b, err := json.Marshal(map[string]any{"jobs": jobs})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobTemplates(root string, args map[string]any) (string, error) {
	pol := DefaultApprovalGate.ActiveClosedJobsPolicy()
	list := ListClosedJobTemplates(pol)
	b, err := json.Marshal(map[string]any{
		"closed_jobs_enabled": pol.ClosedJobs.IsEnabled(),
		"templates":           list,
	})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobDraftGet(root string, args map[string]any) (string, error) {
	st := GetClosedJobsState(cfg.EnsureMuseHomeDir())
	b, err := json.Marshal(map[string]any{
		"status":               st.Status,
		"sealed_sha256":        st.SealedSHA256,
		"has_unsealed_changes": st.HasUnsealedChanges(),
		"draft":                st.Draft,
		"diff":                 st.Diff,
		"issues":               st.Issues,
		"next_step":            "Ask the user to open /jobs and press s (seal & enable) to activate changes.",
	})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobDraftSet(root string, args map[string]any) (string, error) {
	var doc ClosedJobsDraftDoc
	var rawSrc []byte
	var err error
	if sub, ok := args["doc"].(map[string]any); ok {
		rawSrc, err = json.Marshal(sub)
	} else {
		rawSrc, err = json.Marshal(args)
	}
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(rawSrc, &doc); err != nil {
		return "", fmt.Errorf("invalid draft schema: %w", err)
	}
	dir := cfg.EnsureMuseHomeDir()
	issues, err := SaveClosedJobsDraft(dir, doc, "agent")
	if err != nil {
		b, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error(), "issues": issues})
		return "", fmt.Errorf("%s", string(b))
	}
	st := GetClosedJobsState(dir)
	b, err := json.Marshal(map[string]any{
		"ok":                   true,
		"status":               st.Status,
		"has_unsealed_changes": st.HasUnsealedChanges(),
		"diff_count":           len(st.Diff),
		"issues":               issues,
		"next_step":            "Draft saved. Ask the user to open /jobs and press s (seal & enable) to activate.",
	})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolJobRun(root string, args map[string]any) (string, error) {
	pol := DefaultApprovalGate.ActiveClosedJobsPolicy()
	opHash, _ := ComputeOpHash("muse.job_run", root, args)
	snap, err := startClosedJobFromArgs(pol, DefaultApprovalGate.ActivePolicyHash(), root, args, strArg(args, "approval_id"), opHash, false)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func toolHerdrHC(root string, args map[string]any) (string, error) {
	raw, _ := args["args"].([]any)
	var argv []string
	for _, a := range raw {
		s, _ := a.(string)
		argv = append(argv, s)
	}
	if len(argv) == 0 {
		return "", fmt.Errorf("args must be a non-empty array")
	}
	if hasHerdrAttach(argv) {
		return "", fmt.Errorf("interactive attach is not supported")
	}
	cmd := exec.Command("hc", argv...)
	cfg.HideCmdWindow(cmd)
	cmd.Dir = root
	// Source tag: with HC_TERMINAL_ID set, hc wraps sends in
	// <hc from="tXX muse"> instead of looking like user input.
	cmd.Env = sess.HCEnv(os.Environ(), sess.MuseTerminalID())
	if s := strArg(args, "stdin"); s != "" {
		cmd.Stdin = strings.NewReader(s)
	}
	// Warn, never block: attach the target's foreground program
	// to send results so the caller sees what received it
	// (a TUI/agent is not a shell).
	target := sess.ParseHCSendTarget(argv)
	info := ""
	if target != "" {
		info = sess.HCTargetInfo(target, cmd.Env)
	}
	out, err := RunCmd(cmd, timeoutArg(args, 60*time.Second))
	if info != "" {
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		out += info + "\n"
	}
	return out, err
}
