package main

// muse.batch: execute multiple MCP tool operations in one round trip to
// amortize Tailscale/gateway RTT while preserving per-op root isolation,
// audit logging, and backward compatibility with all existing tools.

import (
	"encoding/json"
	"fmt"
	"time"
)

const (
	maxBatchOps         = 32
	maxBatchOutputBytes = 2 << 20 // 2 MiB total output budget per batch
)

type batchOpResult struct {
	Index      int    `json:"index"`
	ID         string `json:"id,omitempty"`
	Tool       string `json:"tool"`
	OK         bool   `json:"ok"`
	Result     string `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

type batchResponse struct {
	OK        bool            `json:"ok"`
	Completed int             `json:"completed"`
	Total     int             `json:"total"`
	Truncated bool            `json:"truncated,omitempty"`
	Results   []batchOpResult `json:"results"`
}

func toolBatch(defaultProject string, args map[string]any) (string, error) {
	rawOps, ok := args["ops"].([]any)
	if !ok || len(rawOps) == 0 {
		return "", fmt.Errorf("ops must be a non-empty array")
	}
	if len(rawOps) > maxBatchOps {
		return "", fmt.Errorf("batch exceeds maximum of %d ops (got %d)", maxBatchOps, len(rawOps))
	}
	stopOnError := true
	if v, ok := args["stop_on_error"].(bool); ok {
		stopOnError = v
	}
	deadline := time.Now().Add(timeoutArg(args, 180*time.Second))

	resp := batchResponse{
		OK:      true,
		Total:   len(rawOps),
		Results: make([]batchOpResult, 0, len(rawOps)),
	}
	usedBytes := 0

	for i, raw := range rawOps {
		if time.Now().After(deadline) {
			resp.OK = false
			resp.Results = append(resp.Results, batchOpResult{
				Index: i,
				OK:    false,
				Error: "batch timeout exceeded",
			})
			break
		}
		opMap, ok := raw.(map[string]any)
		if !ok {
			return "", fmt.Errorf("ops[%d] must be an object", i)
		}
		toolName := strArg(opMap, "tool")
		if toolName == "" {
			return "", fmt.Errorf("ops[%d].tool is required", i)
		}
		if toolName == "muse.batch" {
			return "", fmt.Errorf("nested muse.batch is not allowed (ops[%d])", i)
		}
		opID := strArg(opMap, "id")
		opArgs := map[string]any{}
		if rawArgs, ok := opMap["args"].(map[string]any); ok {
			for k, v := range rawArgs {
				opArgs[k] = v
			}
		}
		if defaultProject != "" && strArg(opArgs, "project") == "" {
			opArgs["project"] = defaultProject
		}

		start := time.Now()
		text, err := callTool(toolName, opArgs)
		durMs := time.Since(start).Milliseconds()
		audit(fmt.Sprintf("batch[%d] %s %s", i, toolName, auditTarget(opArgs)), err)

		res := batchOpResult{
			Index:      i,
			ID:         opID,
			Tool:       toolName,
			OK:         err == nil,
			DurationMs: durMs,
		}
		if err != nil {
			res.Error = err.Error()
			resp.OK = false
		} else {
			rem := maxBatchOutputBytes - usedBytes
			if rem <= 0 {
				res.Result = "…（batch 總輸出超過 2MB 已截斷）"
				resp.Truncated = true
			} else if len(text) > rem {
				res.Result = text[:rem] + "\n…（batch 總輸出超過 2MB 已截斷）"
				usedBytes = maxBatchOutputBytes
				resp.Truncated = true
			} else {
				res.Result = text
				usedBytes += len(text)
			}
		}
		resp.Results = append(resp.Results, res)
		resp.Completed++
		if err != nil && stopOnError {
			break
		}
	}

	b, err := json.Marshal(resp)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
