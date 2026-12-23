package mcp

// Approval Gate policy schema, single-source ValidatePolicy core (shared by
// daemon load, TUI /approvals save, and `muse approvals lint|diff|trust`),
// BOM/CRLF-normalized baseline SHA-256 integrity checking, and policy diffing.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

const (
	ApprovalPolicyFileName   = "approval-policy.json"
	ApprovalBaselineFileName = "approval-policy.sha256"

	ModeAllow = "allow"
	ModeAsk   = "ask"
	ModeDeny  = "deny"

	ExposureExposed = "exposed"
	ExposureHidden  = "hidden"

	ProfileCautious = "cautious"
	ProfileBalanced = "balanced"
	ProfileSmooth   = "smooth"

	ExplainBrief    = "brief"
	ExplainStandard = "standard"
	ExplainDetailed = "detailed"

	MaxPendingTTL = time.Hour
	MaxExecTTL    = 30 * time.Minute
	MaxGrantTTL   = 24 * time.Hour
)

// AllMCPTools lists every tool exposed by internal/mcp/tools.go:ToolDefs().
var AllMCPTools = []string{
	"muse.read",
	"muse.edit",
	"muse.write",
	"muse.exec",
	"muse.job_start",
	"muse.job",
	"muse.job_templates",
	"muse.job_draft",
	"muse.job_run",
	"muse.batch",
	"herdr.hc",
}

func isKnownMCPTool(name string) bool {
	for _, t := range AllMCPTools {
		if t == name {
			return true
		}
	}
	return false
}

func legacyMergedToolReplacement(name string) string {
	switch name {
	case "muse.job_list", "muse.job_status", "muse.job_read", "muse.job_kill":
		return "muse.job"
	case "muse.job_draft_get", "muse.job_draft_set":
		return "muse.job_draft"
	default:
		return ""
	}
}

type ApprovalPolicy struct {
	Version                   int                       `json:"version"`
	Profile                   string                    `json:"profile"`
	Defaults                  PolicyDefaults            `json:"defaults"`
	UnlistedDirectoryDefaults DirectoryPerms            `json:"unlisted_directory_defaults"`
	Categories                PolicyCategories          `json:"categories"`
	AutoExecConfigWriteMode   string                    `json:"auto_exec_config_write_mode"`
	Directories               []DirectoryRule           `json:"directories"`
	Tools                     map[string]ToolOverride   `json:"tools,omitempty"`
	CommandRules              []CommandPatternRule      `json:"command_rules,omitempty"`
	ClosedJobs                *ClosedJobsPolicy         `json:"closed_jobs,omitempty"`
}

type PolicyDefaults struct {
	PendingTTL      string   `json:"pending_ttl"`
	ExecTTL         string   `json:"exec_ttl"`
	GrantTTLPresets []string `json:"grant_ttl_presets"`
	DefaultGrantTTL string   `json:"default_grant_ttl"`
	PauseAutoResume string   `json:"pause_auto_resume"`
	ExplainLevel    string   `json:"explain_level"`
	AuditAllow      bool     `json:"audit_allow"`
	PendingLimit    int      `json:"pending_limit"`
}

type DirectoryPerms struct {
	Read    string `json:"read"`
	Write   string `json:"write"`
	ExecCwd string `json:"exec_cwd"`
}

type DirectoryRule struct {
	Path    string `json:"path"`
	Read    string `json:"read"`
	Write   string `json:"write"`
	ExecCwd string `json:"exec_cwd"`
}

type PolicyCategories struct {
	Read    string            `json:"read"`
	JobRead string            `json:"job_read"`
	Write   string            `json:"write"`
	Exec    ExecCategoryModes `json:"exec"`
	Job     string            `json:"job"`
	Herdr   HerdrCategoryMode `json:"herdr"`
}

type ExecCategoryModes struct {
	Safe          string `json:"safe"`
	Normal        string `json:"normal"`
	RoutineChange string `json:"routine_change"`
	HighRisk      string `json:"high_risk"`
	Destructive   string `json:"destructive"`
}

type HerdrCategoryMode struct {
	ReadOnly string `json:"read_only"`
	Default  string `json:"default"`
}

type ToolOverride struct {
	Mode            string `json:"mode,omitempty"`
	Exposure        string `json:"exposure,omitempty"`
	PendingTTL      string `json:"pending_ttl,omitempty"`
	ExecTTL         string `json:"exec_ttl,omitempty"`
	AllowGrant      *bool  `json:"allow_grant,omitempty"`
	MaxGrantTTL     string `json:"max_grant_ttl,omitempty"`
	AllowPersistent *bool  `json:"allow_persistent,omitempty"`
}

type CommandPatternRule struct {
	Action  string `json:"action"`            // allow|ask|deny
	Match   string `json:"match"`             // regex|prefix
	Pattern string `json:"pattern"`
	Note    string `json:"note,omitempty"`
}

func boolPtr(b bool) *bool { return &b }

// DefaultApprovalPolicy builds the v1 balanced default policy, auto-seeding
// directories from the user's registered projects (cfg.Projects + current).
func DefaultApprovalPolicy(projects []cfg.Project, current string) ApprovalPolicy {
	var dirs []DirectoryRule
	seen := map[string]bool{}
	addDir := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		canon, err := cfg.CanonicalizePath(p)
		if err != nil {
			return
		}
		key := canon
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		dirs = append(dirs, DirectoryRule{
			Path:    canon,
			Read:    ModeAllow,
			Write:   ModeAllow,
			ExecCwd: ModeAllow,
		})
	}
	for _, pr := range projects {
		addDir(pr.Path)
	}
	addDir(current)
	if dirs == nil {
		dirs = []DirectoryRule{}
	}
	return ApprovalPolicy{
		Version: 1,
		Profile: ProfileBalanced,
		Defaults: PolicyDefaults{
			PendingTTL:      "10m",
			ExecTTL:         "5m",
			GrantTTLPresets: []string{"15m", "1h", "4h"},
			DefaultGrantTTL: "1h",
			PauseAutoResume: "30m",
			ExplainLevel:    ExplainStandard,
			AuditAllow:      false,
			PendingLimit:    20,
		},
		UnlistedDirectoryDefaults: DirectoryPerms{
			Read:    ModeAsk,
			Write:   ModeDeny,
			ExecCwd: ModeDeny,
		},
		Categories: PolicyCategories{
			Read:    ModeAllow,
			JobRead: ModeAllow,
			Write:   ModeAllow,
			Exec: ExecCategoryModes{
				Safe:          ModeAllow,
				Normal:        ModeAllow,
				RoutineChange: ModeAsk,
				HighRisk:      ModeAsk,
				Destructive:   ModeAsk,
			},
			Job: ModeAsk,
			Herdr: HerdrCategoryMode{
				ReadOnly: ModeAllow,
				Default:  ModeAsk,
			},
		},
		AutoExecConfigWriteMode: ModeAsk,
		Directories:             dirs,
		Tools: map[string]ToolOverride{
			"muse.job_start": {
				Mode:            ModeAsk,
				AllowGrant:      boolPtr(false),
				AllowPersistent: boolPtr(false),
			},
			"muse.job": {
				PendingTTL:      "2m",
				ExecTTL:         "1m",
				AllowGrant:      boolPtr(false),
				AllowPersistent: boolPtr(false),
			},
			"herdr.hc": {
				PendingTTL:      "2m",
				ExecTTL:         "1m",
				AllowGrant:      boolPtr(false),
				AllowPersistent: boolPtr(false),
			},
		},
	}
}

// NormalizePolicyBytes strips a UTF-8 BOM and converts CRLF/CR to LF before hashing.
func NormalizePolicyBytes(raw []byte) []byte {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	raw = bytes.ReplaceAll(raw, []byte("\r"), []byte("\n"))
	return raw
}

// PolicySHA256 returns the lowercase SHA-256 hex digest of normalized policy bytes.
func PolicySHA256(raw []byte) string {
	sum := sha256.Sum256(NormalizePolicyBytes(raw))
	return hex.EncodeToString(sum[:])
}

type PolicyIssue struct {
	Severity string `json:"severity"` // "error" | "warning"
	Code     string `json:"code"`
	Field    string `json:"field,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

type ValidatePolicyOpts struct {
	CheckFilesystem bool
}

type PolicyValidationResult struct {
	Policy *ApprovalPolicy `json:"-"`
	Issues []PolicyIssue   `json:"issues"`
}

func (r PolicyValidationResult) HasErrors() bool {
	for _, it := range r.Issues {
		if it.Severity == "error" {
			return true
		}
	}
	return false
}

func (r PolicyValidationResult) HasWarnings() bool {
	for _, it := range r.Issues {
		if it.Severity == "warning" {
			return true
		}
	}
	return false
}

func isValidMode(m string) bool {
	return m == ModeAllow || m == ModeAsk || m == ModeDeny
}

func lineFromOffset(data []byte, off int64) int {
	if off <= 0 {
		return 1
	}
	if int(off) > len(data) {
		off = int64(len(data))
	}
	return bytes.Count(data[:off], []byte("\n")) + 1
}

func isOverlyBroadRegex(pat string) bool {
	p := strings.TrimSpace(pat)
	switch p {
	case ".*", ".+", "^.*$", "^.+$", "(.*)", "(.+)", "":
		return true
	}
	return false
}

func hasWindows83Segment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '\\' || r == '/' }) {
		if strings.Contains(seg, "~") {
			return true
		}
	}
	return false
}

// ValidatePolicy is the single validation core shared by daemon load, TUI save,
// and `muse approvals lint|diff|trust`. It enforces DisallowUnknownFields,
// schema/TTL bounds, hard-blacklist protection, and emits non-fatal warnings.
func ValidatePolicy(raw []byte, opts ValidatePolicyOpts) PolicyValidationResult {
	var res PolicyValidationResult
	addErr := func(code, field string, line int, msg string) {
		res.Issues = append(res.Issues, PolicyIssue{Severity: "error", Code: code, Field: field, Line: line, Message: msg})
	}
	addWarn := func(code, field, msg string) {
		res.Issues = append(res.Issues, PolicyIssue{Severity: "warning", Code: code, Field: field, Message: msg})
	}

	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		addWarn("utf8_bom", "$", i18n.T("偵測到 UTF-8 BOM（計算雜湊時會自動正規化）"))
	}
	norm := NormalizePolicyBytes(raw)
	if len(bytes.TrimSpace(norm)) == 0 {
		addErr("empty_policy", "$", 1, i18n.T("政策檔內容是空的"))
		return res
	}

	var p ApprovalPolicy
	dec := json.NewDecoder(bytes.NewReader(norm))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			ln := lineFromOffset(norm, syn.Offset)
			addErr("json_syntax", "$", ln, fmt.Sprintf(i18n.T("JSON 語法錯誤（第 %d 行）: %s"), ln, err.Error()))
		} else if strings.Contains(err.Error(), "unknown field") {
			addErr("unknown_field", "$", 0, fmt.Sprintf(i18n.T("不認識的設定欄位（可能拼錯鍵名）: %s"), err.Error()))
		} else {
			addErr("json_decode", "$", 0, fmt.Sprintf(i18n.T("政策檔解析失敗: %s"), err.Error()))
		}
		return res
	}
	// Reject trailing garbage after JSON object.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		addErr("json_trailing", "$", 0, i18n.T("JSON 結尾有多餘內容"))
		return res
	}

	if p.Version != 1 {
		addErr("invalid_version", "version", 0, fmt.Sprintf(i18n.T("不支援的 version: %d（目前僅支援 1）"), p.Version))
	}
	switch p.Profile {
	case ProfileCautious, ProfileBalanced, ProfileSmooth:
	default:
		addErr("invalid_profile", "profile", 0, fmt.Sprintf(i18n.T("無效的 profile: %q（允許 cautious|balanced|smooth）"), p.Profile))
	}

	validateTTL := func(field, val string, maxDur time.Duration, required bool) time.Duration {
		v := strings.TrimSpace(val)
		if v == "" {
			if required {
				addErr("invalid_ttl", field, 0, fmt.Sprintf(i18n.T("%s 不可為空"), field))
			}
			return 0
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			addErr("invalid_ttl", field, 0, fmt.Sprintf(i18n.T("%s 必須是正數時間長度（例如 10m、1h），收到 %q"), field, val))
			return 0
		}
		if d > maxDur {
			addErr("ttl_exceeds_max", field, 0, fmt.Sprintf(i18n.T("%s (%s) 超過上限 %s"), field, d, maxDur))
			return 0
		}
		return d
	}

	validateTTL("defaults.pending_ttl", p.Defaults.PendingTTL, MaxPendingTTL, true)
	validateTTL("defaults.exec_ttl", p.Defaults.ExecTTL, MaxExecTTL, true)
	validateTTL("defaults.default_grant_ttl", p.Defaults.DefaultGrantTTL, MaxGrantTTL, true)
	validateTTL("defaults.pause_auto_resume", p.Defaults.PauseAutoResume, 4*time.Hour, true)
	for i, preset := range p.Defaults.GrantTTLPresets {
		validateTTL(fmt.Sprintf("defaults.grant_ttl_presets[%d]", i), preset, MaxGrantTTL, true)
	}
	switch p.Defaults.ExplainLevel {
	case ExplainBrief, ExplainStandard, ExplainDetailed:
	default:
		addErr("invalid_explain_level", "defaults.explain_level", 0, fmt.Sprintf(i18n.T("無效的 explain_level: %q"), p.Defaults.ExplainLevel))
	}
	if p.Defaults.PendingLimit < 1 || p.Defaults.PendingLimit > 100 {
		addErr("invalid_pending_limit", "defaults.pending_limit", 0, fmt.Sprintf(i18n.T("pending_limit 須介於 1–100（收到 %d）"), p.Defaults.PendingLimit))
	}

	checkMode := func(field, m string) {
		if !isValidMode(m) {
			addErr("invalid_mode", field, 0, fmt.Sprintf(i18n.T("無效的模式 %s=%q（允許 allow|ask|deny）"), field, m))
		}
	}

	checkMode("unlisted_directory_defaults.read", p.UnlistedDirectoryDefaults.Read)
	checkMode("unlisted_directory_defaults.write", p.UnlistedDirectoryDefaults.Write)
	checkMode("unlisted_directory_defaults.exec_cwd", p.UnlistedDirectoryDefaults.ExecCwd)

	checkMode("categories.read", p.Categories.Read)
	checkMode("categories.job_read", p.Categories.JobRead)
	checkMode("categories.write", p.Categories.Write)
	checkMode("categories.exec.safe", p.Categories.Exec.Safe)
	checkMode("categories.exec.normal", p.Categories.Exec.Normal)
	checkMode("categories.exec.routine_change", p.Categories.Exec.RoutineChange)
	checkMode("categories.exec.high_risk", p.Categories.Exec.HighRisk)
	checkMode("categories.exec.destructive", p.Categories.Exec.Destructive)
	checkMode("categories.job", p.Categories.Job)
	checkMode("categories.herdr.read_only", p.Categories.Herdr.ReadOnly)
	checkMode("categories.herdr.default", p.Categories.Herdr.Default)
	checkMode("auto_exec_config_write_mode", p.AutoExecConfigWriteMode)

	if p.Categories.Exec.HighRisk == ModeAllow {
		addWarn("relaxed_high_risk", "categories.exec.high_risk", i18n.T("高風險指令已設為自動允許，建議改回 ask"))
	}
	if p.Categories.Exec.Destructive == ModeAllow {
		addWarn("relaxed_destructive", "categories.exec.destructive", i18n.T("不可復原操作已設為自動允許，風險極高"))
	}
	if p.AutoExecConfigWriteMode == ModeAllow {
		addWarn("relaxed_auto_exec_config", "auto_exec_config_write_mode", i18n.T("自動化設定/Hook 檔已設為允許直接寫入，可能導致間接執行任意程式"))
	}

	seenDirs := map[string]int{}
	validDirCount := 0
	for i, d := range p.Directories {
		field := fmt.Sprintf("directories[%d]", i)
		if strings.TrimSpace(d.Path) == "" {
			addErr("empty_directory", field+".path", 0, i18n.T("目錄路徑不可為空"))
			continue
		}
		if _, err := cfg.NormalizePath(d.Path); err != nil {
			addErr("invalid_directory_path", field+".path", 0, fmt.Sprintf(i18n.T("非法目錄路徑: %s"), err.Error()))
			continue
		}
		if !filepath.IsAbs(d.Path) {
			addErr("relative_directory_path", field+".path", 0, fmt.Sprintf(i18n.T("目錄必須是絕對路徑: %q"), d.Path))
			continue
		}
		if cfg.IsHardBlockedControlOrTokenPath(d.Path) {
			addErr("hard_blacklist_override", field+".path", 0, fmt.Sprintf(i18n.T("不可將受保護的控制檔/憑證加入白名單: %q"), d.Path))
			continue
		}
		if cfg.IsSensitivePath(d.Path) {
			addWarn("shadowed_by_blacklist", field+".path", fmt.Sprintf(i18n.T("此路徑被敏感黑名單遮蔽，白名單規則不會生效: %q"), d.Path))
		}
		if hasWindows83Segment(d.Path) {
			addWarn("windows_83_path", field+".path", fmt.Sprintf(i18n.T("偵測到 Windows 8.3 短檔名，建議改用完整路徑: %q"), d.Path))
		}
		checkMode(field+".read", d.Read)
		checkMode(field+".write", d.Write)
		checkMode(field+".exec_cwd", d.ExecCwd)
		key := strings.ToLower(filepath.Clean(d.Path))
		if runtime.GOOS == "linux" {
			key = filepath.Clean(d.Path)
		}
		if prev, dup := seenDirs[key]; dup {
			addWarn("duplicate_directory", field+".path", fmt.Sprintf(i18n.T("目錄重複（同 directories[%d]）: %q"), prev, d.Path))
		} else {
			seenDirs[key] = i
		}
		if opts.CheckFilesystem {
			if info, err := os.Lstat(d.Path); err != nil {
				addWarn("directory_missing", field+".path", fmt.Sprintf(i18n.T("目錄目前不存在: %q"), d.Path))
			} else if info.Mode()&os.ModeSymlink != 0 {
				addWarn("directory_symlink", field+".path", fmt.Sprintf(i18n.T("目錄是 symlink，比對時會依真實目標解析: %q"), d.Path))
			}
		}
		validDirCount++
	}
	if validDirCount == 0 {
		addWarn("no_whitelisted_dirs", "directories", i18n.T("目前沒有任何白名單目錄，未列入路徑將套用預設限制"))
	}

	allLocked := true
	for name, ov := range p.Tools {
		field := "tools." + name
		if !isKnownMCPTool(name) {
			if replacement := legacyMergedToolReplacement(name); replacement != "" {
				addErr("unknown_tool", field, 0, fmt.Sprintf(i18n.T("不存在的 MCP 工具名稱: %q（已合併至 %q，請更新政策檔）"), name, replacement))
			} else {
				addErr("unknown_tool", field, 0, fmt.Sprintf(i18n.T("不存在的 MCP 工具名稱: %q"), name))
			}
			continue
		}
		if ov.Mode != "" {
			checkMode(field+".mode", ov.Mode)
		}
		if ov.Exposure != "" && ov.Exposure != ExposureExposed && ov.Exposure != ExposureHidden {
			addErr("invalid_exposure", field+".exposure", 0, fmt.Sprintf(i18n.T("無效的 exposure: %q（允許 exposed|hidden）"), ov.Exposure))
		}
		validateTTL(field+".pending_ttl", ov.PendingTTL, MaxPendingTTL, false)
		validateTTL(field+".exec_ttl", ov.ExecTTL, MaxExecTTL, false)
		if mg := validateTTL(field+".max_grant_ttl", ov.MaxGrantTTL, MaxGrantTTL, false); mg > 4*time.Hour {
			addWarn("long_grant_ttl", field+".max_grant_ttl", fmt.Sprintf(i18n.T("%s 的臨時許可上限超過 4 小時 (%s)"), name, mg))
		}
		if ov.AllowPersistent != nil && *ov.AllowPersistent {
			addWarn("persistent_grant_enabled", field+".allow_persistent", fmt.Sprintf(i18n.T("%s 已開啟持續核准（allow_persistent: true）"), name))
		}
		if ov.Exposure == ExposureHidden && ((ov.AllowGrant != nil && *ov.AllowGrant) || ov.Mode == ModeAllow) {
			addWarn("shadowed_hidden_tool", field, fmt.Sprintf(i18n.T("%s 已設為 hidden，其他授權設定不會生效"), name))
		}
	}
	for _, name := range AllMCPTools {
		ov := p.Tools[name]
		if ov.Exposure != ExposureHidden && ov.Mode != ModeDeny {
			allLocked = false
			break
		}
	}
	if allLocked {
		addWarn("self_lockout", "tools", i18n.T("所有 MCP 工具目前都設為 hidden 或 deny，Muse 將無法使用任何本機工具"))
	}

	for i, rule := range p.CommandRules {
		field := fmt.Sprintf("command_rules[%d]", i)
		checkMode(field+".action", rule.Action)
		switch rule.Match {
		case "regex":
			if _, err := regexp.Compile(rule.Pattern); err != nil {
				addErr("invalid_regex", field+".pattern", 0, fmt.Sprintf(i18n.T("regex 編譯失敗: %s"), err.Error()))
			} else if isOverlyBroadRegex(rule.Pattern) && rule.Action == ModeAllow {
				addWarn("broad_allow_regex", field+".pattern", fmt.Sprintf(i18n.T("過寬的允許 regex %q 會放行所有指令"), rule.Pattern))
			}
		case "prefix":
			if strings.TrimSpace(rule.Pattern) == "" {
				addErr("empty_pattern", field+".pattern", 0, i18n.T("pattern 不可為空"))
			}
		default:
			addErr("invalid_match_type", field+".match", 0, fmt.Sprintf(i18n.T("無效的 match 類型: %q（允許 regex|prefix）"), rule.Match))
		}
	}

	ValidateClosedJobsPolicy(&p, addErr, addWarn)

	res.Policy = &p
	return res
}

type PolicyDiffItem struct {
	Field     string `json:"field"`
	Before    string `json:"before"`
	After     string `json:"after"`
	RiskDelta string `json:"risk_delta"` // "higher" | "lower" | "neutral"
}

func modeRiskDelta(before, after string) string {
	rank := map[string]int{ModeDeny: 0, ModeAsk: 1, ModeAllow: 2}
	b, a := rank[before], rank[after]
	switch {
	case a > b:
		return "higher"
	case a < b:
		return "lower"
	default:
		return "neutral"
	}
}

// DiffPolicies returns structured changes between two policies with risk deltas.
func DiffPolicies(oldP, newP ApprovalPolicy) []PolicyDiffItem {
	var items []PolicyDiffItem
	add := func(field, before, after, delta string) {
		if before != after {
			items = append(items, PolicyDiffItem{Field: field, Before: before, After: after, RiskDelta: delta})
		}
	}
	add("profile", oldP.Profile, newP.Profile, "neutral")
	add("defaults.pending_ttl", oldP.Defaults.PendingTTL, newP.Defaults.PendingTTL, "neutral")
	add("defaults.exec_ttl", oldP.Defaults.ExecTTL, newP.Defaults.ExecTTL, "neutral")
	add("defaults.explain_level", oldP.Defaults.ExplainLevel, newP.Defaults.ExplainLevel, "neutral")
	add("defaults.pause_auto_resume", oldP.Defaults.PauseAutoResume, newP.Defaults.PauseAutoResume, "neutral")
	add("auto_exec_config_write_mode", oldP.AutoExecConfigWriteMode, newP.AutoExecConfigWriteMode, modeRiskDelta(oldP.AutoExecConfigWriteMode, newP.AutoExecConfigWriteMode))
	add("unlisted_directory_defaults.read", oldP.UnlistedDirectoryDefaults.Read, newP.UnlistedDirectoryDefaults.Read, modeRiskDelta(oldP.UnlistedDirectoryDefaults.Read, newP.UnlistedDirectoryDefaults.Read))
	add("unlisted_directory_defaults.write", oldP.UnlistedDirectoryDefaults.Write, newP.UnlistedDirectoryDefaults.Write, modeRiskDelta(oldP.UnlistedDirectoryDefaults.Write, newP.UnlistedDirectoryDefaults.Write))
	add("unlisted_directory_defaults.exec_cwd", oldP.UnlistedDirectoryDefaults.ExecCwd, newP.UnlistedDirectoryDefaults.ExecCwd, modeRiskDelta(oldP.UnlistedDirectoryDefaults.ExecCwd, newP.UnlistedDirectoryDefaults.ExecCwd))
	add("categories.read", oldP.Categories.Read, newP.Categories.Read, modeRiskDelta(oldP.Categories.Read, newP.Categories.Read))
	add("categories.job_read", oldP.Categories.JobRead, newP.Categories.JobRead, modeRiskDelta(oldP.Categories.JobRead, newP.Categories.JobRead))
	add("categories.write", oldP.Categories.Write, newP.Categories.Write, modeRiskDelta(oldP.Categories.Write, newP.Categories.Write))
	add("categories.job", oldP.Categories.Job, newP.Categories.Job, modeRiskDelta(oldP.Categories.Job, newP.Categories.Job))
	add("categories.herdr.read_only", oldP.Categories.Herdr.ReadOnly, newP.Categories.Herdr.ReadOnly, modeRiskDelta(oldP.Categories.Herdr.ReadOnly, newP.Categories.Herdr.ReadOnly))
	add("categories.herdr.default", oldP.Categories.Herdr.Default, newP.Categories.Herdr.Default, modeRiskDelta(oldP.Categories.Herdr.Default, newP.Categories.Herdr.Default))
	add("categories.exec.safe", oldP.Categories.Exec.Safe, newP.Categories.Exec.Safe, modeRiskDelta(oldP.Categories.Exec.Safe, newP.Categories.Exec.Safe))
	add("categories.exec.normal", oldP.Categories.Exec.Normal, newP.Categories.Exec.Normal, modeRiskDelta(oldP.Categories.Exec.Normal, newP.Categories.Exec.Normal))
	add("categories.exec.routine_change", oldP.Categories.Exec.RoutineChange, newP.Categories.Exec.RoutineChange, modeRiskDelta(oldP.Categories.Exec.RoutineChange, newP.Categories.Exec.RoutineChange))
	add("categories.exec.high_risk", oldP.Categories.Exec.HighRisk, newP.Categories.Exec.HighRisk, modeRiskDelta(oldP.Categories.Exec.HighRisk, newP.Categories.Exec.HighRisk))
	add("categories.exec.destructive", oldP.Categories.Exec.Destructive, newP.Categories.Exec.Destructive, modeRiskDelta(oldP.Categories.Exec.Destructive, newP.Categories.Exec.Destructive))

	oldDirs := map[string]DirectoryRule{}
	for _, d := range oldP.Directories {
		oldDirs[strings.ToLower(filepath.Clean(d.Path))] = d
	}
	newDirs := map[string]DirectoryRule{}
	for _, d := range newP.Directories {
		newDirs[strings.ToLower(filepath.Clean(d.Path))] = d
	}
	for k, nd := range newDirs {
		od, ok := oldDirs[k]
		if !ok {
			items = append(items, PolicyDiffItem{
				Field:     "directories." + nd.Path,
				Before:    "(none)",
				After:     fmt.Sprintf("read=%s write=%s exec_cwd=%s", nd.Read, nd.Write, nd.ExecCwd),
				RiskDelta: "higher",
			})
			continue
		}
		add("directories."+nd.Path+".read", od.Read, nd.Read, modeRiskDelta(od.Read, nd.Read))
		add("directories."+nd.Path+".write", od.Write, nd.Write, modeRiskDelta(od.Write, nd.Write))
		add("directories."+nd.Path+".exec_cwd", od.ExecCwd, nd.ExecCwd, modeRiskDelta(od.ExecCwd, nd.ExecCwd))
	}
	for k, od := range oldDirs {
		if _, ok := newDirs[k]; !ok {
			items = append(items, PolicyDiffItem{
				Field:     "directories." + od.Path,
				Before:    fmt.Sprintf("read=%s write=%s exec_cwd=%s", od.Read, od.Write, od.ExecCwd),
				After:     "(removed)",
				RiskDelta: "lower",
			})
		}
	}
	boolPtrStr := func(p *bool) string {
		if p == nil {
			return "(default)"
		}
		if *p {
			return "true"
		}
		return "false"
	}
	boolRiskDelta := func(oldB, newB *bool) string {
		if oldB == nil && newB == nil {
			return "neutral"
		}
		ov := oldB != nil && *oldB
		nv := newB != nil && *newB
		switch {
		case !ov && nv:
			return "higher"
		case ov && !nv:
			return "lower"
		default:
			return "neutral"
		}
	}
	exposureRiskDelta := func(before, after string) string {
		if before == after {
			return "neutral"
		}
		if before == ExposureHidden && after == ExposureExposed {
			return "higher"
		}
		if before == ExposureExposed && after == ExposureHidden {
			return "lower"
		}
		return "neutral"
	}
	for _, name := range AllMCPTools {
		ot, okO := oldP.Tools[name]
		nt, okN := newP.Tools[name]
		if !okO && !okN {
			continue
		}
		modeDelta := "neutral"
		if ot.Mode != "" && nt.Mode != "" {
			modeDelta = modeRiskDelta(ot.Mode, nt.Mode)
		} else if ot.Mode != nt.Mode && (nt.Mode == ModeAllow || ot.Mode == ModeDeny) {
			modeDelta = "higher"
		} else if ot.Mode != nt.Mode && (nt.Mode == ModeDeny || ot.Mode == ModeAllow) {
			modeDelta = "lower"
		}
		add("tools."+name+".mode", ot.Mode, nt.Mode, modeDelta)
		add("tools."+name+".exposure", ot.Exposure, nt.Exposure, exposureRiskDelta(ot.Exposure, nt.Exposure))
		add("tools."+name+".pending_ttl", ot.PendingTTL, nt.PendingTTL, "neutral")
		add("tools."+name+".exec_ttl", ot.ExecTTL, nt.ExecTTL, "neutral")
		add("tools."+name+".max_grant_ttl", ot.MaxGrantTTL, nt.MaxGrantTTL, "neutral")
		add("tools."+name+".allow_grant", boolPtrStr(ot.AllowGrant), boolPtrStr(nt.AllowGrant), boolRiskDelta(ot.AllowGrant, nt.AllowGrant))
		add("tools."+name+".allow_persistent", boolPtrStr(ot.AllowPersistent), boolPtrStr(nt.AllowPersistent), boolRiskDelta(ot.AllowPersistent, nt.AllowPersistent))
	}
	if len(oldP.CommandRules) != len(newP.CommandRules) {
		add("command_rules.count", fmt.Sprint(len(oldP.CommandRules)), fmt.Sprint(len(newP.CommandRules)), "neutral")
	}
	oldCJ := oldP.ClosedJobs.IsEnabled()
	newCJ := newP.ClosedJobs.IsEnabled()
	if oldCJ != newCJ {
		delta := "lower"
		if oldCJ && !newCJ {
			delta = "higher"
		}
		add("closed_jobs.enabled", fmt.Sprint(oldCJ), fmt.Sprint(newCJ), delta)
	}
	if oldP.ClosedJobs != nil || newP.ClosedJobs != nil {
		add("closed_jobs.deny_raw_exec", fmt.Sprint(oldP.ClosedJobs.DenyRawExecEffective()), fmt.Sprint(newP.ClosedJobs.DenyRawExecEffective()), "neutral")
		add("closed_jobs.allow_read_only_tools", fmt.Sprint(oldP.ClosedJobs.AllowReadOnlyEffective()), fmt.Sprint(newP.ClosedJobs.AllowReadOnlyEffective()), "neutral")
		add("closed_jobs.require_approval_for_writes", fmt.Sprint(oldP.ClosedJobs.RequireApprovalForWritesEffective()), fmt.Sprint(newP.ClosedJobs.RequireApprovalForWritesEffective()), "neutral")
		add("closed_jobs.disable_grants", fmt.Sprint(oldP.ClosedJobs.DisableGrantsEffective()), fmt.Sprint(newP.ClosedJobs.DisableGrantsEffective()), "neutral")
		add("closed_jobs.disable_pause", fmt.Sprint(oldP.ClosedJobs.DisablePauseEffective()), fmt.Sprint(newP.ClosedJobs.DisablePauseEffective()), "neutral")
		add("closed_jobs.herdr_control_mode", oldP.ClosedJobs.HerdrControlModeEffective(), newP.ClosedJobs.HerdrControlModeEffective(), "neutral")
		var oldRet, newRet string
		var oldMax, newMax int
		if oldP.ClosedJobs != nil {
			oldRet, oldMax = oldP.ClosedJobs.RetainDuration, oldP.ClosedJobs.MaxRetained
		}
		if newP.ClosedJobs != nil {
			newRet, newMax = newP.ClosedJobs.RetainDuration, newP.ClosedJobs.MaxRetained
		}
		add("closed_jobs.retain_duration", oldRet, newRet, "neutral")
		add("closed_jobs.max_retained", fmt.Sprint(oldMax), fmt.Sprint(newMax), "neutral")

		var oldJobs, newJobs map[string]ClosedJobTemplate
		if oldP.ClosedJobs != nil {
			oldJobs = oldP.ClosedJobs.Jobs
		}
		if newP.ClosedJobs != nil {
			newJobs = newP.ClosedJobs.Jobs
		}
		if len(oldJobs) > 0 || len(newJobs) > 0 {
			nameSet := make(map[string]struct{}, len(oldJobs)+len(newJobs))
			for n := range oldJobs {
				nameSet[n] = struct{}{}
			}
			for n := range newJobs {
				nameSet[n] = struct{}{}
			}
			names := make([]string, 0, len(nameSet))
			for n := range nameSet {
				names = append(names, n)
			}
			sort.Strings(names)
			tplSummary := func(t ClosedJobTemplate) string {
				appr := t.Approval
				if appr == "" {
					if t.Effect == ClosedJobEffectMutating {
						appr = ModeAsk
					} else {
						appr = ModeAllow
					}
				}
				return fmt.Sprintf("effect=%s approval=%s argv=%s", t.Effect, appr, strings.Join(t.Argv, " "))
			}
			for _, n := range names {
				ot, okO := oldJobs[n]
				nt, okN := newJobs[n]
				field := "closed_jobs.jobs." + n
				switch {
				case !okO && okN:
					delta := "neutral"
					if nt.Effect == ClosedJobEffectMutating || nt.Approval == ModeAllow {
						delta = "higher"
					}
					add(field, "(none)", tplSummary(nt), delta)
				case okO && !okN:
					add(field, tplSummary(ot), "(removed)", "lower")
				default:
					ob, _ := json.Marshal(ot)
					nb, _ := json.Marshal(nt)
					if string(ob) != string(nb) {
						delta := "neutral"
						oAppr, nAppr := ot.Approval, nt.Approval
						if oAppr == "" {
							if ot.Effect == ClosedJobEffectMutating {
								oAppr = ModeAsk
							} else {
								oAppr = ModeAllow
							}
						}
						if nAppr == "" {
							if nt.Effect == ClosedJobEffectMutating {
								nAppr = ModeAsk
							} else {
								nAppr = ModeAllow
							}
						}
						if d := modeRiskDelta(oAppr, nAppr); d != "neutral" {
							delta = d
						} else if ot.Effect != nt.Effect {
							if nt.Effect == ClosedJobEffectMutating {
								delta = "higher"
							} else {
								delta = "lower"
							}
						} else {
							delta = "higher"
						}
						before := tplSummary(ot)
						after := tplSummary(nt)
						if before == after {
							before = string(ob)
							after = string(nb)
						}
						add(field, before, after, delta)
					}
				}
			}
		}
	}
	return items
}

type PolicyLoadResult struct {
	Policy        ApprovalPolicy
	PendingPolicy *ApprovalPolicy // parsed candidate policy when Status == "hash_mismatch"
	Status        string          // "ok" | "hash_mismatch" | "corrupt"
	SHA256        string
	BaselineHash  string
	Issues        []PolicyIssue
	Diff          []PolicyDiffItem
}

func PolicyFilePath(dir string) string {
	return filepath.Join(dir, ApprovalPolicyFileName)
}

func BaselineFilePath(dir string) string {
	return filepath.Join(dir, ApprovalBaselineFileName)
}

// SavePolicyAndBaseline atomically saves approval-policy.json and updates its
// normalized SHA-256 baseline file with OS ACL protection.
func SavePolicyAndBaseline(dir string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = cfg.ProtectControlDir(dir)
	pPath := PolicyFilePath(dir)
	bPath := BaselineFilePath(dir)
	if err := cfg.WriteFileAtomic(pPath, raw, 0o600); err != nil {
		return err
	}
	_ = cfg.ProtectControlFile(pPath)
	hash := PolicySHA256(raw)
	if err := cfg.WriteFileAtomic(bPath, []byte(hash+"\n"), 0o600); err != nil {
		return err
	}
	_ = cfg.ProtectControlFile(bPath)
	return nil
}

// UpdatePolicyBaseline writes the normalized SHA-256 hash of raw to approval-policy.sha256.
func UpdatePolicyBaseline(dir string, raw []byte) error {
	bPath := BaselineFilePath(dir)
	hash := PolicySHA256(raw)
	if err := cfg.WriteFileAtomic(bPath, []byte(hash+"\n"), 0o600); err != nil {
		return err
	}
	_ = cfg.ProtectControlFile(bPath)
	return nil
}

// LoadPolicyWithIntegrity loads approval-policy.json, auto-seeding from registered
// projects on first run, validates via ValidatePolicy, and verifies the baseline hash.
func LoadPolicyWithIntegrity(dir string, projects []cfg.Project, current string) PolicyLoadResult {
	pPath := PolicyFilePath(dir)
	bPath := BaselineFilePath(dir)
	raw, err := os.ReadFile(pPath)
	if os.IsNotExist(err) {
		def := DefaultApprovalPolicy(projects, current)
		b, mErr := json.MarshalIndent(def, "", "  ")
		if mErr == nil {
			b = append(b, '\n')
			_ = SavePolicyAndBaseline(dir, b)
		}
		return PolicyLoadResult{
			Policy:       def,
			Status:       "ok",
			SHA256:       PolicySHA256(b),
			BaselineHash: PolicySHA256(b),
		}
	}
	if err != nil {
		return PolicyLoadResult{
			Policy: DefaultApprovalPolicy(nil, ""),
			Status: "corrupt",
			Issues: []PolicyIssue{{Severity: "error", Code: "read_failed", Field: "$", Message: err.Error()}},
		}
	}
	val := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: false})
	curHash := PolicySHA256(raw)
	if val.HasErrors() || val.Policy == nil {
		return PolicyLoadResult{
			Policy: DefaultApprovalPolicy(nil, ""),
			Status: "corrupt",
			SHA256: curHash,
			Issues: val.Issues,
		}
	}
	baseBytes, bErr := os.ReadFile(bPath)
	baseHash := strings.TrimSpace(string(baseBytes))
	if bErr != nil || baseHash == "" {
		// Baseline missing while policy is valid: treat as mismatch so user confirms once.
		return PolicyLoadResult{
			Policy:        DefaultApprovalPolicy(projects, current),
			PendingPolicy: val.Policy,
			Status:        "hash_mismatch",
			SHA256:        curHash,
			BaselineHash:  "",
			Issues:        val.Issues,
			Diff:          DiffPolicies(DefaultApprovalPolicy(projects, current), *val.Policy),
		}
	}
	if curHash != baseHash {
		def := DefaultApprovalPolicy(projects, current)
		return PolicyLoadResult{
			Policy:        def,
			PendingPolicy: val.Policy,
			Status:        "hash_mismatch",
			SHA256:        curHash,
			BaselineHash:  baseHash,
			Issues:        val.Issues,
			Diff:          DiffPolicies(def, *val.Policy),
		}
	}
	return PolicyLoadResult{
		Policy:       *val.Policy,
		Status:       "ok",
		SHA256:       curHash,
		BaselineHash: baseHash,
		Issues:       val.Issues,
	}
}

// SanitizedPolicySummary returns a non-secret overview safe for MCP denial responses
// (excludes raw regexes, tokens, and internal blacklist patterns).
func SanitizedPolicySummary(p ApprovalPolicy, status string) map[string]any {
	dirs := make([]map[string]string, 0, len(p.Directories))
	for _, d := range p.Directories {
		dirs = append(dirs, map[string]string{
			"path":     d.Path,
			"read":     d.Read,
			"write":    d.Write,
			"exec_cwd": d.ExecCwd,
		})
	}
	return map[string]any{
		"status":                      status,
		"profile":                     p.Profile,
		"unlisted_directory_defaults": p.UnlistedDirectoryDefaults,
		"auto_exec_config_write_mode": p.AutoExecConfigWriteMode,
		"directories":                 dirs,
		"how_to_edit":                 "Use local TUI (F3 or /approvals) or run `muse approvals allow-dir <path>` / `muse approvals lint` locally.",
	}
}
