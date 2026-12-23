package mcp

// Local CLI commands for Approval Gate recovery and maintenance (does NOT
// depend on HTTP admin-token.txt):
//   muse approvals status [--json]
//   muse approvals lint [path] [--json]
//   muse approvals diff [path] [--json]
//   muse approvals trust [--yes]  (updates policy baseline hash; distinct from TUI /approvals unlock for runtime panic_lock)
//   muse approvals reset [--yes]
//   muse approvals allow-dir <path>

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

func CmdApprovals(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printApprovalsUsage()
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "status", "lint", "diff", "trust", "reset", "allow-dir":
		if hasFlag(rest, "-h") || hasFlag(rest, "--help") {
			printApprovalsUsage()
			return 0
		}
	}
	switch sub {
	case "status":
		return cmdApprovalsStatus(rest)
	case "lint":
		return cmdApprovalsLint(rest)
	case "diff":
		return cmdApprovalsDiff(rest)
	case "trust":
		return cmdApprovalsTrust(rest)
	case "reset":
		return cmdApprovalsReset(rest)
	case "allow-dir":
		return cmdApprovalsAllowDir(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown approvals subcommand: %s\n", sub)
		printApprovalsUsage()
		return 2
	}
}

func printApprovalsUsage() {
	fmt.Println(i18n.T(`用法: muse approvals <status|lint|diff|trust|reset|allow-dir>

  status [--json]       顯示政策狀態、完整性與允許目錄
  lint [path] [--json]  檢查政策檔語法與風險（0=通過, 1=錯誤, 2=警告）
  diff [path] [--json]  比較目前生效設定與目標政策檔差異
  trust [--yes]         人工確認後套用編輯後的政策並更新基準 hash（不同於 TUI /approvals unlock 解除執行期 panic_lock）
  reset [--yes]         重設為預設政策（保留已註冊專案）
  allow-dir <path>      將目錄加入允許清單並更新基準 hash`))
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func firstPositional(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

func confirmInteractive(prompt string) bool {
	if !cfg.IsTerminal(os.Stdin) {
		return false
	}
	fmt.Print(prompt + " [y/N]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

func cmdApprovalsStatus(args []string) int {
	asJSON := hasFlag(args, "--json")
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	loaded := LoadPolicyWithIntegrity(dir, projects, current)
	st := AdminApprovalsState{
		OK:           true,
		PolicyStatus: loaded.Status,
		Profile:      loaded.Policy.Profile,
		PolicyDiff:   loaded.Diff,
	}
	if live, err := FetchAdminApprovalsState(); err == nil {
		st = live
	}
	if warn := cfg.WarnIfSharedMuseHome(dir); warn != "" && !asJSON {
		fmt.Println("warning:", warn)
	}
	if asJSON {
		out := map[string]any{
			"policy_path":   PolicyFilePath(dir),
			"policy_status": st.PolicyStatus,
			"sha256":        loaded.SHA256,
			"baseline_hash": loaded.BaselineHash,
			"profile":       st.Profile,
			"locked":        st.Locked,
			"paused_until":  st.PausedUntil,
			"pending_count": len(st.Pending),
			"grant_count":   len(st.Grants),
			"directories":   loaded.Policy.Directories,
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	fmt.Println(i18n.T("政策檔:"), PolicyFilePath(dir))
	fmt.Println(i18n.T("狀態:"), st.PolicyStatus)
	fmt.Println("profile:", st.Profile)
	fmt.Println("locked:", st.Locked)
	if st.PausedUntil != "" {
		fmt.Println("paused_until:", st.PausedUntil)
	}
	fmt.Printf("pending: %d · grants: %d\n", len(st.Pending), len(st.Grants))
	for _, d := range loaded.Policy.Directories {
		fmt.Printf("  dir: %s (read=%s write=%s exec_cwd=%s)\n", d.Path, d.Read, d.Write, d.ExecCwd)
	}
	return 0
}

func cmdApprovalsLint(args []string) int {
	asJSON := hasFlag(args, "--json")
	target := firstPositional(args)
	if target == "" {
		target = PolicyFilePath(cfg.EnsureMuseHomeDir())
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		if asJSON {
			b, _ := json.Marshal(map[string]any{"ok": false, "error": err.Error()})
			fmt.Println(string(b))
		} else {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		return 1
	}
	res := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: true})
	exitCode := 0
	if res.HasErrors() {
		exitCode = 1
	} else if res.HasWarnings() {
		exitCode = 2
	}
	if asJSON {
		b, _ := json.MarshalIndent(map[string]any{
			"ok":     !res.HasErrors(),
			"path":   target,
			"sha256": PolicySHA256(raw),
			"issues": res.Issues,
		}, "", "  ")
		fmt.Println(string(b))
		return exitCode
	}
	if len(res.Issues) == 0 {
		fmt.Println(i18n.T("lint 通過（無錯誤或警告）:"), target)
		return 0
	}
	for _, it := range res.Issues {
		loc := it.Field
		if it.Line > 0 {
			loc = fmt.Sprintf("%s:L%d", it.Field, it.Line)
		}
		fmt.Printf("[%s] %s (%s): %s\n", strings.ToUpper(it.Severity), it.Code, loc, it.Message)
	}
	return exitCode
}

func cmdApprovalsDiff(args []string) int {
	asJSON := hasFlag(args, "--json")
	dir := cfg.EnsureMuseHomeDir()
	target := firstPositional(args)
	if target == "" {
		target = PolicyFilePath(dir)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	val := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: false})
	if val.HasErrors() || val.Policy == nil {
		fmt.Fprintln(os.Stderr, i18n.T("目標政策檔有錯誤，請先執行 muse approvals lint"))
		return 1
	}
	projects, current := cfg.FreshProjects()
	base := DefaultApprovalPolicy(projects, current)
	if live, err := FetchAdminApprovalsState(); err == nil {
		base.Profile = live.Profile
	}
	diffs := DiffPolicies(base, *val.Policy)
	if asJSON {
		b, _ := json.MarshalIndent(map[string]any{"diffs": diffs}, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	if len(diffs) == 0 {
		fmt.Println(i18n.T("沒有差異"))
		return 0
	}
	for _, d := range diffs {
		fmt.Printf("[%s] %s: %s -> %s\n", d.RiskDelta, d.Field, d.Before, d.After)
	}
	return 0
}

func cmdApprovalsTrust(args []string) int {
	yes := hasFlag(args, "--yes")
	emergency := hasFlag(args, "--emergency-unlock")
	if yes && !emergency {
		fmt.Fprintln(os.Stderr, i18n.T("為避免與 Closed Jobs 的 unseal 混淆，更新政策基準 hash 的非互動模式須加上 --emergency-unlock"))
		return 1
	}
	dir := cfg.EnsureMuseHomeDir()
	pPath := PolicyFilePath(dir)
	raw, err := os.ReadFile(pPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	val := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: true})
	if val.HasErrors() || val.Policy == nil {
		for _, it := range val.Issues {
			if it.Severity == "error" {
				fmt.Fprintf(os.Stderr, "[ERROR] %s: %s\n", it.Code, it.Message)
			}
		}
		return 1
	}
	if !yes && !confirmInteractive(i18n.T("確認套用目前政策檔並更新基準 hash？")) {
		fmt.Println(i18n.T("已取消"))
		return 1
	}
	if err := UpdatePolicyBaseline(dir, raw); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	_ = AckAdminPolicyReload()
	fmt.Println(i18n.T("已更新基準 hash 並套用政策"))
	return 0
}

func cmdApprovalsReset(args []string) int {
	yes := hasFlag(args, "--yes")
	if !yes && !confirmInteractive(i18n.T("確認將 approval-policy.json 重設為預設值？")) {
		fmt.Println(i18n.T("已取消"))
		return 1
	}
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	def := DefaultApprovalPolicy(projects, current)
	raw, err := json.MarshalIndent(def, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	raw = append(raw, '\n')
	if err := SavePolicyAndBaseline(dir, raw); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	_ = AckAdminPolicyReload()
	fmt.Println(i18n.T("已重設為預設政策"))
	return 0
}

func cmdApprovalsAllowDir(args []string) int {
	target := firstPositional(args)
	if target == "" {
		fmt.Fprintln(os.Stderr, "usage: muse approvals allow-dir <path>")
		return 2
	}
	canon, err := cfg.CanonicalizePath(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if cfg.IsHardBlockedControlOrTokenPath(canon) {
		fmt.Fprintln(os.Stderr, "error: refusing to whitelist protected control/token path")
		return 1
	}
	dir := cfg.EnsureMuseHomeDir()
	projects, current := cfg.FreshProjects()
	loaded := LoadPolicyWithIntegrity(dir, projects, current)
	p := loaded.Policy
	found := false
	for i := range p.Directories {
		if cfg.SamePath(p.Directories[i].Path, canon) {
			p.Directories[i].Read = ModeAllow
			p.Directories[i].Write = ModeAllow
			p.Directories[i].ExecCwd = ModeAllow
			found = true
			break
		}
	}
	if !found {
		p.Directories = append(p.Directories, DirectoryRule{
			Path:    canon,
			Read:    ModeAllow,
			Write:   ModeAllow,
			ExecCwd: ModeAllow,
		})
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	raw = append(raw, '\n')
	if val := ValidatePolicy(raw, ValidatePolicyOpts{CheckFilesystem: false}); val.HasErrors() {
		fmt.Fprintln(os.Stderr, "error:", val.Issues[0].Message)
		return 1
	}
	if err := SavePolicyAndBaseline(dir, raw); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	_ = AckAdminPolicyReload()
	fmt.Println(i18n.T("已加入允許目錄:"), canon)
	return 0
}
