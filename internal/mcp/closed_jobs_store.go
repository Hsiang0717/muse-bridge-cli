package mcp

// Separate Draft vs Sealed Closed Jobs store under MUSE_HOME:
//   - closed-jobs.draft.json        (human + agent co-editable draft)
//   - closed-jobs.locked.json       (immutable sealed snapshot, hard-blocked for MCP)
//   - closed-jobs.locked.sha256     (canonical SHA-256 baseline, hard-blocked for MCP)
//
// Naming deliberately uses seal/unseal (NOT lock/unlock) to avoid polarity
// collision with ApprovalGate panic_lock (emergency lockdown).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	cfg "muse/internal/config"
)

const (
	ClosedJobsDraftFileName      = "closed-jobs.draft.json"
	ClosedJobsLockedFileName     = "closed-jobs.locked.json"
	ClosedJobsLockedHashFileName = "closed-jobs.locked.sha256"
	ClosedJobsStoreVersion       = 1

	ClosedJobsStatusUnsealed = "unsealed"
	ClosedJobsStatusSealed   = "sealed"
	ClosedJobsStatusTampered = "tampered"
)

// ClosedJobsDraftDoc is the co-editable draft document for Closed Jobs.
type ClosedJobsDraftDoc struct {
	Version           int                          `json:"version"`
	UpdatedAt         string                       `json:"updated_at,omitempty"`
	UpdatedBy         string                       `json:"updated_by,omitempty"`
	MaxConcurrentJobs int                          `json:"max_concurrent_jobs,omitempty"`
	DefaultTimeout    string                       `json:"default_timeout,omitempty"`
	MaxTimeout        string                       `json:"max_timeout,omitempty"`
	RetainDuration    string                       `json:"retain_duration,omitempty"`
	MaxRetained       int                          `json:"max_retained,omitempty"`
	Jobs              map[string]ClosedJobTemplate `json:"jobs,omitempty"`
}

// ClosedJobsSealedDoc is the immutable snapshot written on TUI Seal.
type ClosedJobsSealedDoc struct {
	Version           int                          `json:"version"`
	SealedAt          string                       `json:"sealed_at"`
	MaxConcurrentJobs int                          `json:"max_concurrent_jobs,omitempty"`
	DefaultTimeout    string                       `json:"default_timeout,omitempty"`
	MaxTimeout        string                       `json:"max_timeout,omitempty"`
	RetainDuration    string                       `json:"retain_duration,omitempty"`
	MaxRetained       int                          `json:"max_retained,omitempty"`
	Jobs              map[string]ClosedJobTemplate `json:"jobs"`
}

// ClosedJobsState combines draft, sealed snapshot, integrity status, and diff.
type ClosedJobsState struct {
	Status       string              `json:"status"` // unsealed | sealed | tampered
	SealedSHA256 string              `json:"sealed_sha256,omitempty"`
	BaseSHA256   string              `json:"baseline_sha256,omitempty"`
	SealedAt     string              `json:"sealed_at,omitempty"`
	Draft        ClosedJobsDraftDoc  `json:"draft"`
	Sealed       *ClosedJobsSealedDoc `json:"sealed,omitempty"`
	Diff         []PolicyDiffItem    `json:"diff,omitempty"`
	Issues       []PolicyIssue       `json:"issues,omitempty"`
	Error        string              `json:"error,omitempty"`
}

func ClosedJobsDraftPath(dir string) string      { return filepath.Join(dir, ClosedJobsDraftFileName) }
func ClosedJobsLockedPath(dir string) string     { return filepath.Join(dir, ClosedJobsLockedFileName) }
func ClosedJobsLockedHashPath(dir string) string { return filepath.Join(dir, ClosedJobsLockedHashFileName) }

// CanonicalClosedJobsJSON returns deterministic JSON bytes (Go's json.Marshal
// sorts map keys lexicographically) with no trailing whitespace.
func CanonicalClosedJobsJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b), nil
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func draftToPolicy(d ClosedJobsDraftDoc) ApprovalPolicy {
	pol := DefaultApprovalPolicy(nil, "")
	jobs := d.Jobs
	if jobs == nil {
		jobs = map[string]ClosedJobTemplate{}
	}
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled:           true,
		MaxConcurrentJobs: d.MaxConcurrentJobs,
		DefaultTimeout:    d.DefaultTimeout,
		MaxTimeout:        d.MaxTimeout,
		RetainDuration:    d.RetainDuration,
		MaxRetained:       d.MaxRetained,
		Jobs:              jobs,
	}
	return pol
}

func sealedToPolicy(s *ClosedJobsSealedDoc) ApprovalPolicy {
	pol := DefaultApprovalPolicy(nil, "")
	if s == nil {
		return pol
	}
	jobs := s.Jobs
	if jobs == nil {
		jobs = map[string]ClosedJobTemplate{}
	}
	pol.ClosedJobs = &ClosedJobsPolicy{
		Enabled:           true,
		MaxConcurrentJobs: s.MaxConcurrentJobs,
		DefaultTimeout:    s.DefaultTimeout,
		MaxTimeout:        s.MaxTimeout,
		RetainDuration:    s.RetainDuration,
		MaxRetained:       s.MaxRetained,
		Jobs:              jobs,
	}
	return pol
}

// ValidateClosedJobsDraft validates a draft document reusing ValidateClosedJobsPolicy.
func ValidateClosedJobsDraft(doc ClosedJobsDraftDoc) []PolicyIssue {
	var issues []PolicyIssue
	pol := draftToPolicy(doc)
	ValidateClosedJobsPolicy(
		&pol,
		func(code, field string, line int, msg string) {
			issues = append(issues, PolicyIssue{Severity: "error", Code: code, Field: field, Line: line, Message: msg})
		},
		func(code, field, msg string) {
			issues = append(issues, PolicyIssue{Severity: "warning", Code: code, Field: field, Message: msg})
		},
	)
	return issues
}

func hasErrorIssues(issues []PolicyIssue) bool {
	for _, it := range issues {
		if it.Severity == "error" {
			return true
		}
	}
	return false
}

// LoadClosedJobsDraft reads closed-jobs.draft.json; returns an empty v1 draft if missing.
func LoadClosedJobsDraft(dir string) (ClosedJobsDraftDoc, error) {
	p := ClosedJobsDraftPath(dir)
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return ClosedJobsDraftDoc{Version: ClosedJobsStoreVersion, Jobs: map[string]ClosedJobTemplate{}}, nil
		}
		return ClosedJobsDraftDoc{}, err
	}
	var doc ClosedJobsDraftDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ClosedJobsDraftDoc{}, fmt.Errorf("parse %s: %w", ClosedJobsDraftFileName, err)
	}
	if doc.Version == 0 {
		doc.Version = ClosedJobsStoreVersion
	}
	if doc.Jobs == nil {
		doc.Jobs = map[string]ClosedJobTemplate{}
	}
	return doc, nil
}

// SaveClosedJobsDraft validates and atomically writes closed-jobs.draft.json.
func SaveClosedJobsDraft(dir string, doc ClosedJobsDraftDoc, updatedBy string) ([]PolicyIssue, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if doc.Version == 0 {
		doc.Version = ClosedJobsStoreVersion
	}
	if doc.Jobs == nil {
		doc.Jobs = map[string]ClosedJobTemplate{}
	}
	issues := ValidateClosedJobsDraft(doc)
	if hasErrorIssues(issues) {
		return issues, fmt.Errorf("closed jobs draft validation failed")
	}
	doc.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if updatedBy != "" {
		doc.UpdatedBy = updatedBy
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return issues, err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(ClosedJobsDraftPath(dir), raw, 0o600); err != nil {
		return issues, err
	}
	RecordApprovalAudit(ApprovalAuditRecord{
		Event:   "closed_jobs_draft_save",
		Summary: fmt.Sprintf("draft saved (%d templates, by=%s)", len(doc.Jobs), doc.UpdatedBy),
	})
	return issues, nil
}

// LoadClosedJobsSealed verifies closed-jobs.locked.json against closed-jobs.locked.sha256.
func LoadClosedJobsSealed(dir string) (doc *ClosedJobsSealedDoc, status, sha, baseHash string, err error) {
	lockedPath := ClosedJobsLockedPath(dir)
	hashPath := ClosedJobsLockedHashPath(dir)
	raw, rerr := os.ReadFile(lockedPath)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			if _, herr := os.Stat(hashPath); herr == nil {
				return nil, ClosedJobsStatusTampered, "", "", fmt.Errorf("locked snapshot missing while sha256 baseline exists")
			}
			return nil, ClosedJobsStatusUnsealed, "", "", nil
		}
		return nil, ClosedJobsStatusTampered, "", "", rerr
	}
	baseRaw, herr := os.ReadFile(hashPath)
	if herr != nil {
		return nil, ClosedJobsStatusTampered, sha256HexBytes(bytes.TrimSpace(raw)), "", fmt.Errorf("read %s: %w", ClosedJobsLockedHashFileName, herr)
	}
	baseHash = strings.TrimSpace(strings.ToLower(string(baseRaw)))
	var parsed ClosedJobsSealedDoc
	if uerr := json.Unmarshal(raw, &parsed); uerr != nil {
		return nil, ClosedJobsStatusTampered, sha256HexBytes(bytes.TrimSpace(raw)), baseHash, fmt.Errorf("parse %s: %w", ClosedJobsLockedFileName, uerr)
	}
	if parsed.Jobs == nil {
		parsed.Jobs = map[string]ClosedJobTemplate{}
	}
	canon, cerr := CanonicalClosedJobsJSON(parsed)
	if cerr != nil {
		return nil, ClosedJobsStatusTampered, "", baseHash, cerr
	}
	sha = sha256HexBytes(canon)
	rawHash := sha256HexBytes(bytes.TrimSpace(raw))
	if baseHash == "" || (!strings.EqualFold(sha, baseHash) && !strings.EqualFold(rawHash, baseHash)) {
		return &parsed, ClosedJobsStatusTampered, sha, baseHash, fmt.Errorf("sealed hash mismatch (expected %s, got %s)", baseHash, sha)
	}
	return &parsed, ClosedJobsStatusSealed, sha, baseHash, nil
}

// GetClosedJobsState loads draft, sealed snapshot, integrity state, and diff.
func GetClosedJobsState(dir string) ClosedJobsState {
	draft, draftErr := LoadClosedJobsDraft(dir)
	sealed, status, sha, baseHash, sealedErr := LoadClosedJobsSealed(dir)
	st := ClosedJobsState{
		Status:       status,
		SealedSHA256: sha,
		BaseSHA256:   baseHash,
		Draft:        draft,
		Sealed:       sealed,
		Issues:       ValidateClosedJobsDraft(draft),
	}
	if sealed != nil {
		st.SealedAt = sealed.SealedAt
		st.Diff = DiffPolicies(sealedToPolicy(sealed), draftToPolicy(draft))
	} else if len(draft.Jobs) > 0 {
		st.Diff = DiffPolicies(DefaultApprovalPolicy(nil, ""), draftToPolicy(draft))
	}
	if draftErr != nil {
		st.Error = draftErr.Error()
	} else if sealedErr != nil {
		st.Error = sealedErr.Error()
	}
	return st
}

// SealClosedJobs validates the current draft, writes canonical JSON + SHA-256
// to closed-jobs.locked.json / .sha256, and records an audit event.
func SealClosedJobs(dir string) (ClosedJobsState, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ClosedJobsState{}, err
	}
	draft, err := LoadClosedJobsDraft(dir)
	if err != nil {
		return ClosedJobsState{}, err
	}
	issues := ValidateClosedJobsDraft(draft)
	if hasErrorIssues(issues) {
		return ClosedJobsState{Status: ClosedJobsStatusUnsealed, Draft: draft, Issues: issues}, fmt.Errorf("cannot seal: draft has validation errors")
	}
	sealed := ClosedJobsSealedDoc{
		Version:           ClosedJobsStoreVersion,
		SealedAt:          time.Now().UTC().Format(time.RFC3339),
		MaxConcurrentJobs: draft.MaxConcurrentJobs,
		DefaultTimeout:    draft.DefaultTimeout,
		MaxTimeout:        draft.MaxTimeout,
		RetainDuration:    draft.RetainDuration,
		MaxRetained:       draft.MaxRetained,
		Jobs:              draft.Jobs,
	}
	if sealed.Jobs == nil {
		sealed.Jobs = map[string]ClosedJobTemplate{}
	}
	canon, err := CanonicalClosedJobsJSON(sealed)
	if err != nil {
		return ClosedJobsState{}, err
	}
	sha := sha256HexBytes(canon)
	pretty, err := json.MarshalIndent(sealed, "", "  ")
	if err != nil {
		return ClosedJobsState{}, err
	}
	pretty = append(pretty, '\n')
	if err := writeFileAtomic(ClosedJobsLockedPath(dir), pretty, 0o600); err != nil {
		return ClosedJobsState{}, err
	}
	if err := writeFileAtomic(ClosedJobsLockedHashPath(dir), []byte(sha+"\n"), 0o600); err != nil {
		return ClosedJobsState{}, err
	}
	_ = cfg.ProtectControlFile(ClosedJobsLockedPath(dir))
	_ = cfg.ProtectControlFile(ClosedJobsLockedHashPath(dir))
	RecordApprovalAudit(ApprovalAuditRecord{
		Event:   "closed_jobs_seal",
		Summary: fmt.Sprintf("sealed %d templates sha256=%s", len(sealed.Jobs), sha[:12]),
	})
	return GetClosedJobsState(dir), nil
}

// UnsealClosedJobs removes the sealed snapshot + baseline hash while keeping
// the draft intact, reopening closed jobs for human+agent co-editing.
func UnsealClosedJobs(dir string) (ClosedJobsState, error) {
	if err := os.Remove(ClosedJobsLockedPath(dir)); err != nil && !os.IsNotExist(err) {
		return ClosedJobsState{}, err
	}
	if err := os.Remove(ClosedJobsLockedHashPath(dir)); err != nil && !os.IsNotExist(err) {
		return ClosedJobsState{}, err
	}
	RecordApprovalAudit(ApprovalAuditRecord{
		Event:   "closed_jobs_unseal",
		Summary: "unsealed closed jobs (reopened draft for editing)",
	})
	return GetClosedJobsState(dir), nil
}

// ImportLegacyClosedJobsToDraft copies legacy approval-policy.json closed_jobs
// templates into closed-jobs.draft.json without overwriting existing draft entries
// unless overwrite is true.
func ImportLegacyClosedJobsToDraft(dir string, legacy *ClosedJobsPolicy, overwrite bool) (int, ClosedJobsDraftDoc, error) {
	draft, err := LoadClosedJobsDraft(dir)
	if err != nil {
		return 0, ClosedJobsDraftDoc{}, err
	}
	if legacy == nil || len(legacy.Jobs) == 0 {
		return 0, draft, nil
	}
	imported := 0
	for name, tpl := range legacy.Jobs {
		if _, exists := draft.Jobs[name]; exists && !overwrite {
			continue
		}
		draft.Jobs[name] = tpl
		imported++
	}
	if draft.MaxConcurrentJobs == 0 && legacy.MaxConcurrentJobs > 0 {
		draft.MaxConcurrentJobs = legacy.MaxConcurrentJobs
	}
	if draft.DefaultTimeout == "" && legacy.DefaultTimeout != "" {
		draft.DefaultTimeout = legacy.DefaultTimeout
	}
	if draft.MaxTimeout == "" && legacy.MaxTimeout != "" {
		draft.MaxTimeout = legacy.MaxTimeout
	}
	if draft.RetainDuration == "" && legacy.RetainDuration != "" {
		draft.RetainDuration = legacy.RetainDuration
	}
	if draft.MaxRetained == 0 && legacy.MaxRetained > 0 {
		draft.MaxRetained = legacy.MaxRetained
	}
	if imported > 0 {
		if _, err := SaveClosedJobsDraft(dir, draft, "legacy-import"); err != nil {
			return 0, draft, err
		}
		RecordApprovalAudit(ApprovalAuditRecord{
			Event:   "closed_jobs_import",
			Summary: fmt.Sprintf("imported %d legacy templates to draft", imported),
		})
	}
	return imported, draft, nil
}

// OverlaySealedClosedJobs overlays sealed closed-jobs.locked.json onto base
// when present. Returns the effective policy, sealed status, and sealed SHA-256.
func OverlaySealedClosedJobs(dir string, base ApprovalPolicy) (ApprovalPolicy, string, string) {
	sealed, status, sha, _, _ := LoadClosedJobsSealed(dir)
	switch status {
	case ClosedJobsStatusSealed:
		if sealed == nil {
			return base, status, sha
		}
		cj := &ClosedJobsPolicy{}
		if base.ClosedJobs != nil {
			cp := *base.ClosedJobs
			cj = &cp
		}
		cj.Enabled = true
		if sealed.MaxConcurrentJobs > 0 {
			cj.MaxConcurrentJobs = sealed.MaxConcurrentJobs
		}
		if sealed.DefaultTimeout != "" {
			cj.DefaultTimeout = sealed.DefaultTimeout
		}
		if sealed.MaxTimeout != "" {
			cj.MaxTimeout = sealed.MaxTimeout
		}
		if sealed.RetainDuration != "" {
			cj.RetainDuration = sealed.RetainDuration
		}
		if sealed.MaxRetained > 0 {
			cj.MaxRetained = sealed.MaxRetained
		}
		cj.Jobs = make(map[string]ClosedJobTemplate, len(sealed.Jobs))
		for k, v := range sealed.Jobs {
			cj.Jobs[k] = v
		}
		base.ClosedJobs = cj
		return base, ClosedJobsStatusSealed, sha
	case ClosedJobsStatusTampered:
		return base, ClosedJobsStatusTampered, sha
	default:
		// If the user is in the draft/seal workflow (closed-jobs.draft.json exists)
		// and there is no sealed snapshot (unsealed), closed-jobs execution stays
		// explicitly disabled (unseal = 解封停用) until re-sealed.
		if _, derr := os.Stat(ClosedJobsDraftPath(dir)); derr == nil && base.ClosedJobs != nil {
			cp := *base.ClosedJobs
			cp.Enabled = false
			base.ClosedJobs = &cp
		}
		return base, ClosedJobsStatusUnsealed, ""
	}
}

// ClosedJobsBannerSummary computes compact status counts for proactive TUI hints.
func (s ClosedJobsState) HasUnsealedChanges() bool {
	if s.Status == ClosedJobsStatusTampered {
		return true
	}
	if s.Status == ClosedJobsStatusUnsealed {
		return len(s.Draft.Jobs) > 0
	}
	return len(s.Diff) > 0
}
