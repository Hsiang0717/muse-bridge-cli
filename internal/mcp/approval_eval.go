package mcp

// Five-layer Approval Gate policy evaluation (hard blacklist -> sensitive path /
// auto-exec config -> custom command rules -> per-tool override -> directory
// whitelist + category/risk defaults + profile + memory grants).

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	cfg "muse/internal/config"
)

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
