package mcp

// muse.batch: execute multiple MCP tool operations in one round trip to
// amortize Tailscale/gateway RTT while preserving per-op root isolation,
// audit logging, and backward compatibility with all existing tools.
// Setting parallel=true runs pure read-only ops concurrently (capped at
// maxBatchParallelism) while keeping results strictly in input index order
// and enforcing the same 2 MiB total output budget.

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

const (
	maxBatchOps         = 32
	maxBatchParallelism = 8
	maxBatchOutputBytes = 2 << 20 // 2 MiB total output budget per batch
)

type batchOp struct {
	index    int
	id       string
	toolName string
	args     map[string]any
}

type batchOpOutcome struct {
	ran   bool
	text  string
	err   error
	durMs int64
}

type BatchOpResult struct {
	Index      int    `json:"index"`
	ID         string `json:"id,omitempty"`
	Tool       string `json:"tool"`
	OK         bool   `json:"ok"`
	Result     string `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

type BatchResponse struct {
	OK        bool            `json:"ok"`
	Completed int             `json:"completed"`
	Total     int             `json:"total"`
	Parallel  bool            `json:"parallel,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	Results   []BatchOpResult `json:"results"`
}

func isReadOnlyBatchOp(name string, args map[string]any) bool {
	switch name {
	case "muse.read":
		return true
	case "muse.job":
		return isJobReadOnlyAction(jobAction(args))
	default:
		return false
	}
}

func parseBatchOps(rawOps []any, defaultProject string, parallel bool) ([]batchOp, error) {
	ops := make([]batchOp, 0, len(rawOps))
	for i, raw := range rawOps {
		opMap, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("ops[%d] must be an object", i)
		}
		toolName := strArg(opMap, "tool")
		if toolName == "" {
			return nil, fmt.Errorf("ops[%d].tool is required", i)
		}
		if toolName == "muse.batch" {
			return nil, fmt.Errorf("nested muse.batch is not allowed (ops[%d])", i)
		}
		opArgs := map[string]any{}
		if rawArgs, ok := opMap["args"].(map[string]any); ok {
			for k, v := range rawArgs {
				opArgs[k] = v
			}
		}
		if parallel && !isReadOnlyBatchOp(toolName, opArgs) {
			return nil, fmt.Errorf("parallel batch only allows read-only tools (muse.read, muse.job action=list|status|read); got %s at ops[%d]", toolName, i)
		}
		if defaultProject != "" && strArg(opArgs, "project") == "" {
			opArgs["project"] = defaultProject
		}
		ops = append(ops, batchOp{
			index:    i,
			id:       strArg(opMap, "id"),
			toolName: toolName,
			args:     opArgs,
		})
	}
	return ops, nil
}

func appendBatchOutcome(resp *BatchResponse, op batchOp, text string, err error, durMs int64, usedBytes *int) {
	res := BatchOpResult{
		Index:      op.index,
		ID:         op.id,
		Tool:       op.toolName,
		OK:         err == nil,
		DurationMs: durMs,
	}
	if err != nil {
		res.Error = err.Error()
		resp.OK = false
	} else {
		rem := maxBatchOutputBytes - *usedBytes
		if rem <= 0 {
			res.Result = i18n.T("…（batch 總輸出超過 2MB 已截斷）")
			resp.Truncated = true
		} else if len(text) > rem {
			res.Result = text[:rem] + i18n.T("\n…（batch 總輸出超過 2MB 已截斷）")
			*usedBytes = maxBatchOutputBytes
			resp.Truncated = true
		} else {
			res.Result = text
			*usedBytes += len(text)
		}
	}
	resp.Results = append(resp.Results, res)
	resp.Completed++
}

func toolBatch(defaultProject string, args map[string]any) (string, error) {
	rawOps, ok := args["ops"].([]any)
	if !ok || len(rawOps) == 0 {
		return "", fmt.Errorf("ops must be a non-empty array")
	}
	if len(rawOps) > maxBatchOps {
		return "", fmt.Errorf("batch exceeds maximum of %d ops (got %d)", maxBatchOps, len(rawOps))
	}
	parallel := boolArg(args, "parallel", false)
	ops, err := parseBatchOps(rawOps, defaultProject, parallel)
	if err != nil {
		return "", err
	}
	defaultRoot, rerr := cfg.ResolveProjectRoot(defaultProject)
	if rerr != nil {
		return "", rerr
	}
	// Atomic pre-flight approval check across all ops BEFORE running anything.
	if err := DefaultApprovalGate.PreFlightBatch(defaultRoot, ops, args); err != nil {
		return "", err
	}

	stopOnError := !parallel
	if v, ok := args["stop_on_error"].(bool); ok {
		stopOnError = v
	}
	deadline := time.Now().Add(timeoutArg(args, 180*time.Second))

	resp := BatchResponse{
		OK:       true,
		Total:    len(ops),
		Parallel: parallel,
		Results:  make([]BatchOpResult, 0, len(ops)),
	}
	usedBytes := 0

	if parallel {
		outcomes := make([]batchOpOutcome, len(ops))
		sem := make(chan struct{}, maxBatchParallelism)
		var wg sync.WaitGroup
		var anyErr atomic.Bool

		for i, op := range ops {
			wg.Add(1)
			go func(idx int, op batchOp) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				if stopOnError && anyErr.Load() {
					return
				}
				if time.Now().After(deadline) {
					outcomes[idx] = batchOpOutcome{ran: true, err: fmt.Errorf("batch timeout exceeded")}
					anyErr.Store(true)
					return
				}
				start := time.Now()
				opRoot, rootErr := cfg.ResolveProjectRoot(strArg(op.args, "project"))
				var text string
				var callErr error
				if rootErr != nil {
					callErr = rootErr
				} else {
					text, callErr = callToolDirect(op.toolName, opRoot, op.args)
				}
				durMs := time.Since(start).Milliseconds()
				Audit(fmt.Sprintf("batch[%d] %s %s", op.index, op.toolName, AuditTarget(op.args)), callErr)
				if callErr != nil {
					anyErr.Store(true)
				}
				outcomes[idx] = batchOpOutcome{ran: true, text: text, err: callErr, durMs: durMs}
			}(i, op)
		}
		wg.Wait()

		for i, op := range ops {
			o := outcomes[i]
			if !o.ran {
				continue
			}
			appendBatchOutcome(&resp, op, o.text, o.err, o.durMs, &usedBytes)
		}
	} else {
		for _, op := range ops {
			if time.Now().After(deadline) {
				resp.OK = false
				resp.Results = append(resp.Results, BatchOpResult{
					Index: op.index,
					OK:    false,
					Error: "batch timeout exceeded",
				})
				break
			}
			start := time.Now()
			opRoot, rootErr := cfg.ResolveProjectRoot(strArg(op.args, "project"))
			var text string
			var callErr error
			if rootErr != nil {
				callErr = rootErr
			} else {
				text, callErr = callToolDirect(op.toolName, opRoot, op.args)
			}
			durMs := time.Since(start).Milliseconds()
			Audit(fmt.Sprintf("batch[%d] %s %s", op.index, op.toolName, AuditTarget(op.args)), callErr)

			appendBatchOutcome(&resp, op, text, callErr, durMs, &usedBytes)
			if callErr != nil && stopOnError {
				break
			}
		}
	}

	b, err := json.Marshal(resp)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
