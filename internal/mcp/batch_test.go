package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cfg "muse/internal/config"
)

func TestBatchParallelReadOnlyOrderingAndBudget(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	for name, body := range map[string]string{
		"a.txt": "alpha",
		"b.txt": "beta",
		"c.txt": "gamma",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := CallTool("muse.batch", map[string]any{
		"parallel": true,
		"ops": []any{
			map[string]any{"id": "r1", "tool": "muse.read", "args": map[string]any{"path": "a.txt"}},
			map[string]any{"id": "jl", "tool": "muse.job", "args": map[string]any{"action": "list"}},
			map[string]any{"id": "r2", "tool": "muse.read", "args": map[string]any{"path": "b.txt"}},
			map[string]any{"id": "r3", "tool": "muse.read", "args": map[string]any{"path": "c.txt"}},
		},
	})
	if err != nil {
		t.Fatalf("parallel batch failed: %v", err)
	}
	var resp BatchResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || !resp.Parallel || resp.Completed != 4 || resp.Total != 4 {
		t.Fatalf("unexpected parallel batch header: %+v", resp)
	}
	if resp.Results[0].ID != "r1" || resp.Results[0].Result != "alpha" ||
		resp.Results[1].ID != "jl" || !strings.Contains(resp.Results[1].Result, "jobs") ||
		resp.Results[2].ID != "r2" || resp.Results[2].Result != "beta" ||
		resp.Results[3].ID != "r3" || resp.Results[3].Result != "gamma" {
		t.Fatalf("results out of order or wrong: %+v", resp.Results)
	}

	// Missing file in parallel batch defaults to stop_on_error=false so siblings finish.
	rawPartial, err := CallTool("muse.batch", map[string]any{
		"parallel": true,
		"ops": []any{
			map[string]any{"id": "miss", "tool": "muse.read", "args": map[string]any{"path": "nope.txt"}},
			map[string]any{"id": "ok", "tool": "muse.read", "args": map[string]any{"path": "a.txt"}},
		},
	})
	if err != nil {
		t.Fatalf("parallel batch with op error should return structured JSON: %v", err)
	}
	var partResp BatchResponse
	if err := json.Unmarshal([]byte(rawPartial), &partResp); err != nil {
		t.Fatal(err)
	}
	if partResp.OK || partResp.Completed != 2 || partResp.Results[0].OK || !partResp.Results[1].OK || partResp.Results[1].Result != "alpha" {
		t.Fatalf("unexpected partial parallel response: %+v", partResp)
	}

	// Verify audit log contains per-op entries from parallel batch.
	auditBytes, err := os.ReadFile(filepath.Join(cfg.MuseHomeDir(), "muse-audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	auditText := string(auditBytes)
	for _, needle := range []string{"batch[0] muse.read a.txt", "batch[1] muse.job", "batch[2] muse.read b.txt", "batch[3] muse.read c.txt"} {
		if !strings.Contains(auditText, needle) {
			t.Errorf("audit log missing %q", needle)
		}
	}

	// Enforce 2 MiB total output budget deterministically in index order.
	bigContent := strings.Repeat("x", (1<<20)+512*1024)
	if err := os.WriteFile(filepath.Join(dir, "big1.txt"), []byte(bigContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big2.txt"), []byte(bigContent), 0o644); err != nil {
		t.Fatal(err)
	}
	rawBig, err := CallTool("muse.batch", map[string]any{
		"parallel": true,
		"ops": []any{
			map[string]any{"id": "b1", "tool": "muse.read", "args": map[string]any{"path": "big1.txt"}},
			map[string]any{"id": "b2", "tool": "muse.read", "args": map[string]any{"path": "big2.txt"}},
		},
	})
	if err != nil {
		t.Fatalf("big parallel batch failed: %v", err)
	}
	var bigResp BatchResponse
	if err := json.Unmarshal([]byte(rawBig), &bigResp); err != nil {
		t.Fatal(err)
	}
	if !bigResp.Truncated || !strings.Contains(bigResp.Results[1].Result, "已截斷") {
		t.Fatalf("expected deterministic truncation on index 1: truncated=%v len0=%d len1=%d",
			bigResp.Truncated, len(bigResp.Results[0].Result), len(bigResp.Results[1].Result))
	}
}

func TestBatchParallelRejectsMutatingOpsBeforeExecution(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	sentinel := filepath.Join(dir, "should-not-exist.txt")
	if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		tool string
		args map[string]any
	}{
		{tool: "muse.write", args: map[string]any{"path": "should-not-exist.txt", "content": "nope"}},
		{tool: "muse.edit", args: map[string]any{"path": "should-not-exist.txt", "content": "nope"}},
		{tool: "muse.exec", args: map[string]any{"path": "should-not-exist.txt", "content": "nope"}},
		{tool: "muse.job_start", args: map[string]any{"path": "should-not-exist.txt", "content": "nope"}},
		{tool: "muse.job", args: map[string]any{"action": "kill", "job_id": "job-nope"}},
		{tool: "muse.job", args: map[string]any{"action": "bogus"}},
		{tool: "muse.job", args: map[string]any{}},
		{tool: "muse.job_draft", args: map[string]any{"action": "set", "jobs": map[string]any{}}},
		{tool: "herdr.hc", args: map[string]any{"args": []any{"send", "t1", "hi"}}},
	}
	for _, tc := range cases {
		_, err := CallTool("muse.batch", map[string]any{
			"parallel": true,
			"ops": []any{
				map[string]any{"tool": "muse.read", "args": map[string]any{"path": "ok.txt"}},
				map[string]any{"tool": tc.tool, "args": tc.args},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("parallel batch should reject %s (%v), got err=%v", tc.tool, tc.args, err)
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatal("mutating op should never have executed")
	}
}
