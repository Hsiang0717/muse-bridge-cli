package main

// File MCP tool schema and handlers (muse.read/edit/write/exec + herdr.hc).
// Every call resolves its allowed project root via resolveProjectRoot and
// enforces root/symlink confinement via resolveInRoot (mcp_exec.go).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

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

func strArg(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func timeoutArg(args map[string]any, fallback time.Duration) time.Duration {
	if v, ok := args["timeout_seconds"].(float64); ok && v >= 1 && v <= 600 {
		return time.Duration(v) * time.Second
	}
	return fallback
}

func callTool(name string, args map[string]any) (string, error) {
	root, err := resolveProjectRoot(strArg(args, "project"))
	if err != nil {
		return "", err
	}
	switch name {
	case "muse.read":
		return toolRead(root, args)
	case "muse.edit":
		return toolEdit(root, args)
	case "muse.write":
		return toolWrite(root, args)
	case "muse.exec":
		return toolExec(root, args)
	case "herdr.hc":
		return toolHerdrHC(root, args)
	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}
}

func toolRead(root string, args map[string]any) (string, error) {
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
}

func toolEdit(root string, args map[string]any) (string, error) {
	path := strArg(args, "path")
	full, err := resolveInRoot(root, path)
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
	recordDiff(path, string(b), out)
	return "edited " + path, nil
}

func toolWrite(root string, args map[string]any) (string, error) {
	path := strArg(args, "path")
	full, err := resolveInRoot(root, path)
	if err != nil {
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
		recordDiff(path, string(oldBytes), string(oldBytes)+content)
	} else {
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return "", err
		}
		recordDiff(path, string(oldBytes), content)
	}
	return "wrote " + path, nil
}

func toolExec(root string, args map[string]any) (string, error) {
	return runShellInDir(root, strArg(args, "command"), timeoutArg(args, 60*time.Second))
}

func toolHerdrHC(root string, args map[string]any) (string, error) {
	raw, _ := args["args"].([]any)
	var argv []string
	for _, a := range raw {
		s, _ := a.(string)
		argv = append(argv, s)
	}
	if len(argv) > 0 && argv[0] == "attach" {
		return "", fmt.Errorf("interactive attach is not supported")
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
	out, err := runCmd(cmd, timeoutArg(args, 60*time.Second))
	if info != "" {
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		out += info + "\n"
	}
	return out, err
}
