package mcp

// Core Approval Gate engine (Phase 1 cross-platform Global MVP):
//   - Single-source 5-layer policy evaluation (hard blacklist -> sensitive path /
//     auto-exec config -> custom command rules -> per-tool override -> directory
//     whitelist + category/risk defaults + profile + memory grants).
//   - Canonical op_hash binding approval_id to exact semantic & control fields.
//   - Triple TTL checked against BOTH monotonic elapsed time and wall-clock.
//   - Opaque CSPRNG approval_id (128-bit) and nonce (256-bit); nonce is NEVER
//     returned to the MCP caller — only delivered over the local admin channel.
//   - Atomic approved_once -> consumed transition prevents concurrent double use.
//   - All Phase 1 grants live strictly in memory and reset on daemon restart.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	cfg "muse/internal/config"
)

const (
	StatePending      = "pending"
	StateApprovedOnce = "approved_once"
	StateConsumed     = "consumed"
	StateDenied       = "denied"
	StateExpired      = "expired"
	EventExecuting    = "executing"
	EventExecFailed   = "exec_failed"

	DecisionApproveOnce       = "approve_once"
	DecisionApproveGrant      = "approve_grant"
	DecisionApprovePersistent = "approve_persistent"
	DecisionDenyOnce          = "deny_once"
	DecisionDenyPersistent    = "deny_persistent"

	tuiHeartbeatTTL = 15 * time.Second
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

// ApprovalError is returned by CallTool / batch pre-flight for structured gate
// denials and approval_required responses. JSON never contains nonce.
type ApprovalError struct {
	Code       string         `json:"code"` // approval_required | approval_denied | approval_unavailable | approval_expired | approval_invalid | approval_queue_full
	ApprovalID string         `json:"approval_id,omitempty"`
	Summary    string         `json:"summary,omitempty"`
	Risk       string         `json:"risk,omitempty"`
	RuleID     string         `json:"rule_id,omitempty"`
	ExpiresAt  string         `json:"expires_at,omitempty"`
	Guidance   string         `json:"guidance,omitempty"`
	PolicyInfo map[string]any `json:"policy_summary,omitempty"`
	DeniedOps  []BatchDenial  `json:"denied_ops,omitempty"`
}

func (e *ApprovalError) Error() string {
	b, err := json.Marshal(e)
	if err != nil {
		return e.Code + ": " + e.Summary
	}
	return string(b)
}

type BatchDenial struct {
	Index  int    `json:"index"`
	Tool   string `json:"tool"`
	RuleID string `json:"rule_id"`
	Reason string `json:"reason"`
}

// PendingApproval represents an awaiting-user or approved_once request inside
// the daemon. Nonce is serialized ONLY on local admin API responses.
type PendingApproval struct {
	ID              string             `json:"id"`
	Nonce           string             `json:"nonce,omitempty"`
	State           string             `json:"state"`
	OpHash          string             `json:"op_hash"`
	Tool            string             `json:"tool"`
	Category        string             `json:"category"`
	Risk            string             `json:"risk"`
	RuleID          string             `json:"rule_id"`
	Project         string             `json:"project"`
	Summary         string             `json:"summary"`
	TargetDir       string             `json:"target_dir,omitempty"`
	CommandOrPath   string             `json:"command_or_path,omitempty"`
	Questions       ThreeQuestions     `json:"questions"`
	AgentNote       *ExecDeclaration   `json:"agent_note,omitempty"`
	Contradiction   bool               `json:"contradiction,omitempty"`
	ContradictCode  string             `json:"contradict_code,omitempty"`
	BatchItems      []string           `json:"batch_items,omitempty"`
	AllowGrant      bool               `json:"allow_grant"`
	AllowPersistent bool               `json:"allow_persistent"`
	MaxGrantTTL     time.Duration      `json:"max_grant_ttl_ns,omitempty"`
	PendingTTL      time.Duration      `json:"pending_ttl_ns,omitempty"`
	ExecTTL         time.Duration      `json:"exec_ttl_ns,omitempty"`
	GrantKey        string             `json:"grant_key,omitempty"`
	NotifySession   string             `json:"notify_session,omitempty"`
	CreatedAt       time.Time          `json:"created_at"`
	ExpiresAt       time.Time          `json:"expires_at"`
	ExecExpiresAt   time.Time          `json:"exec_expires_at,omitempty"`
	createdMono     time.Time
	execApprovedAt  time.Time
	autoExec        bool
	savedArgs       map[string]any // deep-copied raw args for auto-exec; NEVER serialized or persisted
}

// MemoryGrant is a Phase 1-3 strictly in-memory global grant (cleared on restart).
type MemoryGrant struct {
	ID         string        `json:"id"`
	Action     string        `json:"action"` // allow | deny
	Key        string        `json:"key"`
	Tool       string        `json:"tool"`
	Risk       string        `json:"risk"`
	Summary    string        `json:"summary"`
	Persistent bool          `json:"persistent,omitempty"`
	CreatedAt  time.Time     `json:"created_at"`
	ExpiresAt  time.Time     `json:"expires_at,omitempty"`
	ttl        time.Duration
	createdM   time.Time
}

func (g *MemoryGrant) isExpired(now time.Time) bool {
	if g.Persistent {
		return false
	}
	if !g.ExpiresAt.IsZero() && now.After(g.ExpiresAt) {
		return true
	}
	if g.ttl > 0 && time.Since(g.createdM) > g.ttl {
		return true
	}
	return false
}

func (p *PendingApproval) isPendingExpired(now time.Time) bool {
	if !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt) {
		return true
	}
	if p.PendingTTL > 0 && time.Since(p.createdMono) > p.PendingTTL {
		return true
	}
	return false
}

func (p *PendingApproval) isExecExpired(now time.Time) bool {
	if !p.ExecExpiresAt.IsZero() && now.After(p.ExecExpiresAt) {
		return true
	}
	if p.ExecTTL > 0 && !p.execApprovedAt.IsZero() && time.Since(p.execApprovedAt) > p.ExecTTL {
		return true
	}
	return false
}

type DecideRequest struct {
	ID                string `json:"id"`
	Nonce             string `json:"nonce"`
	Decision          string `json:"decision"`
	TTL               string `json:"ttl,omitempty"`
	ConfirmPersistent bool   `json:"confirm_persistent,omitempty"`
	WhitelistAdd      bool   `json:"whitelist_add,omitempty"`
}

type DecideResult struct {
	OK            bool   `json:"ok"`
	Code          string `json:"code"` // decided | already_decided | expired | invalid
	Decision      string `json:"decision,omitempty"`
	Tool          string `json:"tool,omitempty"`
	Risk          string `json:"risk,omitempty"`
	Summary       string `json:"summary,omitempty"`
	GrantID       string `json:"grant_id,omitempty"`
	ExpiresInMin  int    `json:"expires_in_min,omitempty"`
	Persistent    bool   `json:"persistent,omitempty"`
	ExecExpiresAt string `json:"exec_expires_at,omitempty"`
	AutoExecuted  bool   `json:"auto_executed,omitempty"`
	JobID         string `json:"job_id,omitempty"`
	ExecError     string `json:"exec_error,omitempty"`
	Message       string `json:"message,omitempty"`
}

type EvalOutcome struct {
	Mode            string // allow | ask | deny
	Category        string
	Risk            string
	RuleID          string
	Project         string
	Summary         string
	CommandOrPath   string
	TargetDir       string
	Questions       ThreeQuestions
	AgentNote       *ExecDeclaration
	Contradiction   bool
	ContradictCode  string
	AllowGrant      bool
	AllowPersistent bool
	PendingTTL      time.Duration
	ExecTTL         time.Duration
	MaxGrantTTL     time.Duration
	GrantKey        string
	NotifySession   string
	Guidance          string
	PolicyInfo        map[string]any
	resolvedClosedJob *ResolvedClosedJob
}

type approvalNotifyEvent struct {
	project       string
	notifySession string
	text          string
}

type ApprovalGate struct {
	mu                sync.Mutex
	initialized       bool
	policy            ApprovalPolicy
	pendingPolicy     *ApprovalPolicy
	policyStatus      string // ok | hash_mismatch | corrupt
	policyHash        string
	baselineHash      string
	policyDiff          []PolicyDiffItem
	policyIssues        []PolicyIssue
	closedJobsStatus    string // unsealed | sealed | tampered
	closedJobsSealedSHA string
	locked              bool
	pauseUntil        time.Time
	pauseMono         time.Time
	pauseDur          time.Duration
	pending           map[string]*PendingApproval
	grants            map[string]*MemoryGrant
	lastTUIHeartbeat  time.Time
	tuiOnlineOverride *bool
	notifyFn          func(projectRoot, sessionTarget, text string) error
}

func NewApprovalGate() *ApprovalGate {
	return &ApprovalGate{
		policy:       DefaultApprovalPolicy(nil, ""),
		policyStatus: "ok",
		pending:      map[string]*PendingApproval{},
		grants:       map[string]*MemoryGrant{},
	}
}

var DefaultApprovalGate = NewApprovalGate()

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func (g *ApprovalGate) InitFromDisk() {
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	loaded := LoadPolicyWithIntegrity(dir, projects, current)
	g.mu.Lock()
	g.policy = loaded.Policy
	g.pendingPolicy = loaded.PendingPolicy
	g.policyStatus = loaded.Status
	g.policyHash = loaded.SHA256
	g.baselineHash = loaded.BaselineHash
	g.policyDiff = loaded.Diff
	g.policyIssues = loaded.Issues
	g.initialized = true
	effective, cjStatus, cjSHA := OverlaySealedClosedJobs(dir, loaded.Policy)
	g.policy = effective
	g.closedJobsStatus = cjStatus
	g.closedJobsSealedSHA = cjSHA
	// Sync closed-jobs retention & concurrency settings to DefaultJobManager.
	syncJobRetentionFromPolicy(g.policy)
	maxConc := 0
	if g.policy.ClosedJobs != nil {
		maxConc = g.policy.ClosedJobs.MaxConcurrentJobs
	}
	// Restart always clears pending/approved_once/grants (fail-closed).
	g.pending = map[string]*PendingApproval{}
	g.grants = map[string]*MemoryGrant{}
	g.mu.Unlock()
	DefaultJobManager.SetMaxConcurrent(maxConc)
}

func (g *ApprovalGate) ensureInitLocked() {
	if g.initialized {
		return
	}
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	loaded := LoadPolicyWithIntegrity(dir, projects, current)
	g.policy = loaded.Policy
	g.pendingPolicy = loaded.PendingPolicy
	g.policyStatus = loaded.Status
	g.policyHash = loaded.SHA256
	g.baselineHash = loaded.BaselineHash
	g.policyDiff = loaded.Diff
	g.policyIssues = loaded.Issues
	g.initialized = true
}

func (g *ApprovalGate) SetPolicyForTest(p ApprovalPolicy) {
	g.mu.Lock()
	g.policy = p
	g.policyStatus = "ok"
	g.pendingPolicy = nil
	g.policyDiff = nil
	g.locked = false
	g.pauseUntil = time.Time{}
	g.pauseDur = 0
	g.pending = map[string]*PendingApproval{}
	g.grants = map[string]*MemoryGrant{}
	g.initialized = true
	g.mu.Unlock()
}

func (g *ApprovalGate) SetTUIOnlineForTest(online bool) {
	g.mu.Lock()
	v := online
	g.tuiOnlineOverride = &v
	g.mu.Unlock()
}

func (g *ApprovalGate) ClearTUIOnlineOverride() {
	g.mu.Lock()
	g.tuiOnlineOverride = nil
	g.mu.Unlock()
}

func (g *ApprovalGate) TouchTUIHeartbeat() {
	g.mu.Lock()
	g.lastTUIHeartbeat = time.Now()
	g.mu.Unlock()
}

func (g *ApprovalGate) isTUIOnlineLocked(now time.Time) bool {
	if g.tuiOnlineOverride != nil {
		return *g.tuiOnlineOverride
	}
	return !g.lastTUIHeartbeat.IsZero() && now.Sub(g.lastTUIHeartbeat) <= tuiHeartbeatTTL
}

func (g *ApprovalGate) isPausedLocked(now time.Time) bool {
	if g.pauseUntil.IsZero() {
		return false
	}
	if now.After(g.pauseUntil) || (g.pauseDur > 0 && time.Since(g.pauseMono) > g.pauseDur) {
		g.pauseUntil = time.Time{}
		g.pauseDur = 0
		return false
	}
	return true
}

func (g *ApprovalGate) SetNotifyForTest(fn func(projectRoot, sessionTarget, text string) error) {
	g.mu.Lock()
	g.notifyFn = fn
	g.mu.Unlock()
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

func (g *ApprovalGate) dispatchNotify(events []approvalNotifyEvent) {
	if len(events) == 0 {
		return
	}
	g.mu.Lock()
	fn := g.notifyFn
	g.mu.Unlock()
	if fn == nil {
		fn = DefaultJobManager.defaultNotify
	}
	for _, ev := range events {
		ev := ev
		go func() {
			_ = fn(ev.project, ev.notifySession, ev.text)
		}()
	}
}

func (g *ApprovalGate) pruneLocked(now time.Time) []approvalNotifyEvent {
	var events []approvalNotifyEvent
	for id, p := range g.pending {
		switch p.State {
		case StatePending:
			if p.isPendingExpired(now) {
				p.State = StateExpired
				delete(g.pending, id)
				RecordApprovalAudit(ApprovalAuditRecord{Event: "expired", Tool: p.Tool, ApprovalID: id, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project})
				events = append(events, approvalNotifyEvent{
					project:       p.Project,
					notifySession: p.NotifySession,
					text:          formatApprovalEvent(p, StateExpired, "expired", "", ""),
				})
			}
		case StateApprovedOnce:
			if p.isExecExpired(now) {
				p.State = StateExpired
				RecordApprovalAudit(ApprovalAuditRecord{Event: "expired", Tool: p.Tool, ApprovalID: id, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Reason: "exec_window_expired"})
				events = append(events, approvalNotifyEvent{
					project:       p.Project,
					notifySession: p.NotifySession,
					text:          formatApprovalEvent(p, StateExpired, "exec_window_expired", "", ""),
				})
			}
		case StateConsumed, StateDenied, StateExpired:
			if now.Sub(p.CreatedAt) > 2*time.Hour {
				delete(g.pending, id)
			}
		}
	}
	for id, gr := range g.grants {
		if gr.isExpired(now) {
			delete(g.grants, id)
		}
	}
	return events
}

func syncJobRetentionFromPolicy(p ApprovalPolicy) {
	if p.ClosedJobs == nil {
		DefaultJobManager.SetRetention(0, 0)
		return
	}
	var dur time.Duration
	if d, err := time.ParseDuration(strings.TrimSpace(p.ClosedJobs.RetainDuration)); err == nil && d > 0 {
		dur = d
	}
	DefaultJobManager.SetRetention(dur, p.ClosedJobs.MaxRetained)
}

// ActivePolicyHash returns the normalized SHA-256 hash of the active policy.
func (g *ApprovalGate) ActivePolicyHash() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()
	return g.policyHash
}

// ActiveClosedJobsPolicy returns a snapshot of the active closed_jobs policy.
func (g *ApprovalGate) ActiveClosedJobsPolicy() ApprovalPolicy {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()
	return g.policy
}

// ActiveClosedJobsPolicyWithSeal returns the active policy alongside the
// closed-jobs seal status (unsealed|sealed|tampered) and canonical SHA-256.
func (g *ApprovalGate) ActiveClosedJobsPolicyWithSeal() (ApprovalPolicy, string, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()
	return g.policy, g.closedJobsStatus, g.closedJobsSealedSHA
}

// BasePolicySnapshot returns the raw approval-policy.json policy without the
// sealed closed-jobs overlay (used for legacy import).
func (g *ApprovalGate) BasePolicySnapshot() ApprovalPolicy {
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	return LoadPolicyWithIntegrity(dir, projects, current).Policy
}

// ReloadSealedClosedJobs re-reads closed-jobs.locked.json/.sha256 and applies
// it on top of approval-policy.json without disturbing panic_lock or grants.
func (g *ApprovalGate) ReloadSealedClosedJobs() {
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	loaded := LoadPolicyWithIntegrity(dir, projects, current)
	effective, cjStatus, cjSHA := OverlaySealedClosedJobs(dir, loaded.Policy)
	g.mu.Lock()
	g.policy = effective
	g.closedJobsStatus = cjStatus
	g.closedJobsSealedSHA = cjSHA
	syncJobRetentionFromPolicy(g.policy)
	maxConc := 0
	if g.policy.ClosedJobs != nil {
		maxConc = g.policy.ClosedJobs.MaxConcurrentJobs
	}
	g.mu.Unlock()
	DefaultJobManager.SetMaxConcurrent(maxConc)
}

// lookPathHC checks whether the Herdr `hc` executable is on PATH.
// Package-level var so tests can override it deterministically.
var lookPathHC = func() (string, error) {
	return exec.LookPath("hc")
}

// IsToolExposed reports whether tool is exposed in tools/list and callable.
func (g *ApprovalGate) IsToolExposed(name string) bool {
	if !isKnownMCPTool(name) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()
	if g.policy.ClosedJobs.DenyRawExecEffective() && (name == "muse.exec" || name == "muse.job_start") {
		return false
	}
	ov, hasOv := g.policy.Tools[name]
	if hasOv && ov.Exposure == ExposureHidden {
		return false
	}
	switch name {
	case "herdr.hc":
		// Explicit exposure="exposed" overrides PATH gating; unset auto-gates on hc availability.
		if !hasOv || ov.Exposure != ExposureExposed {
			if _, err := lookPathHC(); err != nil {
				return false
			}
		}
	case "muse.job_templates", "muse.job_run":
		if !g.policy.ClosedJobs.IsEnabled() && g.closedJobsStatus != ClosedJobsStatusSealed {
			return false
		}
	}
	return true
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

func (g *ApprovalGate) lookupDirectoryPermsLocked(targetPath string) (DirectoryPerms, bool) {
	if targetPath == "" {
		return g.policy.UnlistedDirectoryDefaults, false
	}
	canon, err := cfg.CanonicalizePath(targetPath)
	if err != nil {
		return DirectoryPerms{Read: ModeAsk, Write: ModeDeny, ExecCwd: ModeDeny}, false
	}
	bestLen := -1
	best := g.policy.UnlistedDirectoryDefaults
	found := false
	for _, d := range g.policy.Directories {
		dCanon, derr := cfg.CanonicalizePath(d.Path)
		if derr != nil {
			dCanon = filepath.Clean(d.Path)
		}
		if cfg.IsWithinRoot(dCanon, canon) {
			if len(dCanon) > bestLen {
				bestLen = len(dCanon)
				best = DirectoryPerms{Read: d.Read, Write: d.Write, ExecCwd: d.ExecCwd}
				found = true
			}
		}
	}
	return best, found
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

func (g *ApprovalGate) evaluateLocked(tool, root string, args map[string]any) EvalOutcome {
	g.ensureInitLocked()
	now := time.Now()
	p := g.policy

	pendingTTL := parseDurOr(p.Defaults.PendingTTL, 10*time.Minute)
	execTTL := parseDurOr(p.Defaults.ExecTTL, 5*time.Minute)
	maxGrantTTL := 4 * time.Hour
	allowGrant := true
	allowPersistent := false

	if ov, ok := p.Tools[tool]; ok {
		pendingTTL = parseDurOr(ov.PendingTTL, pendingTTL)
		execTTL = parseDurOr(ov.ExecTTL, execTTL)
		if ov.MaxGrantTTL != "" {
			maxGrantTTL = parseDurOr(ov.MaxGrantTTL, maxGrantTTL)
		}
		if ov.AllowGrant != nil {
			allowGrant = *ov.AllowGrant
		}
		if ov.AllowPersistent != nil {
			allowPersistent = *ov.AllowPersistent
		}
	}

	out := EvalOutcome{
		Mode:            ModeAsk,
		Category:        toolCategory(tool),
		Risk:            RiskNormal,
		RuleID:          "default.ask",
		Project:         root,
		Questions:       ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"},
		AllowGrant:      allowGrant,
		AllowPersistent: allowPersistent,
		PendingTTL:      pendingTTL,
		ExecTTL:         execTTL,
		MaxGrantTTL:     maxGrantTTL,
		GrantKey:        tool,
	}

	// Policy corrupt -> hard fail-closed (allow only safe read-only job list/status/read).
	corruptLocked := g.policyStatus == "corrupt" || g.policyStatus == "hash_mismatch" || g.locked

	switch tool {
	case "muse.read", "muse.write", "muse.edit":
		rawPath := strArg(args, "path")
		isWrite := tool == "muse.write" || tool == "muse.edit"
		full := rawPath
		if !filepath.IsAbs(full) && root != "" {
			full = filepath.Join(root, rawPath)
		}
		resolved := full
		if r, err := ResolveInRoot(root, rawPath); err != nil {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "path.escapes_root"
			out.Summary = err.Error()
			out.AllowGrant = false
			out.AllowPersistent = false
			return out
		} else {
			resolved = r
		}
		out.CommandOrPath = rawPath
		out.TargetDir = filepath.Dir(resolved)

		// Layer 1: Hard blacklist (tokens, control files, audit logs, approval policy).
		if cfg.IsHardBlockedControlOrTokenPath(rawPath) || cfg.IsHardBlockedControlOrTokenPath(resolved) {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "hard_blacklist.control_or_token"
			out.Summary = "access denied: protected control/token file: " + filepath.Base(rawPath)
			out.AllowGrant = false
			out.AllowPersistent = false
			if cfg.IsPolicyControlPath(rawPath) || cfg.IsPolicyControlPath(resolved) {
				out.Guidance = "To prevent AI from loosening its own permissions, Muse cannot modify or read raw approval policy files. Press F3 or run `/approvals` locally (or `muse approvals allow-dir <path>`)."
				out.PolicyInfo = SanitizedPolicySummary(p, g.policyStatus)
			} else {
				out.Guidance = "Tokens, cookies, and audit logs are strictly protected and cannot be accessed via MCP."
			}
			return out
		}
		// Layer 2a: Sensitive path blacklist.
		if cfg.IsSensitivePath(rawPath) || cfg.IsSensitivePath(resolved) {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "blacklist.sensitive_path"
			out.Summary = "access denied: sensitive path: " + rawPath
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Guidance = "Sensitive credential/secret files are blocked by policy."
			return out
		}
		// Unix hardlink guard on existing sensitive/control files.
		if nlink, err := cfg.CheckHardlinkCount(resolved); err == nil && nlink > 1 && isWrite {
			out.Mode = ModeAsk
			out.Risk = RiskHighRisk
			out.RuleID = "unix.hardlink_write"
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Summary = "write to hardlinked file (" + rawPath + ")"
			return out
		}
		// Layer 2b: Auto-exec config / hook files default to write=ask (single-use).
		if isWrite && (cfg.IsAutoExecConfigPath(rawPath) || cfg.IsAutoExecConfigPath(resolved)) {
			out.Mode = p.AutoExecConfigWriteMode
			if out.Mode == "" {
				out.Mode = ModeAsk
			}
			out.Risk = RiskHighRisk
			out.RuleID = "auto_exec_config.write"
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Questions.Reversibility = "partially_reversible"
			out.Summary = "modify auto-exec/hook config: " + rawPath
			if ov, ok := p.Tools[tool]; ok && ov.Mode == ModeDeny {
				out.Mode = ModeDeny
			}
			if corruptLocked && out.Mode == ModeAllow {
				out.Mode = ModeAsk
			}
			return out
		}
		// Layer 4 + 5: Per-tool override + Directory whitelist + category mode.
		perms, _ := g.lookupDirectoryPermsLocked(resolved)
		if isWrite {
			out.Mode = stricterMode(p.Categories.Write, perms.Write)
			out.Risk = RiskRoutineChange
			out.RuleID = "directory.write"
			out.Questions.Reversibility = "partially_reversible"
			out.Summary = tool + " " + rawPath
		} else {
			out.Mode = stricterMode(p.Categories.Read, perms.Read)
			out.Risk = RiskSafe
			out.RuleID = "directory.read"
			out.Summary = "read " + rawPath
		}
		if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
			if isWrite {
				out.Mode = stricterMode(out.Mode, ov.Mode)
			} else {
				out.Mode = stricterMode(perms.Read, ov.Mode)
			}
		}
		if p.Profile == ProfileCautious && isWrite && out.Mode == ModeAllow {
			out.Mode = ModeAsk
			out.RuleID = "profile.cautious"
		}
		if p.ClosedJobs.RequireApprovalForWritesEffective() && isWrite && out.Mode == ModeAllow {
			out.Mode = ModeAsk
			out.RuleID = "closed_jobs.write_requires_approval"
		}
		if p.ClosedJobs.DisableGrantsEffective() {
			out.AllowGrant = false
			out.AllowPersistent = false
		}

	case "muse.job":
		act := jobAction(args)
		switch act {
		case "list", "status", "read":
			out.Category = "job_read"
			out.Mode = p.Categories.JobRead
			out.Risk = RiskSafe
			out.RuleID = "category.job_read"
			out.Summary = "muse.job " + act
			if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
				out.Mode = stricterMode(out.Mode, ov.Mode)
			}
		case "kill":
			out.Category = "job"
			out.Mode = p.Categories.Job
			out.Risk = RiskHighRisk
			out.RuleID = "category.job_kill"
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Questions.Reversibility = "irreversible"
			out.CommandOrPath = strArg(args, "job_id")
			out.Summary = "kill background job " + out.CommandOrPath
			if p.ClosedJobs.RequireApprovalForWritesEffective() && out.Mode == ModeAllow {
				out.Mode = ModeAsk
			}
			if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
				out.Mode = stricterMode(out.Mode, ov.Mode)
			}
		default:
			out.Category = "unknown"
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "job.invalid_action"
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Summary = fmt.Sprintf("invalid muse.job action %q (expected list|status|read|kill)", act)
		}

	case "muse.job_templates":
		if p.ClosedJobs.IsEnabled() && !p.ClosedJobs.AllowReadOnlyEffective() {
			out.Mode = ModeAsk
		} else {
			out.Mode = ModeAllow
		}
		out.Risk = RiskSafe
		out.RuleID = "closed_jobs.templates"
		out.Summary = "list closed job templates"
		if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
			out.Mode = stricterMode(out.Mode, ov.Mode)
		}

	case "muse.job_draft":
		act := draftAction(args)
		switch act {
		case "get":
			out.Category = "job_read"
			out.Mode = ModeAllow
			out.Risk = RiskSafe
			out.RuleID = "closed_jobs.draft_get"
			out.Summary = "read closed jobs draft"
			if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
				out.Mode = stricterMode(out.Mode, ov.Mode)
			}
		case "set":
			out.Category = "job"
			out.Mode = ModeAllow
			out.Risk = RiskNormal
			out.RuleID = "closed_jobs.draft_set"
			out.Summary = "update closed jobs draft (requires human seal in /jobs to execute)"
			if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
				out.Mode = stricterMode(out.Mode, ov.Mode)
			}
		default:
			out.Category = "unknown"
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "job_draft.invalid_action"
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Summary = fmt.Sprintf("invalid muse.job_draft action %q (expected get|set)", act)
		}

	case "muse.job_run":
		if corruptLocked || g.closedJobsStatus == ClosedJobsStatusTampered {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "gate.locked_exec_deny"
			if g.closedJobsStatus == ClosedJobsStatusTampered {
				out.Summary = "closed job denied: sealed snapshot hash mismatch (tampered)"
			} else {
				out.Summary = "closed job denied while approval policy is panic-locked/tampered"
			}
			out.AllowGrant = false
			out.AllowPersistent = false
			return out
		}
		rawParams, _ := args["params"].(map[string]any)
		resolved, rerr := ResolveClosedJob(p, root, strArg(args, "name"), rawParams)
		if rerr != nil {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "closed_jobs.invalid_request"
			out.Summary = rerr.Error()
			out.AllowGrant = false
			out.AllowPersistent = false
			return out
		}
		out.Mode = resolved.Approval
		out.resolvedClosedJob = &resolved
		out.TargetDir = resolved.Cwd
		out.CommandOrPath = strings.Join(resolved.Argv, " ")
		out.Summary = "closed job " + resolved.Name
		out.GrantKey = "closed_job:" + resolved.Name
		out.AllowGrant = resolved.AllowGrant
		out.AllowPersistent = false
		if resolved.Template.Effect == ClosedJobEffectMutating {
			out.Risk = RiskRoutineChange
			out.RuleID = "closed_jobs.mutating"
			out.Questions.Reversibility = "partially_reversible"
			if p.ClosedJobs.RequireApprovalForWritesEffective() && out.Mode == ModeAllow {
				out.Mode = ModeAsk
			}
		} else {
			out.Risk = RiskNormal
			out.RuleID = "closed_jobs.read_only"
		}
		if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
			out.Mode = stricterMode(out.Mode, ov.Mode)
		}

	case "herdr.hc":
		argv, _ := strSliceArg(args, "args")
		stdin := strArg(args, "stdin")
		out.CommandOrPath = "hc " + strings.Join(argv, " ")
		if hasHerdrAttach(argv) {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "herdr.attach_forbidden"
			out.Summary = "interactive hc attach is forbidden"
			out.AllowGrant = false
			out.AllowPersistent = false
			return out
		}
		if isHerdrReadOnly(argv, stdin) {
			out.Mode = p.Categories.Herdr.ReadOnly
			out.Risk = RiskSafe
			out.RuleID = "herdr.readonly_allowlist"
			out.Summary = "hc read-only: " + strings.Join(argv, " ")
		} else {
			out.Mode = p.Categories.Herdr.Default
			if p.ClosedJobs.IsEnabled() {
				out.Mode = stricterMode(out.Mode, p.ClosedJobs.HerdrControlModeEffective())
			}
			out.Risk = RiskHighRisk
			out.RuleID = "herdr.control"
			out.AllowGrant = false
			out.AllowPersistent = false
			out.Questions.Reversibility = "partially_reversible"
			out.Summary = "hc command: " + strings.Join(argv, " ")
		}
		if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
			out.Mode = stricterMode(out.Mode, ov.Mode)
		}

	case "muse.exec", "muse.job_start":
		if p.ClosedJobs.DenyRawExecEffective() {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "closed_jobs.raw_exec_denied"
			out.Summary = "raw exec/job_start is denied in closed jobs mode; use muse.job_templates / muse.job_run"
			out.AllowGrant = false
			out.AllowPersistent = false
			return out
		}
		if corruptLocked {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "gate.locked_exec_deny"
			out.Summary = "exec/job_start denied while approval policy is locked/tampered"
			out.AllowGrant = false
			out.AllowPersistent = false
			return out
		}
		spec, specErr := parseExecSpec(root, args, 60*time.Second)
		if specErr != nil {
			out.Mode = ModeDeny
			out.Risk = RiskHighRisk
			out.RuleID = "exec.invalid_spec"
			out.Summary = specErr.Error()
			return out
		}
		rawCmd := spec.Command
		if len(spec.Argv) > 0 {
			rawCmd = strings.Join(spec.Argv, " ")
		}
		out.CommandOrPath = rawCmd
		out.TargetDir = spec.Dir
		if decl, derr := ValidateExecDeclaration(args); derr == nil {
			out.AgentNote = &decl
		}
		cls := ClassifyExec(spec, &p)
		out.Risk = cls.Risk
		out.RuleID = cls.RuleID
		out.Questions = cls.Questions
		out.GrantKey = tool + ":" + cls.Risk
		out.Summary = rawCmd
		if len([]rune(out.Summary)) > 120 {
			out.Summary = string([]rune(out.Summary)[:120]) + "…"
		}
		if out.AgentNote != nil {
			if contra, code := DetectDeclarationContradiction(*out.AgentNote, cls); contra {
				out.Contradiction = true
				out.ContradictCode = code
			}
		}

		// Risk floors override AllowGrant / AllowPersistent on high_risk and destructive.
		if cls.Risk == RiskHighRisk || cls.Risk == RiskDestructive {
			out.AllowGrant = false
			out.AllowPersistent = false
		} else {
			out.AllowGrant = allowGrant && cls.AllowGrant
		}

		// Layer 3: User command rules (deny > ask > allow).
		matchedRule := ""
		for _, cr := range p.CommandRules {
			hit := false
			switch cr.Match {
			case "prefix":
				hit = strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawCmd)), strings.ToLower(strings.TrimSpace(cr.Pattern)))
			case "regex":
				// ValidatePolicy already confirmed compilation.
				if matched, _ := matchRegexSafe(cr.Pattern, rawCmd); matched {
					hit = true
				}
			}
			if hit {
				if matchedRule == "" {
					matchedRule = cr.Action
				} else {
					matchedRule = stricterMode(matchedRule, cr.Action)
				}
			}
		}

		// Directory exec_cwd permission.
		perms, _ := g.lookupDirectoryPermsLocked(spec.Dir)
		var riskMode string
		switch cls.Risk {
		case RiskSafe:
			riskMode = p.Categories.Exec.Safe
		case RiskNormal:
			riskMode = p.Categories.Exec.Normal
		case RiskRoutineChange:
			riskMode = p.Categories.Exec.RoutineChange
		case RiskHighRisk:
			riskMode = p.Categories.Exec.HighRisk
		case RiskDestructive:
			riskMode = p.Categories.Exec.Destructive
		default:
			riskMode = ModeAsk
		}

		mode := stricterMode(perms.ExecCwd, riskMode)
		if matchedRule != "" {
			if matchedRule == ModeDeny {
				mode = ModeDeny
				out.RuleID = "command_rule.deny"
			} else if matchedRule == ModeAsk {
				mode = stricterMode(mode, ModeAsk)
				out.RuleID = "command_rule.ask"
			} else if matchedRule == ModeAllow && cls.Risk != RiskHighRisk && cls.Risk != RiskDestructive && perms.ExecCwd != ModeDeny {
				mode = ModeAllow
				out.RuleID = "command_rule.allow"
			}
		}
		if ov, ok := p.Tools[tool]; ok && ov.Mode != "" {
			mode = stricterMode(mode, ov.Mode)
		}
		if p.Profile == ProfileCautious && (cls.Risk == RiskNormal || cls.Risk == RiskRoutineChange) && mode == ModeAllow {
			mode = ModeAsk
			out.RuleID = "profile.cautious"
		}
		out.Mode = mode
	}

	// Emergency lock or tamper/corrupt forces all non-deny decisions (including muse.read) to ask.
	if corruptLocked && out.Mode == ModeAllow {
		out.Mode = ModeAsk
		out.RuleID = "gate.locked"
	}

	// Smooth pause (time-boxed auto-resume): downgrades ask -> allow ONLY for non-hard-denied,
	// non-destructive, non-high-risk, non-auto-exec-config calls.
	if g.isPausedLocked(now) && out.Mode == ModeAsk && !corruptLocked &&
		!p.ClosedJobs.DisablePauseEffective() &&
		out.Risk != RiskHighRisk && out.Risk != RiskDestructive &&
		out.RuleID != "auto_exec_config.write" && out.RuleID != "herdr.control" {
		out.Mode = ModeAllow
		out.RuleID = "gate.paused"
	}

	// Check active in-memory grants (never override deny/corrupt/lock/high-risk/destructive).
	if out.Mode == ModeAsk && !corruptLocked {
		for _, gr := range g.grants {
			if gr.isExpired(now) {
				continue
			}
			if gr.Key == out.GrantKey || gr.Key == tool {
				if gr.Action == ModeDeny {
					out.Mode = ModeDeny
					out.RuleID = "grant.deny"
					out.Guidance = "Denied by active session deny rule. Manage via `/approvals`."
					return out
				}
				if gr.Action == ModeAllow && out.AllowGrant && !p.ClosedJobs.DisableGrantsEffective() {
					out.Mode = ModeAllow
					out.RuleID = "grant.allow"
					return out
				}
			}
		}
	}
	return out
}

// EvaluateAndGate checks tool exposure, 4-field declarations, approval_id
// consumption, policy rules, pending queue cap, and TUI online status.
// Never returns nonce in errors.
func (g *ApprovalGate) EvaluateAndGate(tool, root string, args map[string]any) error {
	if !g.IsToolExposed(tool) {
		return fmt.Errorf("unknown tool: %s", tool)
	}
	if tool == "muse.exec" || tool == "muse.job_start" {
		if _, err := ValidateExecDeclaration(args); err != nil {
			return err
		}
	}

	opHash, err := ComputeOpHash(tool, root, args)
	if err != nil {
		return err
	}

	g.mu.Lock()
	now := time.Now()
	expiredEvents := g.pruneLocked(now)

	if aid := strings.TrimSpace(strArg(args, "approval_id")); aid != "" {
		err := g.consumeApprovalLocked(aid, opHash, now)
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return err
	}

	out := g.evaluateLocked(tool, root, args)
	out.NotifySession = strings.TrimSpace(strArg(args, "notify_session"))
	switch out.Mode {
	case ModeAllow:
		if g.policy.Defaults.AuditAllow {
			RecordApprovalAudit(ApprovalAuditRecord{
				Event: "allow", Tool: tool, Risk: out.Risk, RuleID: out.RuleID, Project: root, Summary: out.Summary,
			})
		}
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return nil

	case ModeDeny:
		RecordApprovalAudit(ApprovalAuditRecord{
			Event: "deny", Tool: tool, Risk: out.Risk, RuleID: out.RuleID, Project: root, Summary: out.Summary, Reason: out.Guidance,
		})
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return &ApprovalError{
			Code:       "approval_denied",
			Summary:    out.Summary,
			Risk:       out.Risk,
			RuleID:     out.RuleID,
			Guidance:   out.Guidance,
			PolicyInfo: out.PolicyInfo,
		}

	default:
		err := g.createPendingLocked(tool, root, opHash, out, nil, args, now)
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return err
	}
}

// EvaluateAndGateClosedJob gates muse.job_run and returns the already-resolved
// closed job spec so CallTool avoids a second ResolveClosedJob call (TOCTOU fix).
func (g *ApprovalGate) EvaluateAndGateClosedJob(root string, args map[string]any) (*ResolvedClosedJob, ApprovalPolicy, string, error) {
	const tool = "muse.job_run"
	if !g.IsToolExposed(tool) {
		return nil, ApprovalPolicy{}, "", fmt.Errorf("unknown tool: %s", tool)
	}
	opHash, err := ComputeOpHash(tool, root, args)
	if err != nil {
		return nil, ApprovalPolicy{}, "", err
	}

	g.mu.Lock()
	now := time.Now()
	expiredEvents := g.pruneLocked(now)

	if aid := strings.TrimSpace(strArg(args, "approval_id")); aid != "" {
		err := g.consumeApprovalLocked(aid, opHash, now)
		pol := g.policy
		polHash := g.policyHash
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		if err != nil {
			return nil, ApprovalPolicy{}, "", err
		}
		rawParams, _ := args["params"].(map[string]any)
		resolved, rerr := ResolveClosedJob(pol, root, strArg(args, "name"), rawParams)
		if rerr != nil {
			return nil, ApprovalPolicy{}, "", rerr
		}
		return &resolved, pol, polHash, nil
	}

	out := g.evaluateLocked(tool, root, args)
	out.NotifySession = strings.TrimSpace(strArg(args, "notify_session"))
	pol := g.policy
	polHash := g.policyHash
	switch out.Mode {
	case ModeAllow:
		if g.policy.Defaults.AuditAllow {
			RecordApprovalAudit(ApprovalAuditRecord{
				Event: "allow", Tool: tool, Risk: out.Risk, RuleID: out.RuleID, Project: root, Summary: out.Summary,
			})
		}
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return out.resolvedClosedJob, pol, polHash, nil

	case ModeDeny:
		RecordApprovalAudit(ApprovalAuditRecord{
			Event: "deny", Tool: tool, Risk: out.Risk, RuleID: out.RuleID, Project: root, Summary: out.Summary, Reason: out.Guidance,
		})
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return nil, ApprovalPolicy{}, "", &ApprovalError{
			Code:       "approval_denied",
			Summary:    out.Summary,
			Risk:       out.Risk,
			RuleID:     out.RuleID,
			Guidance:   out.Guidance,
			PolicyInfo: out.PolicyInfo,
		}

	default:
		err := g.createPendingLocked(tool, root, opHash, out, nil, args, now)
		g.mu.Unlock()
		g.dispatchNotify(expiredEvents)
		return nil, ApprovalPolicy{}, "", err
	}
}

func (g *ApprovalGate) consumeApprovalLocked(id, opHash string, now time.Time) error {
	p, ok := g.pending[id]
	if !ok {
		return &ApprovalError{
			Code:    "approval_invalid",
			Summary: "approval_id not found or already expired; please request approval again",
		}
	}
	switch p.State {
	case StateConsumed:
		return &ApprovalError{Code: "approval_invalid", Summary: "approval_id was already consumed; please request approval again"}
	case StateDenied:
		return &ApprovalError{Code: "approval_denied", Summary: "this request was denied by the user"}
	case StateExpired:
		return &ApprovalError{Code: "approval_expired", Summary: "approval expired before execution; please request confirmation again"}
	case StatePending:
		return &ApprovalError{Code: "approval_invalid", Summary: "approval is still waiting for user decision"}
	case StateApprovedOnce:
		if p.isExecExpired(now) {
			p.State = StateExpired
			RecordApprovalAudit(ApprovalAuditRecord{Event: "expired", Tool: p.Tool, ApprovalID: p.ID, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Reason: "exec_window_expired"})
			return &ApprovalError{
				Code:    "approval_expired",
				Summary: "More than the allowed execution window elapsed before re-calling; approval automatically expired. Please request confirmation again.",
			}
		}
		if subtle.ConstantTimeCompare([]byte(p.OpHash), []byte(opHash)) != 1 {
			return &ApprovalError{
				Code:    "approval_invalid",
				Summary: "approval_id parameters do not match the approved operation (op_hash mismatch); please request approval again",
			}
		}
		p.State = StateConsumed
		RecordApprovalAudit(ApprovalAuditRecord{Event: "consumed", Tool: p.Tool, ApprovalID: p.ID, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Summary: p.Summary})
		return nil
	default:
		return &ApprovalError{Code: "approval_invalid", Summary: "invalid approval state"}
	}
}

func (g *ApprovalGate) createPendingLocked(tool, root, opHash string, out EvalOutcome, batchItems []string, rawArgs map[string]any, now time.Time) error {
	pendingCount := 0
	for _, p := range g.pending {
		if p.State == StatePending {
			pendingCount++
		}
	}
	limit := g.policy.Defaults.PendingLimit
	if limit <= 0 {
		limit = 20
	}
	if pendingCount >= limit {
		return &ApprovalError{
			Code:    "approval_queue_full",
			Summary: fmt.Sprintf("too many pending local approvals (%d/%d); resolve existing prompts in TUI (F3) first", pendingCount, limit),
		}
	}
	if !g.isTUIOnlineLocked(now) {
		return &ApprovalError{
			Code:     "approval_unavailable",
			Summary:  "no local TUI is currently connected to approve this action",
			Risk:     out.Risk,
			RuleID:   out.RuleID,
			Guidance: "Open the local Muse TUI or run `muse approvals status` to review and adjust policy.",
		}
	}
	autoExec := isAutoExecTool(tool) && rawArgs != nil
	var savedArgs map[string]any
	guidance := "Waiting for local user approval in TUI (F3). Once approved, re-call with identical parameters plus approval_id."
	if autoExec {
		savedArgs = deepCopyArgs(rawArgs)
		guidance = "Waiting for local user approval in TUI (F3). Once approved, muse will automatically start it as a background job and send [MUSE-APPROVAL-EVENT] with job_id (followed by [MUSE-JOB-EVENT] on completion). Do NOT re-call with approval_id."
	}
	id := "apr-" + randomHex(16)
	nonce := randomHex(32)
	exp := now.Add(out.PendingTTL)
	p := &PendingApproval{
		ID:              id,
		Nonce:           nonce,
		State:           StatePending,
		OpHash:          opHash,
		Tool:            tool,
		Category:        out.Category,
		Risk:            out.Risk,
		RuleID:          out.RuleID,
		Project:         root,
		Summary:         out.Summary,
		TargetDir:       out.TargetDir,
		CommandOrPath:   out.CommandOrPath,
		Questions:       out.Questions,
		AgentNote:       out.AgentNote,
		Contradiction:   out.Contradiction,
		ContradictCode:  out.ContradictCode,
		BatchItems:      batchItems,
		AllowGrant:      out.AllowGrant,
		AllowPersistent: out.AllowPersistent,
		MaxGrantTTL:     out.MaxGrantTTL,
		PendingTTL:      out.PendingTTL,
		ExecTTL:         out.ExecTTL,
		GrantKey:        out.GrantKey,
		NotifySession:   out.NotifySession,
		CreatedAt:       now,
		ExpiresAt:       exp,
		createdMono:     time.Now(),
		autoExec:        autoExec,
		savedArgs:       savedArgs,
	}
	g.pending[id] = p
	RecordApprovalAudit(ApprovalAuditRecord{
		Event: "ask", Tool: tool, ApprovalID: id, Risk: out.Risk, RuleID: out.RuleID, Project: root, Summary: out.Summary,
	})
	// NEVER include nonce in the error/response returned to the MCP agent.
	return &ApprovalError{
		Code:       "approval_required",
		ApprovalID: id,
		Summary:    out.Summary,
		Risk:       out.Risk,
		RuleID:     out.RuleID,
		ExpiresAt:  exp.UTC().Format(time.RFC3339),
		Guidance:   guidance,
	}
}

// PreFlightBatch evaluates all batch ops atomically BEFORE executing any op.
// Rejects nested batches, child approval_ids, escalates mixed write+auto-exec
// batches to ask, fails immediately on any deny, and creates a single pending
// record when any op requires approval.
func (g *ApprovalGate) PreFlightBatch(defaultRoot string, ops []batchOp, batchArgs map[string]any) error {
	if !g.IsToolExposed("muse.batch") {
		return errors.New("unknown tool: muse.batch")
	}
	for _, op := range ops {
		if op.toolName == "muse.batch" {
			return fmt.Errorf("nested muse.batch is not allowed (ops[%d])", op.index)
		}
		if _, hasAID := op.args["approval_id"]; hasAID && strings.TrimSpace(strArg(op.args, "approval_id")) != "" {
			return fmt.Errorf("sub-op approval_id is forbidden in muse.batch (ops[%d]); pass a single approval_id on muse.batch itself", op.index)
		}
		if !g.IsToolExposed(op.toolName) {
			return fmt.Errorf("unknown tool: %s (ops[%d])", op.toolName, op.index)
		}
		if op.toolName == "muse.exec" || op.toolName == "muse.job_start" {
			if _, err := ValidateExecDeclaration(op.args); err != nil {
				return fmt.Errorf("ops[%d]: %w", op.index, err)
			}
		}
	}

	opHash, err := ComputeOpHash("muse.batch", defaultRoot, batchArgs)
	if err != nil {
		return err
	}

	g.mu.Lock()
	now := time.Now()
	expiredEvents := g.pruneLocked(now)
	defer func() { g.dispatchNotify(expiredEvents) }()
	defer g.mu.Unlock()

	if aid := strings.TrimSpace(strArg(batchArgs, "approval_id")); aid != "" {
		return g.consumeApprovalLocked(aid, opHash, now)
	}

	var denied []BatchDenial
	var askItems []string
	hasWrite := false
	hasAutoExec := false
	worstRisk := RiskSafe
	worstOut := EvalOutcome{
		Mode:            ModeAllow,
		Category:        "batch",
		Risk:            RiskSafe,
		RuleID:          "batch.allow",
		Questions:       ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"},
		AllowGrant:      false,
		AllowPersistent: false,
		PendingTTL:      parseDurOr(g.policy.Defaults.PendingTTL, 10*time.Minute),
		ExecTTL:         parseDurOr(g.policy.Defaults.ExecTTL, 5*time.Minute),
	}

	for _, op := range ops {
		root := defaultRoot
		if p := strArg(op.args, "project"); p != "" {
			r, rerr := cfg.ResolveProjectRoot(p)
			if rerr != nil {
				denied = append(denied, BatchDenial{Index: op.index, Tool: op.toolName, RuleID: "project.invalid", Reason: rerr.Error()})
				continue
			}
			root = r
		}
		out := g.evaluateLocked(op.toolName, root, op.args)
		if op.toolName == "muse.write" || op.toolName == "muse.edit" {
			hasWrite = true
		}
		if (op.toolName == "muse.exec" || op.toolName == "muse.job_start" || op.toolName == "muse.job_run") && out.Mode == ModeAllow {
			hasAutoExec = true
		}
		if out.Mode == ModeDeny {
			denied = append(denied, BatchDenial{Index: op.index, Tool: op.toolName, RuleID: out.RuleID, Reason: out.Summary})
			continue
		}
		if out.Mode == ModeAsk {
			askItems = append(askItems, fmt.Sprintf("#%d %s: %s", op.index, op.toolName, out.Summary))
			if riskRank(out.Risk) >= riskRank(worstRisk) {
				worstRisk = out.Risk
				worstOut.Risk = out.Risk
				worstOut.RuleID = out.RuleID
				worstOut.Questions = out.Questions
				if out.Contradiction {
					worstOut.Contradiction = true
					worstOut.ContradictCode = out.ContradictCode
				}
			}
		}
	}

	if len(denied) > 0 {
		RecordApprovalAudit(ApprovalAuditRecord{Event: "deny", Tool: "muse.batch", Risk: RiskHighRisk, RuleID: "batch.denied_op", Project: defaultRoot, Summary: fmt.Sprintf("%d op(s) denied", len(denied))})
		return &ApprovalError{
			Code:      "approval_denied",
			Summary:   fmt.Sprintf("batch rejected: %d operation(s) denied by policy", len(denied)),
			Risk:      RiskHighRisk,
			RuleID:    "batch.denied_op",
			DeniedOps: denied,
		}
	}

	// Mixed write/edit + auto-allowed exec/job_start forces whole batch to ask.
	if hasWrite && hasAutoExec && len(askItems) == 0 {
		worstOut.Risk = RiskRoutineChange
		worstOut.RuleID = "batch.mixed_write_exec"
		worstOut.Questions.Reversibility = "partially_reversible"
		for _, op := range ops {
			if op.toolName == "muse.write" || op.toolName == "muse.edit" || op.toolName == "muse.exec" || op.toolName == "muse.job_start" {
				askItems = append(askItems, fmt.Sprintf("#%d %s", op.index, op.toolName))
			}
		}
	}

	if len(askItems) == 0 {
		return nil
	}
	worstOut.Summary = fmt.Sprintf("batch (%d/%d ops require confirmation)", len(askItems), len(ops))
	worstOut.AllowGrant = false
	worstOut.AllowPersistent = false
	worstOut.NotifySession = strings.TrimSpace(strArg(batchArgs, "notify_session"))
	return g.createPendingLocked("muse.batch", defaultRoot, opHash, worstOut, askItems, nil, now)
}

func (g *ApprovalGate) autoExecBoundaryErrorLocked(tool string) error {
	if g.policyStatus != "ok" {
		return fmt.Errorf("approval policy status is %s (fail-closed)", g.policyStatus)
	}
	if g.locked {
		return errors.New("approval gate is currently locked")
	}
	if ov, ok := g.policy.Tools[tool]; ok && ov.Exposure == ExposureHidden {
		return fmt.Errorf("tool %s is now hidden by policy", tool)
	}
	if (tool == "muse.exec" || tool == "muse.job_start") && g.policy.ClosedJobs.DenyRawExecEffective() {
		return errors.New("raw exec/job_start is denied in closed jobs mode")
	}
	return nil
}

type autoExecPlan struct {
	approvalID    string
	opHash        string
	tool          string
	project       string
	risk          string
	ruleID        string
	summary       string
	notifySession string
	args          map[string]any
	policy        ApprovalPolicy
	policyHash    string
	mintedGrantID string
	pendingCopy   PendingApproval
}

func (g *ApprovalGate) executeApprovedPlan(plan autoExecPlan) (JobSnapshot, error) {
	switch plan.tool {
	case "muse.job_start":
		return startJobFromArgs(plan.project, plan.args, plan.approvalID, plan.opHash)
	case "muse.exec":
		return startExecJobFromArgs(plan.project, plan.args, plan.approvalID, plan.opHash)
	case "muse.job_run":
		return startClosedJobFromArgs(plan.policy, plan.policyHash, plan.project, plan.args, plan.approvalID, plan.opHash, true)
	default:
		return JobSnapshot{}, fmt.Errorf("unsupported auto-exec tool: %s", plan.tool)
	}
}

// Decide applies a local admin decision (constant-time nonce check, first wins).
func (g *ApprovalGate) Decide(req DecideRequest) DecideResult {
	g.mu.Lock()
	now := time.Now()
	events := g.pruneLocked(now)
	unlockAndDispatch := func() {
		g.mu.Unlock()
		g.dispatchNotify(events)
	}

	p, ok := g.pending[req.ID]
	if !ok {
		unlockAndDispatch()
		return DecideResult{Code: "expired", Message: "approval request not found or expired"}
	}
	if subtle.ConstantTimeCompare([]byte(p.Nonce), []byte(req.Nonce)) != 1 {
		unlockAndDispatch()
		return DecideResult{Code: "invalid", Message: "invalid approval nonce"}
	}
	if p.State != StatePending {
		st := p.State
		unlockAndDispatch()
		return DecideResult{Code: "already_decided", Message: "request was already decided (" + st + ")"}
	}
	if p.isPendingExpired(now) {
		p.State = StateExpired
		p.savedArgs = nil
		events = append(events, approvalNotifyEvent{
			project:       p.Project,
			notifySession: p.NotifySession,
			text:          formatApprovalEvent(p, StateExpired, "expired", "", ""),
		})
		unlockAndDispatch()
		return DecideResult{Code: "expired", Message: "approval request expired"}
	}

	res := DecideResult{
		OK:       true,
		Code:     "decided",
		Decision: req.Decision,
		Tool:     p.Tool,
		Risk:     p.Risk,
		Summary:  p.Summary,
	}

	var plan *autoExecPlan
	var precheckErr error
	isApprove := req.Decision == DecisionApproveOnce || req.Decision == DecisionApproveGrant || req.Decision == DecisionApprovePersistent

	if isApprove && p.autoExec {
		if p.savedArgs == nil {
			precheckErr = errors.New("saved arguments unavailable (daemon restarted or cleared)")
		} else {
			precheckErr = g.autoExecBoundaryErrorLocked(p.Tool)
		}
	}

	switch req.Decision {
	case DecisionApproveOnce:
		// state transitioned below

	case DecisionApproveGrant:
		if g.policy.ClosedJobs.DisableGrantsEffective() {
			unlockAndDispatch()
			return DecideResult{Code: "invalid", Message: "timed grants are disabled in closed jobs mode (single approval only)"}
		}
		if !p.AllowGrant {
			unlockAndDispatch()
			return DecideResult{Code: "invalid", Message: "timed grants are disabled for this high-risk/single-use operation"}
		}
		ttl := parseDurOr(req.TTL, parseDurOr(g.policy.Defaults.DefaultGrantTTL, time.Hour))
		if p.MaxGrantTTL > 0 && ttl > p.MaxGrantTTL {
			ttl = p.MaxGrantTTL
		}
		if precheckErr == nil {
			gid := "grt-" + randomHex(8)
			g.grants[gid] = &MemoryGrant{
				ID:        gid,
				Action:    ModeAllow,
				Key:       p.GrantKey,
				Tool:      p.Tool,
				Risk:      p.Risk,
				Summary:   p.Summary,
				CreatedAt: now,
				ExpiresAt: now.Add(ttl),
				ttl:       ttl,
				createdM:  time.Now(),
			}
			res.GrantID = gid
			res.ExpiresInMin = int(ttl.Minutes())
		}

	case DecisionApprovePersistent:
		if g.policy.ClosedJobs.DisableGrantsEffective() {
			unlockAndDispatch()
			return DecideResult{Code: "invalid", Message: "persistent grants are disabled in closed jobs mode (single approval only)"}
		}
		if !p.AllowGrant || !p.AllowPersistent || !req.ConfirmPersistent {
			unlockAndDispatch()
			return DecideResult{Code: "invalid", Message: "persistent grant is disabled or missing secondary confirmation"}
		}
		if precheckErr == nil {
			gid := "grt-" + randomHex(8)
			g.grants[gid] = &MemoryGrant{
				ID:         gid,
				Action:     ModeAllow,
				Key:        p.GrantKey,
				Tool:       p.Tool,
				Risk:       p.Risk,
				Summary:    p.Summary,
				Persistent: true,
				CreatedAt:  now,
				createdM:   time.Now(),
			}
			res.GrantID = gid
			res.Persistent = true
		}

	case DecisionDenyOnce:
		p.State = StateDenied
		p.savedArgs = nil

	case DecisionDenyPersistent:
		gid := "grt-" + randomHex(8)
		g.grants[gid] = &MemoryGrant{
			ID:         gid,
			Action:     ModeDeny,
			Key:        p.GrantKey,
			Tool:       p.Tool,
			Risk:       p.Risk,
			Summary:    p.Summary,
			Persistent: true,
			CreatedAt:  now,
			createdM:   time.Now(),
		}
		p.State = StateDenied
		p.savedArgs = nil
		res.GrantID = gid
		res.Persistent = true

	default:
		unlockAndDispatch()
		return DecideResult{Code: "invalid", Message: "unknown decision: " + req.Decision}
	}

	if isApprove && p.autoExec {
		// Transition atomically to StateConsumed inside the lock so any concurrent
		// approval_id re-call or duplicate decision is rejected immediately.
		p.State = StateConsumed
		saved := p.savedArgs
		p.savedArgs = nil
		pCopy := *p
		pCopy.savedArgs = nil
		pCopy.Nonce = ""
		if precheckErr != nil {
			safeErr := sanitizeAutoExecErr(precheckErr)
			res.ExecError = safeErr
			RecordApprovalAudit(ApprovalAuditRecord{
				Event: "decision", Tool: p.Tool, ApprovalID: p.ID, Decision: req.Decision, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Summary: p.Summary,
			})
			RecordApprovalAudit(ApprovalAuditRecord{
				Event: "auto_exec_failed", Tool: p.Tool, ApprovalID: p.ID, Decision: req.Decision, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Summary: p.Summary, Reason: safeErr,
			})
			events = append(events, approvalNotifyEvent{
				project:       p.Project,
				notifySession: p.NotifySession,
				text:          formatApprovalEventWithJob(&pCopy, EventExecFailed, req.Decision, "", "", "", safeErr),
			})
			unlockAndDispatch()
			return res
		}
		plan = &autoExecPlan{
			approvalID:    p.ID,
			opHash:        p.OpHash,
			tool:          p.Tool,
			project:       p.Project,
			risk:          p.Risk,
			ruleID:        p.RuleID,
			summary:       p.Summary,
			notifySession: p.NotifySession,
			args:          saved,
			policy:        g.policy,
			policyHash:    g.policyHash,
			mintedGrantID: res.GrantID,
			pendingCopy:   pCopy,
		}
		RecordApprovalAudit(ApprovalAuditRecord{
			Event: "decision", Tool: p.Tool, ApprovalID: p.ID, Decision: req.Decision, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Summary: p.Summary,
		})
		RecordApprovalAudit(ApprovalAuditRecord{
			Event: "consumed", Tool: p.Tool, ApprovalID: p.ID, Decision: req.Decision, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Summary: p.Summary,
		})
		g.mu.Unlock()
		// Execute outside lock so subprocess startup / SHA-256 verification never blocks the gate.
		snap, execErr := g.executeApprovedPlan(*plan)
		if execErr != nil {
			safeErr := sanitizeAutoExecErr(execErr)
			if plan.mintedGrantID != "" {
				g.mu.Lock()
				delete(g.grants, plan.mintedGrantID)
				g.mu.Unlock()
				res.GrantID = ""
				res.ExpiresInMin = 0
				res.Persistent = false
			}
			res.ExecError = safeErr
			RecordApprovalAudit(ApprovalAuditRecord{
				Event: "auto_exec_failed", Tool: plan.tool, ApprovalID: plan.approvalID, Decision: req.Decision, Risk: plan.risk, RuleID: plan.ruleID, Project: plan.project, Summary: plan.summary, Reason: safeErr,
			})
			events = append(events, approvalNotifyEvent{
				project:       plan.project,
				notifySession: plan.notifySession,
				text:          formatApprovalEventWithJob(&plan.pendingCopy, EventExecFailed, req.Decision, "", "", "", safeErr),
			})
			g.dispatchNotify(events)
			return res
		}
		res.AutoExecuted = true
		res.JobID = snap.JobID
		RecordApprovalAudit(ApprovalAuditRecord{
			Event: "auto_exec_started", Tool: plan.tool, ApprovalID: plan.approvalID, Decision: req.Decision, Risk: plan.risk, RuleID: plan.ruleID, Project: plan.project, Summary: "job_id=" + snap.JobID + " " + plan.summary,
		})
		events = append(events, approvalNotifyEvent{
			project:       plan.project,
			notifySession: plan.notifySession,
			text:          formatApprovalEventWithJob(&plan.pendingCopy, EventExecuting, req.Decision, "", res.GrantID, snap.JobID, ""),
		})
		g.dispatchNotify(events)
		return res
	}

	if isApprove {
		p.State = StateApprovedOnce
		p.ExecExpiresAt = now.Add(p.ExecTTL)
		p.execApprovedAt = time.Now()
		res.ExecExpiresAt = p.ExecExpiresAt.UTC().Format(time.RFC3339)
	}

	RecordApprovalAudit(ApprovalAuditRecord{
		Event: "decision", Tool: p.Tool, ApprovalID: p.ID, Decision: req.Decision, Risk: p.Risk, RuleID: p.RuleID, Project: p.Project, Summary: p.Summary,
	})
	events = append(events, approvalNotifyEvent{
		project:       p.Project,
		notifySession: p.NotifySession,
		text:          formatApprovalEvent(p, p.State, req.Decision, res.ExecExpiresAt, res.GrantID),
	})
	unlockAndDispatch()
	return res
}

// ListPending returns copies of active pending approvals (INCLUDING nonces) for
// the authenticated local admin channel only.
func (g *ApprovalGate) ListPending() []PendingApproval {
	g.mu.Lock()
	expiredEvents := g.pruneLocked(time.Now())
	var out []PendingApproval
	for _, p := range g.pending {
		if p.State == StatePending {
			cp := *p
			cp.savedArgs = nil
			out = append(out, cp)
		}
	}
	g.mu.Unlock()
	g.dispatchNotify(expiredEvents)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (g *ApprovalGate) ListGrants() []MemoryGrant {
	g.mu.Lock()
	expiredEvents := g.pruneLocked(time.Now())
	out := make([]MemoryGrant, 0, len(g.grants))
	for _, gr := range g.grants {
		out = append(out, *gr)
	}
	g.mu.Unlock()
	g.dispatchNotify(expiredEvents)
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (g *ApprovalGate) RevokeGrant(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == "" {
		n := len(g.grants)
		g.grants = map[string]*MemoryGrant{}
		if n > 0 {
			RecordApprovalAudit(ApprovalAuditRecord{Event: "grant_revoke", Summary: fmt.Sprintf("revoked all %d grant(s)", n)})
		}
		return true
	}
	if _, ok := g.grants[id]; ok {
		delete(g.grants, id)
		RecordApprovalAudit(ApprovalAuditRecord{Event: "grant_revoke", Summary: "revoked grant " + id})
		return true
	}
	return false
}

// SetMode updates profile, emergency lock, or time-boxed pause minutes.
func (g *ApprovalGate) SetMode(profile string, pauseMinutes int, locked *bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()
	if profile != "" {
		switch profile {
		case ProfileCautious, ProfileBalanced, ProfileSmooth:
			g.policy.Profile = profile
		default:
			return fmt.Errorf("invalid profile: %s", profile)
		}
	}
	if locked != nil {
		g.locked = *locked
	}
	if pauseMinutes > 0 {
		if pauseMinutes > 240 {
			pauseMinutes = 240
		}
		d := time.Duration(pauseMinutes) * time.Minute
		g.pauseUntil = time.Now().Add(d)
		g.pauseMono = time.Now()
		g.pauseDur = d
	} else if pauseMinutes < 0 {
		g.pauseUntil = time.Time{}
		g.pauseDur = 0
	}
	RecordApprovalAudit(ApprovalAuditRecord{
		Event:   "mode_change",
		Summary: fmt.Sprintf("profile=%s locked=%v pause_min=%d", g.policy.Profile, g.locked, pauseMinutes),
	})
	return nil
}

// AckPolicyReload validates the current policy file on disk, updates the
// baseline SHA-256 hash, and activates it in memory.
func (g *ApprovalGate) AckPolicyReload() error {
	dir := cfg.EnsureMuseHomeDir()
	raw, err := os.ReadFile(PolicyFilePath(dir))
	if err != nil {
		return err
	}
	val := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: false})
	if val.HasErrors() || val.Policy == nil {
		return fmt.Errorf("policy validation failed: %s", val.Issues[0].Message)
	}
	if err := UpdatePolicyBaseline(dir, raw); err != nil {
		return err
	}
	g.mu.Lock()
	g.policy = *val.Policy
	g.pendingPolicy = nil
	g.policyStatus = "ok"
	g.policyHash = PolicySHA256(raw)
	g.baselineHash = g.policyHash
	g.policyDiff = nil
	g.policyIssues = val.Issues
	g.initialized = true
	syncJobRetentionFromPolicy(g.policy)
	g.mu.Unlock()
	RecordApprovalAudit(ApprovalAuditRecord{Event: "policy_change", Summary: "ack-reload baseline updated"})
	return nil
}

// ErrPolicyConflict indicates a CAS base_sha256 mismatch when saving policy.
var ErrPolicyConflict = errors.New("policy_conflict")

// PolicySnapshot returns the current policy, status, hashes, diff, and issues.
func (g *ApprovalGate) PolicySnapshot() AdminPolicyResponse {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()
	return AdminPolicyResponse{
		OK:           true,
		Status:       g.policyStatus,
		SHA256:       g.policyHash,
		BaselineHash: g.baselineHash,
		Policy:       g.policy,
		Diff:         g.policyDiff,
		Issues:       g.policyIssues,
	}
}

// ApplyPolicyBytes validates raw JSON, saves it + baseline atomically, and activates it.
func (g *ApprovalGate) ApplyPolicyBytes(raw []byte) (PolicyValidationResult, error) {
	val, _, err := g.ApplyPolicyBytesCAS(raw, "")
	return val, err
}

// ApplyPolicyBytesCAS validates raw JSON, checks baseSHA256 against the current
// on-disk policy hash (if baseSHA256 != ""), saves policy + baseline atomically,
// and activates it in memory. Returns ErrPolicyConflict on concurrent modification.
func (g *ApprovalGate) ApplyPolicyBytesCAS(raw []byte, baseSHA256 string) (PolicyValidationResult, string, error) {
	val := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: false})
	if val.HasErrors() || val.Policy == nil {
		return val, "", fmt.Errorf("policy validation failed")
	}
	dir := cfg.EnsureMuseHomeDir()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureInitLocked()

	if base := strings.TrimSpace(strings.ToLower(baseSHA256)); base != "" {
		curHash := g.policyHash
		if diskRaw, rErr := os.ReadFile(PolicyFilePath(dir)); rErr == nil {
			curHash = PolicySHA256(diskRaw)
		} else if os.IsNotExist(rErr) {
			curHash = ""
		}
		if curHash != base {
			return val, curHash, ErrPolicyConflict
		}
	}

	if err := SavePolicyAndBaseline(dir, raw); err != nil {
		return val, "", err
	}
	newHash := PolicySHA256(raw)
	g.policy = *val.Policy
	g.pendingPolicy = nil
	g.policyStatus = "ok"
	g.policyHash = newHash
	g.baselineHash = newHash
	g.policyDiff = nil
	g.policyIssues = val.Issues
	g.initialized = true
	syncJobRetentionFromPolicy(g.policy)
	RecordApprovalAudit(ApprovalAuditRecord{Event: "policy_change", Summary: "policy updated via local admin"})
	return val, newHash, nil
}

type AdminApprovalsState struct {
	OK           bool              `json:"ok"`
	Pending      []PendingApproval `json:"pending"`
	Grants       []MemoryGrant     `json:"grants"`
	PolicyStatus string            `json:"policy_status"`
	PolicyDiff   []PolicyDiffItem  `json:"policy_diff,omitempty"`
	Profile      string            `json:"profile"`
	Locked       bool              `json:"locked"`
	PanicLocked  bool              `json:"panic_locked"`
	PausedUntil  string            `json:"paused_until,omitempty"`
}

func (g *ApprovalGate) AdminState() AdminApprovalsState {
	g.mu.Lock()
	g.ensureInitLocked()
	now := time.Now()
	expiredEvents := g.pruneLocked(now)
	var pend []PendingApproval
	for _, p := range g.pending {
		if p.State == StatePending {
			cp := *p
			cp.savedArgs = nil
			pend = append(pend, cp)
		}
	}
	grants := make([]MemoryGrant, 0, len(g.grants))
	for _, gr := range g.grants {
		grants = append(grants, *gr)
	}
	paused := ""
	if g.isPausedLocked(now) {
		paused = g.pauseUntil.UTC().Format(time.RFC3339)
	}
	st := AdminApprovalsState{
		OK:           true,
		Pending:      pend,
		Grants:       grants,
		PolicyStatus: g.policyStatus,
		PolicyDiff:   g.policyDiff,
		Profile:      g.policy.Profile,
		Locked:       g.locked,
		PanicLocked:  g.locked,
		PausedUntil:  paused,
	}
	g.mu.Unlock()
	g.dispatchNotify(expiredEvents)
	sort.Slice(st.Pending, func(i, j int) bool { return st.Pending[i].CreatedAt.Before(st.Pending[j].CreatedAt) })
	sort.Slice(st.Grants, func(i, j int) bool { return st.Grants[i].CreatedAt.Before(st.Grants[j].CreatedAt) })
	return st
}
