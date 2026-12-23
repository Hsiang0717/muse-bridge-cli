package mcp

// Closed Jobs policy schema, validation, and strict argv-only parameter resolver.
// When enabled, agents can only trigger user-defined named job templates via
// muse.job_run (never raw muse.exec / muse.job_start shell commands).

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

const (
	ClosedJobEffectReadOnly = "read_only"
	ClosedJobEffectMutating = "mutating"

	ClosedJobCwdProjectRoot = "project_root"
	ClosedJobCwdParam       = "param"
)

var (
	closedJobNameRE        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	closedJobPlaceholderRE = regexp.MustCompile(`\{\{([a-zA-Z0-9_]+)\}\}`)

	forbiddenShellBinaries = map[string]bool{
		"cmd": true, "sh": true, "bash": true, "zsh": true, "fish": true,
		"dash": true, "ksh": true, "ash": true, "pwsh": true, "powershell": true,
		"wscript": true, "cscript": true, "mshta": true, "osascript": true,
	}
)

// ClosedJobsPolicy restricts execution strictly to user-defined named jobs.
type ClosedJobsPolicy struct {
	Enabled                  bool                         `json:"enabled"`
	DenyRawExec              *bool                        `json:"deny_raw_exec,omitempty"`
	AllowReadOnlyTools       *bool                        `json:"allow_read_only_tools,omitempty"`
	RequireApprovalForWrites *bool                        `json:"require_approval_for_writes,omitempty"`
	DisableGrants            *bool                        `json:"disable_grants,omitempty"`
	DisablePause             *bool                        `json:"disable_pause,omitempty"`
	HerdrControlMode         string                       `json:"herdr_control_mode,omitempty"` // deny (default) | ask
	MaxConcurrentJobs        int                          `json:"max_concurrent_jobs,omitempty"`
	DefaultTimeout           string                       `json:"default_timeout,omitempty"`
	MaxTimeout               string                       `json:"max_timeout,omitempty"`
	RetainDuration           string                       `json:"retain_duration,omitempty"`
	MaxRetained              int                          `json:"max_retained,omitempty"`
	Jobs                     map[string]ClosedJobTemplate `json:"jobs,omitempty"`
}

func (c *ClosedJobsPolicy) IsEnabled() bool { return c != nil && c.Enabled }

func (c *ClosedJobsPolicy) DenyRawExecEffective() bool {
	if c == nil || !c.Enabled {
		return false
	}
	if c.DenyRawExec == nil {
		return true
	}
	return *c.DenyRawExec
}

func (c *ClosedJobsPolicy) AllowReadOnlyEffective() bool {
	if c == nil || c.AllowReadOnlyTools == nil {
		return true
	}
	return *c.AllowReadOnlyTools
}

func (c *ClosedJobsPolicy) RequireApprovalForWritesEffective() bool {
	if c == nil || !c.Enabled {
		return false
	}
	if c.RequireApprovalForWrites == nil {
		return true
	}
	return *c.RequireApprovalForWrites
}

func (c *ClosedJobsPolicy) DisableGrantsEffective() bool {
	if c == nil || !c.Enabled {
		return false
	}
	if c.DisableGrants == nil {
		return true
	}
	return *c.DisableGrants
}

func (c *ClosedJobsPolicy) DisablePauseEffective() bool {
	if c == nil || !c.Enabled {
		return false
	}
	if c.DisablePause == nil {
		return true
	}
	return *c.DisablePause
}

func (c *ClosedJobsPolicy) HerdrControlModeEffective() string {
	if c == nil || c.HerdrControlMode == "" {
		return ModeDeny
	}
	return c.HerdrControlMode
}

type ClosedJobTemplate struct {
	Description        string                    `json:"description,omitempty"`
	CwdMode            string                    `json:"cwd_mode,omitempty"` // project_root (default) | param
	CwdParam           string                    `json:"cwd_param,omitempty"`
	Argv               []string                  `json:"argv"`
	EnvAllowlist       []string                  `json:"env_allowlist,omitempty"`
	Effect             string                    `json:"effect"`             // read_only | mutating
	Approval           string                    `json:"approval,omitempty"` // allow | ask | deny
	AllowGrant         *bool                     `json:"allow_grant,omitempty"`
	Timeout            string                    `json:"timeout,omitempty"`
	IdleTimeout        string                    `json:"idle_timeout,omitempty"`
	VerifyBinSHA256    string                    `json:"verify_bin_sha256,omitempty"`
	VerifyScriptSHA256 map[string]string         `json:"verify_script_sha256,omitempty"`
	Params             map[string]ClosedJobParam `json:"params,omitempty"`
}

type ClosedJobParam struct {
	Type                 string   `json:"type"` // string | int | enum | rel_dir | file | dir
	Required             bool     `json:"required,omitempty"`
	Default              string   `json:"default,omitempty"`
	AllowedRoots         []string `json:"allowed_roots,omitempty"`
	AllowedExts          []string `json:"allowed_exts,omitempty"`
	Enum                 []string `json:"enum,omitempty"`
	Pattern              string   `json:"pattern,omitempty"`
	Min                  *int     `json:"min,omitempty"`
	Max                  *int     `json:"max,omitempty"`
	MaxLen               int      `json:"max_len,omitempty"`
	AllowDot             bool     `json:"allow_dot,omitempty"`
	AllowLeadingDash     bool     `json:"allow_leading_dash,omitempty"`
	MustExist            bool     `json:"must_exist,omitempty"`
	RejectSymlinks       bool     `json:"reject_symlinks,omitempty"`
	RejectSensitive      *bool    `json:"reject_sensitive,omitempty"`
	RejectAutoExecConfig bool     `json:"reject_auto_exec_config,omitempty"`
}

var (
	interpreterInlineEvalFlags = map[string]bool{
		"-c": true, "-e": true, "--eval": true, "-r": true,
	}
	knownInterpreterStems = map[string]bool{
		"python": true, "python3": true, "node": true, "ruby": true,
		"perl": true, "uv": true, "go": true, "dotnet": true, "php": true,
	}
	inlineEvalInterpreterStems = map[string]bool{
		"python": true, "python3": true, "node": true, "ruby": true,
		"perl": true, "php": true,
	}
)

func closedJobBinaryStem(bin string) string {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(bin)))
	return strings.TrimSuffix(base, ".exe")
}

func isInterpreterBinary(bin string) bool {
	stem := closedJobBinaryStem(bin)
	if knownInterpreterStems[stem] {
		return true
	}
	return strings.HasPrefix(stem, "python3.") || strings.HasPrefix(stem, "python2.")
}

func isInlineEvalInterpreter(bin string) bool {
	stem := closedJobBinaryStem(bin)
	if inlineEvalInterpreterStems[stem] {
		return true
	}
	return strings.HasPrefix(stem, "python3.") || strings.HasPrefix(stem, "python2.")
}

func isHexSHA256(s string) bool {
	h := strings.TrimSpace(strings.ToLower(s))
	if len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}

func isForbiddenClosedJobBinary(bin string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(bin)))
	if base == "" {
		return true
	}
	ext := filepath.Ext(base)
	if ext == ".bat" || ext == ".cmd" {
		return true
	}
	stem := strings.TrimSuffix(base, ".exe")
	return forbiddenShellBinaries[stem]
}

func isValidClosedJobParamType(t string) bool {
	switch t {
	case "string", "int", "enum", "rel_dir", "file", "dir":
		return true
	default:
		return false
	}
}

// ValidateClosedJobsPolicy validates closed_jobs inside ValidatePolicy.
func ValidateClosedJobsPolicy(
	p *ApprovalPolicy,
	addErr func(code, field string, line int, msg string),
	addWarn func(code, field, msg string),
) {
	cj := p.ClosedJobs
	if cj == nil {
		return
	}
	if cj.HerdrControlMode != "" && cj.HerdrControlMode != ModeDeny && cj.HerdrControlMode != ModeAsk {
		addErr("invalid_herdr_control_mode", "closed_jobs.herdr_control_mode", 0,
			fmt.Sprintf(i18n.T("無效的 herdr_control_mode: %q（允許 deny|ask）"), cj.HerdrControlMode))
	}
	if cj.MaxConcurrentJobs < 0 || cj.MaxConcurrentJobs > 64 {
		addErr("invalid_max_concurrent_jobs", "closed_jobs.max_concurrent_jobs", 0,
			fmt.Sprintf(i18n.T("max_concurrent_jobs 須介於 0–64（收到 %d）"), cj.MaxConcurrentJobs))
	}
	if cj.MaxRetained < 0 || cj.MaxRetained > 1000 {
		addErr("invalid_max_retained", "closed_jobs.max_retained", 0,
			fmt.Sprintf(i18n.T("max_retained 須介於 0–1000（收到 %d）"), cj.MaxRetained))
	}
	if strings.TrimSpace(cj.RetainDuration) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(cj.RetainDuration)); err != nil || d <= 0 || d > 90*24*time.Hour {
			addErr("invalid_ttl", "closed_jobs.retain_duration", 0,
				fmt.Sprintf(i18n.T("closed_jobs.retain_duration 必須是正數且不超過 %s"), 90*24*time.Hour))
		}
	}
	var maxDur time.Duration = MaxJobTimeout
	if strings.TrimSpace(cj.MaxTimeout) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(cj.MaxTimeout))
		if err != nil || d <= 0 || d > MaxJobTimeout {
			addErr("invalid_ttl", "closed_jobs.max_timeout", 0,
				fmt.Sprintf(i18n.T("closed_jobs.max_timeout 必須是正數且不超過 %s"), MaxJobTimeout))
		} else {
			maxDur = d
		}
	}
	if strings.TrimSpace(cj.DefaultTimeout) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(cj.DefaultTimeout))
		if err != nil || d <= 0 || d > maxDur {
			addErr("invalid_ttl", "closed_jobs.default_timeout", 0,
				fmt.Sprintf(i18n.T("closed_jobs.default_timeout 必須是正數且不超過 %s"), maxDur))
		}
	}
	if cj.Enabled {
		for i, cr := range p.CommandRules {
			if cr.Action == ModeAllow {
				addWarn("closed_jobs_ignores_command_allow", fmt.Sprintf("command_rules[%d]", i),
					i18n.T("closed_jobs 啟用時，command_rules 的 allow 規則不會重開原始 exec/job_start"))
			}
		}
		if cj.DisableGrants != nil && !*cj.DisableGrants {
			addWarn("closed_jobs_grants_enabled", "closed_jobs.disable_grants",
				i18n.T("closed_jobs 建議保持 disable_grants=true，避免單次核准擴大為長期放行"))
		}
	}

	for name, tpl := range cj.Jobs {
		field := "closed_jobs.jobs." + name
		if !closedJobNameRE.MatchString(name) {
			addErr("invalid_job_name", field, 0, fmt.Sprintf(i18n.T("非法 job 名稱: %q"), name))
		}
		if len(tpl.Argv) == 0 || strings.TrimSpace(tpl.Argv[0]) == "" {
			addErr("empty_job_argv", field+".argv", 0, i18n.T("closed job 必須定義非空 argv 陣列（禁止 shell 字串）"))
			continue
		}
		if closedJobPlaceholderRE.MatchString(tpl.Argv[0]) {
			addErr("placeholder_in_executable", field+".argv[0]", 0, i18n.T("禁止在執行檔名稱中使用參數佔位符"))
		}
		if isForbiddenClosedJobBinary(tpl.Argv[0]) {
			addErr("forbidden_shell_binary", field+".argv[0]", 0,
				fmt.Sprintf(i18n.T("closed job 禁止直接呼叫 shell 或 .bat/.cmd: %q"), tpl.Argv[0]))
		}
		if tpl.Effect != ClosedJobEffectReadOnly && tpl.Effect != ClosedJobEffectMutating {
			addErr("invalid_job_effect", field+".effect", 0,
				fmt.Sprintf(i18n.T("無效的 job effect: %q（允許 read_only|mutating）"), tpl.Effect))
		}
		if tpl.Approval != "" && !isValidMode(tpl.Approval) {
			addErr("invalid_mode", field+".approval", 0,
				fmt.Sprintf(i18n.T("無效的模式 %s=%q（允許 allow|ask|deny）"), field+".approval", tpl.Approval))
		}
		if tpl.Effect == ClosedJobEffectMutating && tpl.Approval == ModeAllow && cj.RequireApprovalForWritesEffective() {
			addErr("mutating_job_allow_forbidden", field+".approval", 0,
				i18n.T("狀態變更（mutating）job 在 require_approval_for_writes 啟用時不得設為 allow"))
		}
		if tpl.AllowGrant != nil && *tpl.AllowGrant && cj.DisableGrantsEffective() {
			addErr("job_grant_forbidden", field+".allow_grant", 0,
				i18n.T("disable_grants 啟用時，job 不得開啟 allow_grant"))
		}
		cwdMode := tpl.CwdMode
		if cwdMode == "" {
			cwdMode = ClosedJobCwdProjectRoot
		}
		if cwdMode != ClosedJobCwdProjectRoot && cwdMode != ClosedJobCwdParam {
			addErr("invalid_cwd_mode", field+".cwd_mode", 0,
				fmt.Sprintf(i18n.T("無效的 cwd_mode: %q（允許 project_root|param）"), cwdMode))
		}
		if cwdMode == ClosedJobCwdParam {
			if _, ok := tpl.Params[tpl.CwdParam]; !ok {
				addErr("missing_cwd_param", field+".cwd_param", 0,
					fmt.Sprintf(i18n.T("cwd_param %q 未在 params 中定義"), tpl.CwdParam))
			}
		}
		if strings.TrimSpace(tpl.Timeout) != "" {
			if d, err := time.ParseDuration(strings.TrimSpace(tpl.Timeout)); err != nil || d <= 0 || d > maxDur {
				addErr("invalid_ttl", field+".timeout", 0,
					fmt.Sprintf(i18n.T("%s 必須是正數且不超過 %s"), field+".timeout", maxDur))
			}
		}
		if strings.TrimSpace(tpl.IdleTimeout) != "" {
			if d, err := time.ParseDuration(strings.TrimSpace(tpl.IdleTimeout)); err != nil || d <= 0 || d > maxDur {
				addErr("invalid_ttl", field+".idle_timeout", 0,
					fmt.Sprintf(i18n.T("%s 必須是正數且不超過 %s"), field+".idle_timeout", maxDur))
			}
		}
		for i, a := range tpl.Argv {
			if i == 0 {
				continue
			}
			for _, m := range closedJobPlaceholderRE.FindAllStringSubmatch(a, -1) {
				pn := m[1]
				if _, ok := tpl.Params[pn]; !ok {
					addErr("unknown_job_param", field+".argv", 0,
						fmt.Sprintf(i18n.T("argv 引用未定義的參數 {{%s}}"), pn))
				}
				// Disallow placing a variable placeholder directly inside a flag name (e.g. --{{flag}}).
				if strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
					addErr("placeholder_in_flag", field+".argv", 0,
						fmt.Sprintf(i18n.T("禁止將參數 {{%s}} 放在旗標名稱位置: %q"), pn, a))
				}
			}
		}
		for pName, spec := range tpl.Params {
			pf := field + ".params." + pName
			if !isValidClosedJobParamType(spec.Type) {
				addErr("invalid_param_type", pf+".type", 0,
					fmt.Sprintf(i18n.T("無效的參數型別 %q（允許 string|int|enum|rel_dir|file|dir）"), spec.Type))
			}
			if spec.Pattern != "" {
				if _, err := regexp.Compile(spec.Pattern); err != nil {
					addErr("invalid_regex", pf+".pattern", 0, fmt.Sprintf(i18n.T("regex 編譯失敗: %s"), err.Error()))
				}
			}
			if spec.Type == "enum" && len(spec.Enum) == 0 {
				addErr("empty_enum", pf+".enum", 0, i18n.T("enum 參數必須列出至少一個允許值"))
			}
		}
		if isInlineEvalInterpreter(tpl.Argv[0]) {
			for _, a := range tpl.Argv[1:] {
				if interpreterInlineEvalFlags[strings.ToLower(strings.TrimSpace(a))] {
					addErr("forbidden_interpreter_eval", field+".argv", 0,
						fmt.Sprintf(i18n.T("closed job 禁止透過直譯器內聯執行旗標 %q"), a))
					break
				}
			}
		}
		if isInterpreterBinary(tpl.Argv[0]) && len(tpl.VerifyScriptSHA256) == 0 {
			addWarn("closed_job_interpreter_unpinned", field+".argv[0]",
				i18n.T("直譯器型 closed job 建議設定 verify_script_sha256 以防止腳本被竄改"))
		}
		if strings.TrimSpace(tpl.VerifyBinSHA256) != "" && !isHexSHA256(tpl.VerifyBinSHA256) {
			addErr("invalid_bin_sha256", field+".verify_bin_sha256", 0,
				i18n.T("verify_bin_sha256 必須是 64 字元 SHA-256 hex"))
		}
		for scriptPath, hash := range tpl.VerifyScriptSHA256 {
			if !isHexSHA256(hash) {
				addErr("invalid_script_sha256", field+".verify_script_sha256."+scriptPath, 0,
					i18n.T("verify_script_sha256 必須是 64 字元 SHA-256 hex"))
			}
		}
	}
}

// ClosedJobTemplateSummary is a sanitized template listing safe to return to MCP.
type ClosedJobTemplateSummary struct {
	Name        string                    `json:"name"`
	Description string                    `json:"description,omitempty"`
	Effect      string                    `json:"effect"`
	Approval    string                    `json:"approval"`
	Timeout     string                    `json:"timeout,omitempty"`
	Params      map[string]ClosedJobParam `json:"params,omitempty"`
}

func ListClosedJobTemplates(p ApprovalPolicy) []ClosedJobTemplateSummary {
	if p.ClosedJobs == nil || !p.ClosedJobs.Enabled {
		return []ClosedJobTemplateSummary{}
	}
	names := make([]string, 0, len(p.ClosedJobs.Jobs))
	for n := range p.ClosedJobs.Jobs {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]ClosedJobTemplateSummary, 0, len(names))
	for _, n := range names {
		tpl := p.ClosedJobs.Jobs[n]
		appr := tpl.Approval
		if appr == "" {
			if tpl.Effect == ClosedJobEffectMutating {
				appr = ModeAsk
			} else {
				appr = ModeAllow
			}
		}
		if tpl.Effect == ClosedJobEffectMutating && p.ClosedJobs.RequireApprovalForWritesEffective() && appr == ModeAllow {
			appr = ModeAsk
		}
		out = append(out, ClosedJobTemplateSummary{
			Name:        n,
			Description: tpl.Description,
			Effect:      tpl.Effect,
			Approval:    appr,
			Timeout:     tpl.Timeout,
			Params:      tpl.Params,
		})
	}
	return out
}

type ResolvedClosedJob struct {
	Name        string
	Template    ClosedJobTemplate
	Params      map[string]string
	Argv        []string
	Cwd         string
	Env         []string
	Timeout     time.Duration
	IdleTimeout time.Duration
	Approval    string
	AllowGrant  bool
}

func expandProjectRootPlaceholder(raw, projectRoot string) string {
	return strings.ReplaceAll(raw, "${PROJECT_ROOT}", projectRoot)
}

func filterEnvAllowlist(base, allow []string) []string {
	if len(allow) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	for _, k := range allow {
		allowed[strings.ToUpper(strings.TrimSpace(k))] = true
	}
	var out []string
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok && allowed[strings.ToUpper(k)] {
			out = append(out, kv)
		}
	}
	return out
}

func rejectSymlinksUnderRoot(rootDir, candidate string) error {
	normRoot, err := cfg.NormalizePath(rootDir)
	if err != nil {
		normRoot = filepath.Clean(rootDir)
	}
	normCand, err := cfg.NormalizePath(candidate)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(normRoot, normCand)
	if err != nil || rel == "." {
		return nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}
	cur := normRoot
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if info, lerr := os.Lstat(cur); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink paths are rejected: %q", cur)
		}
	}
	return nil
}

func resolveAndValidateClosedJobPath(projectRoot, raw string, spec ClosedJobParam) (string, error) {
	if strings.HasPrefix(raw, "-") {
		return "", fmt.Errorf("path parameter must not start with '-' (argument injection rejected)")
	}
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("path parameter contains NUL byte")
	}
	if !spec.AllowDot && (raw == "." || raw == "..") {
		return "", fmt.Errorf("path %q is not allowed", raw)
	}
	if spec.Type == "rel_dir" {
		if filepath.IsAbs(raw) {
			return "", fmt.Errorf("rel_dir parameter must be relative: %q", raw)
		}
		cleaned := filepath.Clean(raw)
		if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("rel_dir escapes project root: %q", raw)
		}
	}
	var full string
	if len(spec.AllowedRoots) > 0 && spec.Type != "rel_dir" {
		candidate := raw
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(projectRoot, raw)
		}
		normCand, nerr := cfg.NormalizePath(candidate)
		if nerr != nil {
			return "", fmt.Errorf("invalid path %q: %w", raw, nerr)
		}
		canonCand, cerr := cfg.CanonicalizePath(normCand)
		if cerr != nil {
			return "", fmt.Errorf("path escapes allowed_roots: %q", raw)
		}
		matchedRoot := ""
		matchedNormRoot := ""
		for _, ar := range spec.AllowedRoots {
			expanded := expandProjectRootPlaceholder(ar, projectRoot)
			normAR, naerr := cfg.NormalizePath(expanded)
			if naerr != nil {
				normAR = filepath.Clean(expanded)
			}
			canonAR, caerr := cfg.CanonicalizePath(expanded)
			if caerr != nil {
				continue
			}
			if cfg.IsWithinRoot(canonAR, canonCand) {
				matchedRoot = canonAR
				matchedNormRoot = normAR
				break
			}
		}
		if matchedRoot == "" {
			return "", fmt.Errorf("path %q is outside allowed_roots for this job", raw)
		}
		if spec.RejectSymlinks {
			if cfg.IsWithinRoot(matchedNormRoot, normCand) {
				if err := rejectSymlinksUnderRoot(matchedNormRoot, normCand); err != nil {
					return "", err
				}
			} else if err := rejectSymlinksUnderRoot(matchedRoot, normCand); err != nil {
				return "", err
			}
		}
		full = canonCand
	} else {
		candidate := raw
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(projectRoot, raw)
		}
		if spec.RejectSymlinks {
			if err := rejectSymlinksUnderRoot(projectRoot, candidate); err != nil {
				return "", err
			}
		}
		var err error
		full, err = ResolveInRoot(projectRoot, raw)
		if err != nil {
			return "", err
		}
		if len(spec.AllowedRoots) > 0 {
			inAllowed := false
			for _, ar := range spec.AllowedRoots {
				expanded := expandProjectRootPlaceholder(ar, projectRoot)
				canonAR, aerr := cfg.CanonicalizePath(expanded)
				if aerr != nil {
					continue
				}
				if cfg.IsWithinRoot(canonAR, full) {
					inAllowed = true
					break
				}
			}
			if !inAllowed {
				return "", fmt.Errorf("path %q is outside allowed_roots for this job", raw)
			}
		}
	}
	rejectSensitive := true
	if spec.RejectSensitive != nil {
		rejectSensitive = *spec.RejectSensitive
	}
	if cfg.IsHardBlockedControlOrTokenPath(raw) || cfg.IsHardBlockedControlOrTokenPath(full) {
		return "", fmt.Errorf("path %q targets a protected control/token file", raw)
	}
	if rejectSensitive && (cfg.IsSensitivePath(raw) || cfg.IsSensitivePath(full)) {
		return "", fmt.Errorf("path %q targets a sensitive file", raw)
	}
	if spec.RejectAutoExecConfig && (cfg.IsAutoExecConfigPath(raw) || cfg.IsAutoExecConfigPath(full)) {
		return "", fmt.Errorf("path %q targets an auto-exec/hook configuration file", raw)
	}
	if len(spec.AllowedExts) > 0 {
		ext := strings.ToLower(filepath.Ext(full))
		ok := false
		for _, ae := range spec.AllowedExts {
			if ext == strings.ToLower(strings.TrimSpace(ae)) {
				ok = true
				break
			}
		}
		if !ok {
			return "", fmt.Errorf("file extension %q is not in allowed_exts %v", ext, spec.AllowedExts)
		}
	}
	if spec.MustExist {
		info, serr := os.Stat(full)
		if serr != nil {
			return "", fmt.Errorf("path does not exist: %q", raw)
		}
		if (spec.Type == "dir" || spec.Type == "rel_dir") && !info.IsDir() {
			return "", fmt.Errorf("path is not a directory: %q", raw)
		}
		if spec.Type == "file" && info.IsDir() {
			return "", fmt.Errorf("path is a directory, expected file: %q", raw)
		}
	}
	if spec.Type == "rel_dir" {
		rel, rerr := filepath.Rel(projectRoot, full)
		if rerr != nil {
			return "", rerr
		}
		return filepath.ToSlash(rel), nil
	}
	return full, nil
}

// ResolveClosedJob strictly validates a named closed job request and builds
// an argv-only execution spec ready for ApprovalGate and JobManager.
func ResolveClosedJob(p ApprovalPolicy, projectRoot, name string, rawParams map[string]any) (ResolvedClosedJob, error) {
	if p.ClosedJobs == nil || !p.ClosedJobs.Enabled {
		return ResolvedClosedJob{}, fmt.Errorf("closed jobs mode is not enabled")
	}
	name = strings.TrimSpace(name)
	if !closedJobNameRE.MatchString(name) {
		return ResolvedClosedJob{}, fmt.Errorf("invalid job name: %q", name)
	}
	tpl, ok := p.ClosedJobs.Jobs[name]
	if !ok {
		return ResolvedClosedJob{}, fmt.Errorf("unknown closed job template: %q", name)
	}
	if len(tpl.Argv) == 0 || isForbiddenClosedJobBinary(tpl.Argv[0]) {
		return ResolvedClosedJob{}, fmt.Errorf("closed job template %q has invalid executable", name)
	}

	// Reject unexpected parameters.
	for k := range rawParams {
		if _, defined := tpl.Params[k]; !defined {
			return ResolvedClosedJob{}, fmt.Errorf("unknown parameter %q for job %q", k, name)
		}
	}

	resolvedParams := make(map[string]string, len(tpl.Params))
	for pName, spec := range tpl.Params {
		val := ""
		if raw, exists := rawParams[pName]; exists && raw != nil {
			switch v := raw.(type) {
			case string:
				val = v
			case float64:
				if spec.Type == "int" {
					if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
						return ResolvedClosedJob{}, fmt.Errorf("parameter %q must be an integer (got %v)", pName, v)
					}
					if v < float64(math.MinInt) || v > float64(math.MaxInt) {
						return ResolvedClosedJob{}, fmt.Errorf("parameter %q integer out of range", pName)
					}
					val = strconv.Itoa(int(v))
				} else {
					return ResolvedClosedJob{}, fmt.Errorf("parameter %q must be a string", pName)
				}
			default:
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q has unsupported type", pName)
			}
		} else if spec.Default != "" {
			val = spec.Default
		} else if spec.Required {
			return ResolvedClosedJob{}, fmt.Errorf("missing required parameter %q for job %q", pName, name)
		} else {
			continue
		}
		if spec.MaxLen > 0 && len(val) > spec.MaxLen {
			return ResolvedClosedJob{}, fmt.Errorf("parameter %q exceeds max_len %d", pName, spec.MaxLen)
		}
		if strings.ContainsRune(val, 0) {
			return ResolvedClosedJob{}, fmt.Errorf("parameter %q contains NUL byte", pName)
		}
		if spec.Pattern != "" {
			re, rerr := regexp.Compile(spec.Pattern)
			if rerr != nil || !re.MatchString(val) {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q does not match required pattern", pName)
			}
		}
		switch spec.Type {
		case "string":
			if !spec.AllowLeadingDash && strings.HasPrefix(val, "-") {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q must not start with '-' (argument injection rejected)", pName)
			}
		case "int":
			n, err := strconv.Atoi(val)
			if err != nil {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q must be an integer", pName)
			}
			if spec.Min != nil && n < *spec.Min {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q must be >= %d", pName, *spec.Min)
			}
			if spec.Max != nil && n > *spec.Max {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q must be <= %d", pName, *spec.Max)
			}
		case "enum":
			found := false
			for _, e := range spec.Enum {
				if val == e {
					found = true
					break
				}
			}
			if !found {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q value %q not in allowed enum", pName, val)
			}
		case "rel_dir", "file", "dir":
			normVal, err := resolveAndValidateClosedJobPath(projectRoot, val, spec)
			if err != nil {
				return ResolvedClosedJob{}, fmt.Errorf("parameter %q: %w", pName, err)
			}
			val = normVal
		default:
			return ResolvedClosedJob{}, fmt.Errorf("unsupported parameter type %q", spec.Type)
		}
		resolvedParams[pName] = val
	}

	// Substitute placeholders safely element-by-element (never via shell).
	// Unset optional parameters represented as standalone "{{param}}" or
	// "--flag={{param}}" are omitted rather than injecting empty strings.
	argv := make([]string, 0, len(tpl.Argv))
	for i, elem := range tpl.Argv {
		if i == 0 {
			argv = append(argv, elem)
			continue
		}
		matches := closedJobPlaceholderRE.FindAllStringSubmatch(elem, -1)
		if len(matches) == 1 {
			pn := matches[0][1]
			if _, present := resolvedParams[pn]; !present {
				if elem == matches[0][0] {
					continue
				}
				if strings.HasPrefix(elem, "-") {
					if eq := strings.IndexByte(elem, '='); eq > 0 && elem[eq+1:] == matches[0][0] {
						continue
					}
				}
			}
		}
		replaced := closedJobPlaceholderRE.ReplaceAllStringFunc(elem, func(m string) string {
			sub := closedJobPlaceholderRE.FindStringSubmatch(m)
			if len(sub) == 2 {
				return resolvedParams[sub[1]]
			}
			return m
		})
		argv = append(argv, replaced)
	}
	if err := validateArgvSafety(argv); err != nil {
		return ResolvedClosedJob{}, err
	}

	// Pin argv[0] to an absolute path when resolvable, and verify its SHA-256
	// when verify_bin_sha256 is configured (fail-closed).
	binPath := argv[0]
	if !filepath.IsAbs(binPath) {
		if found, lerr := exec.LookPath(binPath); lerr == nil {
			binPath = found
		} else if strings.TrimSpace(tpl.VerifyBinSHA256) != "" {
			return ResolvedClosedJob{}, fmt.Errorf("verify_bin_sha256: executable %q not found: %w", argv[0], lerr)
		}
	}
	if abs, aerr := filepath.Abs(binPath); aerr == nil && filepath.IsAbs(binPath) {
		binPath = abs
	}
	if filepath.IsAbs(binPath) {
		argv[0] = binPath
	}
	if wantBinHash := strings.TrimSpace(tpl.VerifyBinSHA256); wantBinHash != "" {
		binData, rerr := os.ReadFile(binPath)
		if rerr != nil {
			return ResolvedClosedJob{}, fmt.Errorf("verify_bin_sha256 read %q: %w", binPath, rerr)
		}
		sum := sha256.Sum256(binData)
		gotHash := hex.EncodeToString(sum[:])
		if !strings.EqualFold(gotHash, wantBinHash) {
			return ResolvedClosedJob{}, fmt.Errorf("verify_bin_sha256 mismatch for %q (expected %s, got %s)", binPath, wantBinHash, gotHash)
		}
	}

	// Verify pinned script SHA-256 hashes right before execution (fail-closed).
	for relScript, wantHash := range tpl.VerifyScriptSHA256 {
		fullScript, err := ResolveInRoot(projectRoot, relScript)
		if err != nil {
			return ResolvedClosedJob{}, fmt.Errorf("verify_script_sha256 %q: %w", relScript, err)
		}
		data, err := os.ReadFile(fullScript)
		if err != nil {
			return ResolvedClosedJob{}, fmt.Errorf("verify_script_sha256 read %q: %w", relScript, err)
		}
		sum := sha256.Sum256(data)
		gotHash := hex.EncodeToString(sum[:])
		if !strings.EqualFold(gotHash, strings.TrimSpace(wantHash)) {
			return ResolvedClosedJob{}, fmt.Errorf("verify_script_sha256 mismatch for %q (expected %s, got %s)", relScript, wantHash, gotHash)
		}
	}

	cwd := projectRoot
	if tpl.CwdMode == ClosedJobCwdParam && tpl.CwdParam != "" {
		if pVal, ok := resolvedParams[tpl.CwdParam]; ok && pVal != "" {
			if filepath.IsAbs(pVal) {
				cwd = pVal
			} else {
				cwd = filepath.Join(projectRoot, pVal)
			}
		}
	}

	maxTimeout := parseDurOr(p.ClosedJobs.MaxTimeout, MaxJobTimeout)
	timeout := parseDurOr(tpl.Timeout, parseDurOr(p.ClosedJobs.DefaultTimeout, DefaultJobTimeout))
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	idleTimeout := parseDurOr(tpl.IdleTimeout, 0)
	if idleTimeout > maxTimeout {
		idleTimeout = maxTimeout
	}

	appr := tpl.Approval
	if appr == "" {
		if tpl.Effect == ClosedJobEffectMutating {
			appr = ModeAsk
		} else {
			appr = ModeAllow
		}
	}
	if tpl.Effect == ClosedJobEffectMutating && p.ClosedJobs.RequireApprovalForWritesEffective() && appr == ModeAllow {
		appr = ModeAsk
	}
	allowGrant := false
	if tpl.AllowGrant != nil && *tpl.AllowGrant && !p.ClosedJobs.DisableGrantsEffective() && tpl.Effect != ClosedJobEffectMutating {
		allowGrant = true
	}

	return ResolvedClosedJob{
		Name:        name,
		Template:    tpl,
		Params:      resolvedParams,
		Argv:        argv,
		Cwd:         cwd,
		Env:         filterEnvAllowlist(os.Environ(), tpl.EnvAllowlist),
		Timeout:     timeout,
		IdleTimeout: idleTimeout,
		Approval:    appr,
		AllowGrant:  allowGrant,
	}, nil
}
