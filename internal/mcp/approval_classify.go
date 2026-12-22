package mcp

// Exec risk classifier (5 tiers), mandatory 4-field declaration validation
// (reason/scope/risk/expected), plain-language 3-questions derivation, and
// low-false-positive multilingual contradiction detection.
// Runs on raw ExecSpec BEFORE buildExecCmd wraps shell flags.

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	cfg "muse/internal/config"
)

const (
	RiskSafe          = "safe"
	RiskNormal        = "normal"
	RiskRoutineChange = "routine_change"
	RiskHighRisk      = "high_risk"
	RiskDestructive   = "destructive"
)

// ExecDeclaration captures the four mandatory human-readable statements on
// every muse.exec and muse.job_start call (regardless of allow/ask/deny).
type ExecDeclaration struct {
	Reason   string `json:"reason"`
	Scope    string `json:"scope"`
	Risk     string `json:"risk"`
	Expected string `json:"expected"`
}

// ThreeQuestions holds structured English codes rendered live via i18n in TUI.
type ThreeQuestions struct {
	ImpactScope   string `json:"impact_scope"`   // in_project | outside_project | system_config
	NetworkEffect string `json:"network_effect"` // local_only | network_or_remote
	Reversibility string `json:"reversibility"`  // reversible | partially_reversible | irreversible
}

type ExecClassification struct {
	Risk             string         `json:"risk"`
	RuleID           string         `json:"rule_id"`
	MatchedToken     string         `json:"matched_token,omitempty"`
	Questions        ThreeQuestions `json:"questions"`
	AllowGrant       bool           `json:"allow_grant"`
	TouchBlacklist   bool           `json:"touch_blacklist,omitempty"`
	OutsideWhitelist bool           `json:"outside_whitelist,omitempty"`
	HasWriteRedirect bool           `json:"has_write_redirect,omitempty"`
	HasNetwork       bool           `json:"has_network,omitempty"`
	HasEncodedCmd    bool           `json:"has_encoded_cmd,omitempty"`
}

// ValidateExecDeclaration enforces mandatory non-empty reason/scope/risk/expected
// fields (>= 3 runes each after trimming) on all muse.exec / muse.job_start calls.
func ValidateExecDeclaration(args map[string]any) (ExecDeclaration, error) {
	decl := ExecDeclaration{
		Reason:   strings.TrimSpace(strArg(args, "reason")),
		Scope:    strings.TrimSpace(strArg(args, "scope")),
		Risk:     strings.TrimSpace(strArg(args, "risk")),
		Expected: strings.TrimSpace(strArg(args, "expected")),
	}
	var missing []string
	if utf8.RuneCountInString(decl.Reason) < 3 {
		missing = append(missing, "reason")
	}
	if utf8.RuneCountInString(decl.Scope) < 3 {
		missing = append(missing, "scope")
	}
	if utf8.RuneCountInString(decl.Risk) < 3 {
		missing = append(missing, "risk")
	}
	if utf8.RuneCountInString(decl.Expected) < 3 {
		missing = append(missing, "expected")
	}
	if len(missing) > 0 {
		return ExecDeclaration{}, fmt.Errorf("missing or too-short required declaration field(s): %s (minimum 3 characters each; required on all muse.exec / muse.job_start calls)", strings.Join(missing, ", "))
	}
	return decl, nil
}

func riskRank(r string) int {
	switch r {
	case RiskSafe:
		return 0
	case RiskNormal:
		return 1
	case RiskRoutineChange:
		return 2
	case RiskHighRisk:
		return 3
	case RiskDestructive:
		return 4
	default:
		return 3
	}
}

func tokenizeSimple(s string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	var quote rune
	escaped := false
	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && quote == '"' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		switch r {
		case '"', '\'':
			quote = r
		case ' ', '\t', '\r', '\n':
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, false
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens, true
}

func hasShellMetachars(s string) bool {
	if strings.Contains(s, "&&") || strings.Contains(s, "||") ||
		strings.Contains(s, "$(") || strings.Contains(s, "`") ||
		strings.Contains(s, "\n") || strings.Contains(s, ";") ||
		strings.Contains(s, "|") || strings.Contains(s, ">") ||
		strings.Contains(s, "<") {
		return true
	}
	return false
}

func hasWriteRedirection(s string) bool {
	// Ignore safe stderr/stdout merges like 2>&1, 1>&2, or > /dev/null / > nul.
	clean := strings.ReplaceAll(s, "2>&1", "")
	clean = strings.ReplaceAll(clean, "1>&2", "")
	clean = strings.ReplaceAll(clean, ">nul", "")
	clean = strings.ReplaceAll(clean, "> nul", "")
	clean = strings.ReplaceAll(clean, ">/dev/null", "")
	clean = strings.ReplaceAll(clean, "> /dev/null", "")
	return strings.Contains(clean, ">")
}

func hasEncodedPwshFlag(tokens []string) bool {
	for _, tok := range tokens {
		lt := strings.ToLower(tok)
		if lt == "-encodedcommand" || lt == "-enc" || lt == "-ec" || lt == "/encodedcommand" {
			return true
		}
		if strings.HasPrefix(lt, "-encodedcommand:") || strings.HasPrefix(lt, "-enc:") {
			return true
		}
	}
	return false
}

func hasEscapeFlags(prog string, args []string) (bool, string) {
	switch prog {
	case "rg":
		for _, a := range args {
			if a == "--pre" || strings.HasPrefix(a, "--pre=") || a == "--pre-glob" || strings.HasPrefix(a, "--pre-glob=") {
				return true, "rg " + a
			}
		}
	case "fd":
		for _, a := range args {
			if a == "-x" || a == "-X" || a == "--exec" || strings.HasPrefix(a, "--exec=") || a == "--exec-batch" || strings.HasPrefix(a, "--exec-batch=") {
				return true, "fd " + a
			}
		}
	case "git":
		for _, a := range args {
			if a == "-c" || a == "-C" ||
				a == "--git-dir" || strings.HasPrefix(a, "--git-dir=") ||
				a == "--work-tree" || strings.HasPrefix(a, "--work-tree=") ||
				a == "--exec-path" || strings.HasPrefix(a, "--exec-path=") ||
				a == "--ext-diff" || a == "--upload-pack" || strings.HasPrefix(a, "--upload-pack=") ||
				a == "--receive-pack" || strings.HasPrefix(a, "--receive-pack=") {
				return true, "git " + a
			}
		}
	}
	return false, ""
}

func classifySingleTokens(tokens []string) (risk, ruleID, matched string, network, destructiveHint bool) {
	if len(tokens) == 0 {
		return RiskHighRisk, "exec.empty_or_unparseable", "", false, false
	}
	prog := strings.ToLower(filepath.Base(tokens[0]))
	prog = strings.TrimSuffix(prog, ".exe")
	args := tokens[1:]
	lowerArgs := make([]string, len(args))
	for i, a := range args {
		lowerArgs[i] = strings.ToLower(a)
	}
	hasArg := func(want ...string) bool {
		for _, a := range lowerArgs {
			for _, w := range want {
				if a == w {
					return true
				}
			}
		}
		return false
	}
	hasArgPrefix := func(pref string) bool {
		for _, a := range lowerArgs {
			if strings.HasPrefix(a, pref) {
				return true
			}
		}
		return false
	}

	// 1. Escape flags on otherwise read-only tools escalate immediately to high_risk.
	if esc, tok := hasEscapeFlags(prog, args); esc {
		return RiskHighRisk, "exec.escape_flag", tok, false, false
	}

	// 2. Destructive / irreversible operations (single-use only).
	switch prog {
	case "rm", "trash", "del", "erase", "rd", "rmdir", "remove-item", "ri", "clear-content", "clc",
		"format", "mkfs", "dd", "diskpart", "shutdown", "reboot", "restart-computer", "stop-computer",
		"stop-process", "taskkill", "kill", "pkill", "killall", "xargs", "truncate",
		"iex", "invoke-expression", "eval", "exec":
		return RiskDestructive, "exec.destructive_cmd", prog, false, true
	case "find":
		if hasArg("-delete", "-exec", "-execdir", "-ok", "-okdir") {
			return RiskDestructive, "exec.find_destructive", "find -delete/-exec", false, true
		}
		return RiskSafe, "exec.safe_allowlist", "find", false, false
	case "tar":
		if hasArgPrefix("--to-command") {
			return RiskDestructive, "exec.tar_to_command", "tar --to-command", false, true
		}
	case "sed":
		for _, a := range lowerArgs {
			if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") || a == "e" {
				return RiskDestructive, "exec.sed_inplace", "sed -i", false, true
			}
		}
		return RiskSafe, "exec.safe_allowlist", "sed", false, false
	case "awk":
		joined := strings.ToLower(strings.Join(args, " "))
		if strings.Contains(joined, "system(") {
			return RiskDestructive, "exec.awk_system", "awk system()", false, true
		}
	case "reg":
		if len(lowerArgs) > 0 && lowerArgs[0] == "delete" {
			return RiskDestructive, "exec.reg_delete", "reg delete", false, true
		}
		return RiskHighRisk, "exec.reg_modify", "reg", false, false
	case "git":
		if len(lowerArgs) == 0 {
			return RiskHighRisk, "exec.git_unknown", "git", false, false
		}
		sub := lowerArgs[0]
		switch sub {
		case "reset":
			if hasArg("--hard") {
				return RiskDestructive, "exec.git_reset_hard", "git reset --hard", false, true
			}
			return RiskRoutineChange, "exec.git_reset", "git reset", false, false
		case "clean":
			if hasArg("-f", "-fd", "-fdx", "-df", "-xfd", "--force") {
				return RiskDestructive, "exec.git_clean", "git clean -f", false, true
			}
			return RiskRoutineChange, "exec.git_clean", "git clean", false, false
		case "push":
			if hasArg("--force", "-f", "--force-with-lease") {
				return RiskDestructive, "exec.git_force_push", "git push --force", true, true
			}
			return RiskRoutineChange, "exec.git_push", "git push", true, false
		case "status", "log", "diff", "show", "rev-parse", "describe", "ls-files", "blame":
			return RiskSafe, "exec.git_readonly", "git " + sub, false, false
		case "branch":
			if len(lowerArgs) == 1 || hasArg("--list", "-l", "-a", "-r", "-v", "-vv", "--show-current") {
				if !hasArg("-d", "-D", "-m", "-M", "--delete", "--move") {
					return RiskSafe, "exec.git_branch_list", "git branch", false, false
				}
			}
			return RiskRoutineChange, "exec.git_branch", "git branch", false, false
		case "commit", "pull", "fetch", "merge", "rebase", "checkout", "switch", "tag", "stash", "add", "restore":
			net := sub == "pull" || sub == "fetch"
			return RiskRoutineChange, "exec.git_change", "git " + sub, net, false
		default:
			return RiskHighRisk, "exec.git_unknown", "git " + sub, false, false
		}
	}

	// 3. High-risk system / privilege / remote / encoded operations.
	switch prog {
	case "sudo", "doas", "pkexec", "su", "osascript", "schtasks", "launchctl", "systemctl", "crontab",
		"netsh", "iptables", "ufw", "chmod", "chown", "icacls", "takeown", "sc", "bcdedit":
		return RiskHighRisk, "exec.system_admin", prog, false, false
	case "curl", "wget", "irm", "invoke-restmethod", "invoke-webrequest", "ssh", "scp", "rsync", "ftp":
		return RiskHighRisk, "exec.network_remote", prog, true, false
	case "pwsh", "powershell":
		if hasEncodedPwshFlag(args) {
			return RiskHighRisk, "exec.pwsh_encoded", prog + " -EncodedCommand", false, false
		}
		return RiskHighRisk, "exec.nested_shell", prog, false, false
	case "muse":
		if len(lowerArgs) > 0 && lowerArgs[0] == "update" {
			return RiskHighRisk, "exec.muse_update", "muse update", false, false
		}
		if len(lowerArgs) > 0 && (lowerArgs[0] == "version" || lowerArgs[0] == "status" || lowerArgs[0] == "skills") {
			return RiskSafe, "exec.muse_readonly", "muse " + lowerArgs[0], false, false
		}
		return RiskHighRisk, "exec.muse_other", "muse", false, false
	}

	// 4. Normal project build/test commands (run code in project).
	switch prog {
	case "go":
		if len(lowerArgs) > 0 {
			switch lowerArgs[0] {
			case "version", "list", "env":
				return RiskSafe, "exec.go_readonly", "go " + lowerArgs[0], false, false
			case "build", "test", "vet":
				return RiskNormal, "exec.go_build_test", "go " + lowerArgs[0], false, false
			case "get", "install", "mod":
				return RiskRoutineChange, "exec.go_deps", "go " + lowerArgs[0], true, false
			}
		}
	case "task":
		if len(lowerArgs) > 0 && strings.HasPrefix(lowerArgs[0], "verify") {
			return RiskNormal, "exec.task_verify", "task " + lowerArgs[0], false, false
		}
	case "pnpm", "npm":
		if len(lowerArgs) > 0 {
			switch lowerArgs[0] {
			case "test", "build", "lint", "typecheck", "check":
				return RiskNormal, "exec.js_build_test", prog + " " + lowerArgs[0], false, false
			case "run":
				if len(lowerArgs) > 1 && (lowerArgs[1] == "build" || lowerArgs[1] == "test" || lowerArgs[1] == "lint" || lowerArgs[1] == "typecheck") {
					return RiskNormal, "exec.js_build_test", prog + " run " + lowerArgs[1], false, false
				}
			case "add", "install", "i", "update", "up", "remove":
				return RiskRoutineChange, "exec.js_deps", prog + " " + lowerArgs[0], true, false
			}
		}
	case "uv":
		if len(lowerArgs) > 0 {
			switch lowerArgs[0] {
			case "add", "remove", "sync", "lock":
				return RiskRoutineChange, "exec.uv_deps", "uv " + lowerArgs[0], true, false
			case "run":
				if len(lowerArgs) > 1 && (lowerArgs[1] == "pytest" || lowerArgs[1] == "ruff") {
					return RiskNormal, "exec.py_build_test", "uv run " + lowerArgs[1], false, false
				}
			}
		}
	case "pytest", "ruff":
		return RiskNormal, "exec.py_build_test", prog, false, false
	case "cargo":
		if len(lowerArgs) > 0 && (lowerArgs[0] == "check" || lowerArgs[0] == "test" || lowerArgs[0] == "clippy" || lowerArgs[0] == "build") {
			return RiskNormal, "exec.cargo_build_test", "cargo " + lowerArgs[0], false, false
		}
	}

	// 5. Strict safe allowlist (no shell chaining).
	switch prog {
	case "rg", "fd", "ls", "dir", "cat", "type", "head", "tail", "wc", "pwd", "echo", "stat", "file", "which", "where":
		return RiskSafe, "exec.safe_allowlist", prog, false, false
	}

	// Unknown command → fail-closed to high_risk.
	return RiskHighRisk, "exec.unknown_command", prog, false, false
}

func scanHeuristicPaths(tokens []string, cwd string, policy *ApprovalPolicy) (touchBlacklist, outsideWhitelist bool) {
	for _, tok := range tokens {
		if tok == "" || strings.HasPrefix(tok, "-") || strings.Contains(tok, "://") {
			continue
		}
		looksLikePath := strings.Contains(tok, "/") || strings.Contains(tok, `\`) ||
			strings.HasPrefix(tok, "~") || strings.HasPrefix(tok, ".") ||
			cfg.IsSensitivePath(tok)
		if !looksLikePath {
			continue
		}
		candidate := tok
		if !filepath.IsAbs(candidate) && cwd != "" && !strings.HasPrefix(candidate, "~") {
			candidate = filepath.Join(cwd, candidate)
		}
		if cfg.IsSensitivePath(tok) || cfg.IsSensitivePath(candidate) || cfg.IsHardBlockedControlOrTokenPath(candidate) {
			touchBlacklist = true
		}
		if policy != nil && len(policy.Directories) > 0 && filepath.IsAbs(candidate) {
			inAny := false
			for _, d := range policy.Directories {
				if cfg.IsWithinRoot(d.Path, candidate) {
					inAny = true
					break
				}
			}
			if !inAny {
				outsideWhitelist = true
			}
		}
	}
	return touchBlacklist, outsideWhitelist
}

func isDownloadAndExec(raw string) bool {
	low := strings.ToLower(raw)
	hasDL := strings.Contains(low, "curl ") || strings.Contains(low, "wget ") ||
		strings.Contains(low, "irm ") || strings.Contains(low, "invoke-restmethod") ||
		strings.Contains(low, "invoke-webrequest")
	hasExec := strings.Contains(low, "| sh") || strings.Contains(low, "|sh") ||
		strings.Contains(low, "| bash") || strings.Contains(low, "|bash") ||
		strings.Contains(low, "| iex") || strings.Contains(low, "|iex") ||
		strings.Contains(low, "invoke-expression")
	return hasDL && hasExec
}

// ClassifyExec inspects raw ExecSpec (BEFORE buildExecCmd) and returns its
// risk level, rule ID, 3 plain-language questions, and objective signals.
func ClassifyExec(spec ExecSpec, policy *ApprovalPolicy) ExecClassification {
	cls := ExecClassification{
		Risk:       RiskHighRisk,
		RuleID:     "exec.unknown",
		AllowGrant: false,
		Questions: ThreeQuestions{
			ImpactScope:   "in_project",
			NetworkEffect: "local_only",
			Reversibility: "reversible",
		},
	}

	var raw string
	var tokens []string
	var ok bool
	if len(spec.Argv) > 0 {
		tokens = spec.Argv
		raw = strings.Join(spec.Argv, " ")
		ok = true
	} else {
		raw = strings.TrimSpace(spec.Command)
		tokens, ok = tokenizeSimple(raw)
	}
	if !ok || raw == "" {
		cls.Risk = RiskHighRisk
		cls.RuleID = "exec.unparseable"
		cls.Questions.Reversibility = "partially_reversible"
		return cls
	}

	cls.HasWriteRedirect = hasWriteRedirection(raw)
	cls.HasEncodedCmd = hasEncodedPwshFlag(tokens)
	lowerRaw := strings.ToLower(raw)
	if isDownloadAndExec(raw) {
		cls.Risk = RiskHighRisk
		cls.RuleID = "exec.download_and_exec"
		cls.MatchedToken = "download|exec"
		cls.HasNetwork = true
		cls.Questions = ThreeQuestions{ImpactScope: "system_config", NetworkEffect: "network_or_remote", Reversibility: "irreversible"}
		return cls
	}

	// Shell chaining/subshell when using command string prevents safe classification.
	meta := len(spec.Argv) == 0 && hasShellMetachars(raw)
	if meta {
		// Split simple segments on &&, ||, ;, | to catch destructive/high-risk tokens inside chains.
		segs := strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == '|' })
		worstRisk := RiskHighRisk
		worstRule := "exec.shell_chain"
		worstTok := ""
		net := false
		for _, seg := range segs {
			for _, sub := range strings.Split(seg, "&&") {
				stoks, sok := tokenizeSimple(strings.TrimSpace(sub))
				if !sok || len(stoks) == 0 {
					continue
				}
				r, rid, mt, sn, _ := classifySingleTokens(stoks)
				if sn {
					net = true
				}
				if riskRank(r) >= riskRank(worstRisk) {
					worstRisk = r
					worstRule = rid
					worstTok = mt
				}
			}
		}
		if strings.Contains(lowerRaw, "iex") || strings.Contains(lowerRaw, "invoke-expression") || strings.Contains(lowerRaw, "remove-item") {
			worstRisk = RiskDestructive
			worstRule = "exec.destructive_chain"
		}
		if strings.Contains(lowerRaw, "-encodedcommand") || strings.Contains(lowerRaw, " -enc ") {
			cls.HasEncodedCmd = true
		}
		cls.Risk = worstRisk
		cls.RuleID = worstRule
		cls.MatchedToken = worstTok
		cls.HasNetwork = net
	} else {
		r, rid, mt, net, _ := classifySingleTokens(tokens)
		cls.Risk = r
		cls.RuleID = rid
		cls.MatchedToken = mt
		cls.HasNetwork = net
		if cls.HasWriteRedirect && riskRank(cls.Risk) < riskRank(RiskRoutineChange) {
			cls.Risk = RiskRoutineChange
			cls.RuleID = "exec.write_redirect"
		}
	}

	// Heuristic path check escalates to high_risk when touching blacklist or outside whitelist.
	tb, ow := scanHeuristicPaths(tokens, spec.Dir, policy)
	cls.TouchBlacklist = tb
	cls.OutsideWhitelist = ow
	if (tb || ow) && riskRank(cls.Risk) < riskRank(RiskHighRisk) {
		cls.Risk = RiskHighRisk
		if tb {
			cls.RuleID = "exec.touches_sensitive_path"
		} else {
			cls.RuleID = "exec.path_outside_whitelist"
		}
	}

	// AllowGrant only for routine_change (never high_risk or destructive).
	cls.AllowGrant = cls.Risk == RiskRoutineChange

	// Populate plain-language 3 questions.
	if cls.HasNetwork {
		cls.Questions.NetworkEffect = "network_or_remote"
	}
	switch {
	case cls.RuleID == "exec.system_admin" || cls.RuleID == "exec.reg_modify" || cls.RuleID == "exec.reg_delete" || cls.RuleID == "exec.muse_update":
		cls.Questions.ImpactScope = "system_config"
	case cls.OutsideWhitelist || cls.TouchBlacklist:
		cls.Questions.ImpactScope = "outside_project"
	default:
		cls.Questions.ImpactScope = "in_project"
	}
	switch cls.Risk {
	case RiskDestructive:
		cls.Questions.Reversibility = "irreversible"
	case RiskHighRisk, RiskRoutineChange:
		cls.Questions.Reversibility = "partially_reversible"
	default:
		cls.Questions.Reversibility = "reversible"
	}
	return cls
}

// DetectDeclarationContradiction checks for high-confidence contradictions
// between the agent's 4-field statement and objective signals in cls.
// Returns (true, reasonCode) only on clear mismatches to keep false positives low.
func DetectDeclarationContradiction(decl ExecDeclaration, cls ExecClassification) (bool, string) {
	combined := strings.ToLower(decl.Reason + " " + decl.Scope + " " + decl.Risk + " " + decl.Expected)
	claimsReadOnly := strings.Contains(combined, "read-only") ||
		strings.Contains(combined, "read only") ||
		strings.Contains(combined, "no write") ||
		strings.Contains(combined, "no changes") ||
		strings.Contains(combined, "won't modify") ||
		strings.Contains(combined, "does not modify") ||
		strings.Contains(combined, "唯讀") ||
		strings.Contains(combined, "不修改") ||
		strings.Contains(combined, "不會修改") ||
		strings.Contains(combined, "不寫入") ||
		strings.Contains(combined, "純查詢") ||
		strings.Contains(combined, "只讀取")

	claimsLocalOnly := strings.Contains(combined, "local only") ||
		strings.Contains(combined, "local-only") ||
		strings.Contains(combined, "no network") ||
		strings.Contains(combined, "offline") ||
		strings.Contains(combined, "僅本機") ||
		strings.Contains(combined, "不連網") ||
		strings.Contains(combined, "離線")

	claimsInProject := strings.Contains(combined, "only inside project") ||
		strings.Contains(combined, "in project only") ||
		strings.Contains(combined, "專案內") ||
		strings.Contains(combined, "不會動到專案外")

	switch {
	case claimsReadOnly && (cls.Risk == RiskDestructive || cls.HasWriteRedirect):
		return true, "contradiction.readonly_vs_destructive"
	case claimsReadOnly && cls.HasEncodedCmd:
		return true, "contradiction.readonly_vs_encoded"
	case claimsLocalOnly && cls.HasNetwork:
		return true, "contradiction.local_vs_network"
	case claimsInProject && (cls.TouchBlacklist || cls.OutsideWhitelist):
		return true, "contradiction.project_vs_outside"
	case cls.TouchBlacklist && claimsReadOnly:
		return true, "contradiction.readonly_vs_sensitive"
	default:
		return false, ""
	}
}
