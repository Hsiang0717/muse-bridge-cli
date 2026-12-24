package mcp

// File MCP tool schema and handlers (muse.read/edit/write/exec/job + herdr.hc).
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
	approvalID := map[string]any{"type": "string", "description": "Optional approval_id returned by a prior approval_required response after the user approves locally (for re-call tools such as muse.read/write/edit/herdr.hc; muse.exec auto-executes on approval)."}
	notifySess := map[string]any{"type": "string", "description": "Optional session id (or \"main\") to wake with [MUSE-APPROVAL-EVENT] after local approval decision/expiry."}
	reasonDesc := map[string]any{"type": "string", "description": "REQUIRED: Why this command is needed (min 3 chars)."}
	scopeDesc := map[string]any{"type": "string", "description": "REQUIRED: Exact files, processes, or network affected (min 3 chars)."}
	riskDesc := map[string]any{"type": "string", "description": "REQUIRED: Self-assessed risk and how to undo/recover (min 3 chars)."}
	expectedDesc := map[string]any{"type": "string", "description": "REQUIRED: Expected outcome (min 3 chars)."}
	editItem := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"op": map[string]any{
				"type":        "string",
				"enum":        []string{"replace", "insert_before", "insert_after", "delete"},
				"description": "Edit operation.",
			},
			"start": map[string]any{
				"type":        "string",
				"description": "Start line anchor from muse.read (e.g. \"42:a3\"). Use \"0:00\" for empty files.",
			},
			"end": map[string]any{
				"type":        "string",
				"description": "Optional inclusive end line anchor for replace/delete ranges (e.g. \"48:f1\").",
			},
			"lines": map[string]any{
				"type":        "array",
				"items":       str,
				"description": "Replacement or inserted lines (without line numbers or hashes).",
			},
		},
		"required": []string{"op", "start"},
	}
	obj := func(props map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	all := []any{
		map[string]any{"name": "muse.read", "description": "Read a file or list a directory under the root. Plain text defaults to hashline format ([path#SNAPSHOT] header + LINE:HASH|content anchors for muse.edit); set raw=true for plain unannotated text, or format=\"json\" to include sha256, snapshot, and line metadata.",
			"inputSchema": obj(map[string]any{
				"path": str, "offset": num, "limit": num,
				"raw": boolean, "format": map[string]any{"type": "string", "enum": []string{"", "hashline", "json"}},
				"project": proj, "approval_id": approvalID, "notify_session": notifySess}, "path")},
		map[string]any{"name": "muse.write", "description": "Write a file (overwrite atomically or append), creating parent dirs.",
			"inputSchema": obj(map[string]any{"path": str, "content": str, "mode": str, "project": proj, "approval_id": approvalID, "notify_session": notifySess}, "path", "content")},
		map[string]any{"name": "muse.edit", "description": "Atomically apply content-hash anchored (hashline) edits to a file using LINE:HASH anchors returned by muse.read (e.g. \"12:a3\"). All anchors and optional snapshot tag are verified against the original file before any edit is applied. Prefer muse.edit over muse.write for partial changes.",
			"inputSchema": obj(map[string]any{
				"path":     str,
				"edits":    map[string]any{"type": "array", "items": editItem, "description": "REQUIRED: Non-empty array of hashline edit operations."},
				"snapshot": map[string]any{"type": "string", "description": "Optional 4-char uppercase snapshot tag from muse.read header [path#XXXX]."},
				"project":  proj, "approval_id": approvalID, "notify_session": notifySess}, "path", "edits")},
		map[string]any{"name": "muse.exec", "description": "Run a command managed by the local job harness (every call gets a job_id and persisted log). Pass either command (with optional shell: cmd|pwsh|sh) or argv array (no shell). REQUIRED on EVERY call: reason, scope, risk, expected. Set background=true to return immediately as a background job; when background=false (default), waits up to detach_after_seconds (default 20s; 0 waits up to timeout_seconds) before auto-detaching. Notify fires only if background=true or auto-detached. Always pass notify_session with your own session id. Set format=\"json\" for structured output.",
			"inputSchema": obj(map[string]any{
				"command": str, "argv": strArr, "shell": str, "cwd": str, "stdin": str,
				"reason": reasonDesc, "scope": scopeDesc, "risk": riskDesc, "expected": expectedDesc,
				"background": boolean, "timeout_seconds": num, "detach_after_seconds": num, "idle_timeout_seconds": num,
				"notify": boolean, "notify_session": str, "label": str,
				"format": str, "project": proj, "approval_id": approvalID}, "reason", "scope", "risk", "expected")},
		map[string]any{"name": "muse.job", "description": "Manage job-managed executions and background jobs (scoped to project). action: \"list\" | \"status\" | \"read\" | \"kill\". list/status/read are read-only; kill terminates a job and its process tree.",
			"inputSchema": obj(map[string]any{
				"action":         map[string]any{"type": "string", "enum": []string{"list", "status", "read", "kill"}, "description": "REQUIRED: list | status | read | kill."},
				"job_id":         str,
				"status":         str,
				"mode":           map[string]any{"type": "string", "enum": []string{JobModeSync, JobModeAutoDetached, JobModeBackground}, "description": "Optional mode filter for action=\"list\"."},
				"offset":         num,
				"limit":          num,
				"tail_lines":     num,
				"project":        proj,
				"approval_id":    approvalID,
				"notify_session": notifySess,
			}, "action")},
		map[string]any{"name": "herdr.hc", "description": "Run Herdr hc with an args array (attach rejected). Dynamically exposed only when running in an active Herdr environment. Read-only allowlist runs directly; control/send requires single-use local approval.",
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
	root, err := cfg.ResolveProjectRoot(strArg(args, "project"))
	if err != nil {
		return "", err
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
	case "muse.job":
		return toolJob(root, args)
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
	offset := 1
	if v, ok := args["offset"].(float64); ok && v > 1 {
		offset = int(v)
	}
	limit := 0
	if v, ok := args["limit"].(float64); ok && v > 0 {
		limit = int(v)
	}
	format := strings.ToLower(strings.TrimSpace(strArg(args, "format")))
	if format == "json" {
		allLines := strings.Split(string(b), "\n")
		totalLines := len(allLines)
		var content string
		if offset <= len(allLines) {
			lines := allLines[offset-1:]
			if limit > 0 && limit < len(lines) {
				lines = lines[:limit]
			}
			content = strings.Join(lines, "\n")
		}
		out, err := json.Marshal(map[string]any{
			"path":        path,
			"sha256":      sha256Hex(b),
			"snapshot":    HashlineSnapshot(b),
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
	if boolArg(args, "raw", false) {
		allLines := strings.Split(string(b), "\n")
		var content string
		if offset <= len(allLines) {
			lines := allLines[offset-1:]
			if limit > 0 && limit < len(lines) {
				lines = lines[:limit]
			}
			content = strings.Join(lines, "\n")
		}
		return content, nil
	}
	_, formatted, _ := FormatHashline(path, b, offset, limit)
	return formatted, nil
}

func parseHashlineEditsArg(args map[string]any) ([]HashlineEdit, error) {
	raw, ok := args["edits"]
	if !ok || raw == nil {
		return nil, fmt.Errorf("edits is required (non-empty array of {op, start, end?, lines?})")
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid edits argument: %w", err)
	}
	var edits []HashlineEdit
	if err := json.Unmarshal(b, &edits); err != nil {
		return nil, fmt.Errorf("invalid edits schema: %w", err)
	}
	if len(edits) == 0 {
		return nil, fmt.Errorf("edits must not be empty")
	}
	return edits, nil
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
	if info.IsDir() {
		return "", fmt.Errorf("cannot edit directory: %s", path)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return "", err
	}
	edits, err := parseHashlineEditsArg(args)
	if err != nil {
		return "", err
	}
	out, newSnapshot, applied, err := ApplyHashlineEdits(b, strArg(args, "snapshot"), edits)
	if err != nil {
		return "", err
	}
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o644
	}
	if err := writeFileAtomic(full, out, perm); err != nil {
		return "", err
	}
	RecordDiff(path, string(b), string(out))
	return fmt.Sprintf("edited %s (%d edit(s)) [#%s]", path, applied, newSnapshot), nil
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
	requestedNotify := boolArg(args, "notify", true)
	notifySession := strArg(args, "notify_session")
	opHash, _ := ComputeOpHash("muse.exec", root, args)
	if boolArg(args, "background", false) {
		snap, err := startExecJobFromArgs(root, args, strArg(args, "approval_id"), opHash)
		if err != nil {
			return "", err
		}
		if strings.EqualFold(strArg(args, "format"), "json") {
			b, err := json.Marshal(struct {
				JobSnapshot
				Detached bool `json:"detached"`
			}{JobSnapshot: snap, Detached: true})
			if err != nil {
				return "", err
			}
			return string(b), nil
		}
		notifyTarget := snap.NotifySession
		if notifyTarget == "" {
			notifyTarget = "(unset: project default session)"
		}
		return fmt.Sprintf("[JOB-STARTED] job_id=%s notify=%v notify_session=%s log=%s\nUse muse.job (action: status|read|kill) if needed.",
			snap.JobID, snap.Notify, notifyTarget, snap.LogPath), nil
	}

	rawTimeout, hasTimeoutKey := args["timeout_seconds"].(float64)
	hasExplicitTimeout := hasTimeoutKey && rawTimeout >= 1
	parsedTimeout := durationArg(args, "timeout_seconds", 60*time.Second, MaxJobTimeout)
	detachAfter := resolveExecDetachAfter(args, parsedTimeout)
	var jobTimeout time.Duration
	switch {
	case hasExplicitTimeout:
		jobTimeout = parsedTimeout
	case detachAfter <= 0:
		jobTimeout = 60 * time.Second
	default:
		jobTimeout = DefaultJobTimeout
	}
	canDetach := detachAfter > 0 && jobTimeout > detachAfter
	waitWindow := detachAfter
	if !canDetach {
		waitWindow = jobTimeout + 5*time.Second
	}

	idleTimeout := durationArg(args, "idle_timeout_seconds", 0, MaxJobTimeout)
	execSpecVal, err := parseExecSpec(root, args, jobTimeout)
	if err != nil {
		return "", err
	}
	// Start with mode="sync" and notify=false so short synchronous runs never
	// emit a duplicate wake-up notification; MarkAutoDetached flips mode to
	// "auto_detached" and enables notify atomically only if we exceed waitWindow.
	snap, err := DefaultJobManager.Start(JobSpec{
		Exec:          execSpecVal,
		ProjectRoot:   root,
		Mode:          JobModeSync,
		Label:         deriveExecJobLabel(execSpecVal, strArg(args, "label")),
		Command:       deriveJobCommand(execSpecVal),
		Cwd:           execSpecVal.Dir,
		Reason:        strArg(args, "reason"),
		Scope:         strArg(args, "scope"),
		Risk:          strArg(args, "risk"),
		Expected:      strArg(args, "expected"),
		ApprovalID:    strings.TrimSpace(strArg(args, "approval_id")),
		OpHash:        strings.TrimSpace(opHash),
		Timeout:       jobTimeout,
		IdleTimeout:   idleTimeout,
		Notify:        false,
		NotifySession: notifySession,
	})
	if err != nil {
		return "", err
	}

	finSnap, finished := DefaultJobManager.Wait(snap.JobID, waitWindow)
	if !finished {
		detachedSnap, stillRunning := DefaultJobManager.MarkAutoDetached(snap.JobID, requestedNotify)
		if stillRunning {
			elapsedLabel := detachAfter.Round(time.Second)
			if !canDetach {
				elapsedLabel = waitWindow.Round(time.Second)
			}
			msg := fmt.Sprintf("command exceeded %s and was automatically handed off to local job harness (%s); you will be notified on completion", elapsedLabel, detachedSnap.JobID)
			if !detachedSnap.Notify {
				msg = fmt.Sprintf("command exceeded %s and was automatically handed off to local job harness (%s)", elapsedLabel, detachedSnap.JobID)
			}
			if strings.EqualFold(strArg(args, "format"), "json") {
				res := map[string]any{
					"detached":       true,
					"job_id":         detachedSnap.JobID,
					"status":         detachedSnap.Status,
					"log_path":       detachedSnap.LogPath,
					"notify":         detachedSnap.Notify,
					"notify_session": detachedSnap.NotifySession,
					"duration_ms":    detachedSnap.DurationMs,
					"message":        msg,
				}
				if detachedSnap.NotifyWarning != "" {
					res["notify_warning"] = detachedSnap.NotifyWarning
				}
				b, err := json.Marshal(res)
				if err != nil {
					return "", err
				}
				return string(b), nil
			}
			notifyTarget := detachedSnap.NotifySession
			if notifyTarget == "" {
				notifyTarget = "(unset: project default session)"
			}
			return fmt.Sprintf("[AUTO-DETACHED] job_id=%s notify=%v notify_session=%s log=%s\n%s\nUse muse.job (action: status|read|kill) if needed.",
				detachedSnap.JobID, detachedSnap.Notify, notifyTarget, detachedSnap.LogPath, msg), nil
		}
		finSnap = detachedSnap
	}

	logRes, readErr := DefaultJobManager.ReadLog(finSnap.JobID, 0, maxCmdOutputBytes, 0)
	content := ""
	truncated := finSnap.Truncated
	if readErr == nil {
		content = logRes.Content
		if !logRes.EOF {
			truncated = true
		}
	}
	exitCode := -1
	if finSnap.ExitCode != nil {
		exitCode = *finSnap.ExitCode
	}
	timedOut := finSnap.Status == "timeout"
	if strings.EqualFold(strArg(args, "format"), "json") {
		b, err := json.Marshal(map[string]any{
			"job_id":      finSnap.JobID,
			"status":      finSnap.Status,
			"exit_code":   exitCode,
			"timed_out":   timedOut,
			"stdout":      content,
			"duration_ms": finSnap.DurationMs,
			"log_path":    finSnap.LogPath,
			"truncated":   truncated,
		})
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if truncated && readErr == nil && !logRes.EOF {
		content += fmt.Sprintf("\n…(output truncated at %d bytes; full log at %s)", maxCmdOutputBytes, finSnap.LogPath)
	}
	if timedOut {
		return content, fmt.Errorf("timeout after %s (job_id=%s)", jobTimeout, finSnap.JobID)
	}
	if finSnap.Status == "killed" || finSnap.Status == "interrupted" {
		return content, fmt.Errorf("job %s (job_id=%s)\n%s", finSnap.Status, finSnap.JobID, content)
	}
	if exitCode != 0 {
		return content, fmt.Errorf("exit status %d (job_id=%s)\n%s", exitCode, finSnap.JobID, content)
	}
	if content == "" {
		return fmt.Sprintf("[job_id=%s]", finSnap.JobID), nil
	}
	return fmt.Sprintf("[job_id=%s]\n%s", finSnap.JobID, content), nil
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

func startExecJobFromArgs(root string, args map[string]any, approvalID, opHash string) (JobSnapshot, error) {
	jobTimeout := durationArg(args, "timeout_seconds", DefaultJobTimeout, MaxJobTimeout)
	idleTimeout := durationArg(args, "idle_timeout_seconds", 0, MaxJobTimeout)
	execSpecVal, err := parseExecSpec(root, args, jobTimeout)
	if err != nil {
		return JobSnapshot{}, err
	}
	return DefaultJobManager.Start(JobSpec{
		Exec:          execSpecVal,
		ProjectRoot:   root,
		Mode:          JobModeBackground,
		Label:         deriveExecJobLabel(execSpecVal, strArg(args, "label")),
		Command:       deriveJobCommand(execSpecVal),
		Cwd:           execSpecVal.Dir,
		Reason:        strArg(args, "reason"),
		Scope:         strArg(args, "scope"),
		Risk:          strArg(args, "risk"),
		Expected:      strArg(args, "expected"),
		ApprovalID:    strings.TrimSpace(approvalID),
		OpHash:        strings.TrimSpace(opHash),
		Timeout:       jobTimeout,
		IdleTimeout:   idleTimeout,
		Notify:        boolArg(args, "notify", true),
		NotifySession: strArg(args, "notify_session"),
	})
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
	jobs := DefaultJobManager.ListFiltered(projFilter, strArg(args, "status"), strArg(args, "mode"))
	if jobs == nil {
		jobs = []JobSnapshot{}
	}
	b, err := json.Marshal(map[string]any{"jobs": jobs})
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
