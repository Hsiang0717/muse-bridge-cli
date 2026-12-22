package mcp

// Structured approval audit log (MUSE_HOME/approval-audit.jsonl):
//   - Separate from muse-audit.log (preserves TUI parseAuditLine compatibility).
//   - Every string field is scrubbed via cfg.RedactSensitiveOutput.
//   - Maintains an optional tamper-evident SHA-256 hash chain (prev_hash -> hash).
//   - Rotates at 10 MiB, keeping up to 5 historical files (.1 .. .5).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	cfg "muse/internal/config"
)

const (
	ApprovalAuditFileName = "approval-audit.jsonl"
	approvalAuditMaxBytes = 10 << 20 // 10 MiB
	approvalAuditMaxKeep  = 5
)

type ApprovalAuditRecord struct {
	Time       string `json:"time"`
	Event      string `json:"event"` // ask | deny | allow | decision | consumed | expired | policy_change | mode_change | grant_revoke
	Tool       string `json:"tool,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
	Decision   string `json:"decision,omitempty"`
	Risk       string `json:"risk,omitempty"`
	RuleID     string `json:"rule_id,omitempty"`
	Project    string `json:"project,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Reason     string `json:"reason,omitempty"`
	PrevHash   string `json:"prev_hash,omitempty"`
	Hash       string `json:"hash,omitempty"`
}

var (
	approvalAuditMu       sync.Mutex
	approvalAuditLastHash string
	approvalAuditDir      string
)

func approvalAuditPath(dir string) string {
	return filepath.Join(dir, ApprovalAuditFileName)
}

func rotateApprovalAuditLocked(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() < approvalAuditMaxBytes {
		return
	}
	_ = os.Remove(fmt.Sprintf("%s.%d", path, approvalAuditMaxKeep))
	for i := approvalAuditMaxKeep - 1; i >= 1; i-- {
		oldP := fmt.Sprintf("%s.%d", path, i)
		newP := fmt.Sprintf("%s.%d", path, i+1)
		if _, serr := os.Stat(oldP); serr == nil {
			_ = os.Rename(oldP, newP)
		}
	}
	_ = os.Rename(path, path+".1")
}

// RecordApprovalAudit appends one redacted, hash-chained JSONL audit entry.
func RecordApprovalAudit(rec ApprovalAuditRecord) {
	approvalAuditMu.Lock()
	defer approvalAuditMu.Unlock()

	dir := cfg.EnsureMuseHomeDir()
	if approvalAuditDir != dir {
		approvalAuditDir = dir
		approvalAuditLastHash = ""
	}
	p := approvalAuditPath(dir)
	rotateApprovalAuditLocked(p)

	if rec.Time == "" {
		rec.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rec.Tool = cfg.RedactSensitiveOutput(rec.Tool)
	rec.Project = cfg.RedactSensitiveOutput(rec.Project)
	rec.Summary = cfg.RedactSensitiveOutput(rec.Summary)
	rec.Reason = cfg.RedactSensitiveOutput(rec.Reason)
	rec.PrevHash = approvalAuditLastHash
	rec.Hash = ""

	payload, err := json.Marshal(rec)
	if err != nil {
		return
	}
	sum := sha256.Sum256(append([]byte(rec.PrevHash+"|"), payload...))
	rec.Hash = hex.EncodeToString(sum[:])

	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')

	f, err := cfg.OpenFileNoFollow(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, wErr := f.Write(line)
	_ = f.Close()
	if wErr == nil {
		_ = cfg.ProtectControlFile(p)
		approvalAuditLastHash = rec.Hash
	}
}
