package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cfg "muse/internal/config"
)

func TestPolicyHashNormalizationBOMCRLF(t *testing.T) {
	lf := []byte("{\n  \"version\": 1\n}\n")
	crlfBOM := append([]byte{0xEF, 0xBB, 0xBF}, []byte("{\r\n  \"version\": 1\r\n}\r\n")...)
	if PolicySHA256(lf) != PolicySHA256(crlfBOM) {
		t.Fatalf("BOM/CRLF normalization failed: %s != %s", PolicySHA256(lf), PolicySHA256(crlfBOM))
	}
}

func TestValidatePolicyErrorsAndWarnings(t *testing.T) {
	// Unknown field -> error
	badUnknown := []byte(`{"version":1,"profile":"balanced","typo_field":true}`)
	res := ValidatePolicy(badUnknown, ValidatePolicyOpts{})
	if !res.HasErrors() {
		t.Fatal("unknown field must be rejected")
	}

	// Valid default -> clean
	dir := t.TempDir()
	def := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	raw, _ := json.MarshalIndent(def, "", "  ")
	resOK := ValidatePolicy(raw, ValidatePolicyOpts{})
	if resOK.HasErrors() {
		t.Fatalf("default policy had errors: %+v", resOK.Issues)
	}

	// Invalid TTL (0) + unknown tool + broad regex + relaxed destructive
	def.Defaults.PendingTTL = "0s"
	def.Categories.Exec.Destructive = ModeAllow
	def.AutoExecConfigWriteMode = ModeAllow
	def.Tools["muse.nonexistent"] = ToolOverride{Mode: ModeAllow}
	def.Tools["muse.read"] = ToolOverride{Exposure: ExposureHidden, AllowGrant: boolPtr(true)}
	def.CommandRules = []CommandPatternRule{{Action: ModeAllow, Match: "regex", Pattern: ".*"}}
	rawBad, _ := json.Marshal(def)
	resBad := ValidatePolicy(rawBad, ValidatePolicyOpts{})
	if !resBad.HasErrors() || !resBad.HasWarnings() {
		t.Fatalf("expected both errors and warnings: %+v", resBad.Issues)
	}
	var codes []string
	for _, it := range resBad.Issues {
		codes = append(codes, it.Code)
	}
	joined := strings.Join(codes, ",")
	for _, want := range []string{"invalid_ttl", "unknown_tool", "relaxed_destructive", "relaxed_auto_exec_config", "shadowed_hidden_tool", "broad_allow_regex"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected issue code %q in %s", want, joined)
		}
	}
}

func TestValidatePolicyLegacyMergedToolHint(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"muse.job_list":   "muse.job",
		"muse.job_status": "muse.job",
		"muse.job_read":   "muse.job",
		"muse.job_kill":   "muse.job",
		"muse.job_start":  "muse.exec",
	}
	for oldName, replacement := range cases {
		def := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
		def.Tools[oldName] = ToolOverride{Mode: ModeAsk}
		raw, _ := json.Marshal(def)
		res := ValidatePolicy(raw, ValidatePolicyOpts{})
		if !res.HasErrors() {
			t.Fatalf("%s must still be rejected as unknown_tool", oldName)
		}
		found := false
		for _, it := range res.Issues {
			if it.Code == "unknown_tool" && strings.Contains(it.Message, replacement) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected unknown_tool hint mentioning %q for %q, got %+v", replacement, oldName, res.Issues)
		}
	}
}

func TestCmdApprovalsSubcommandHelp(t *testing.T) {
	for _, sub := range []string{"status", "lint", "diff", "trust", "reset", "allow-dir"} {
		if code := CmdApprovals([]string{sub, "--help"}); code != 0 {
			t.Errorf("CmdApprovals(%s, --help) = %d, want 0", sub, code)
		}
	}
}

func TestDiffPoliciesDetectsRiskDelta(t *testing.T) {
	dir := t.TempDir()
	a := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	b := a
	b.Categories.Exec.HighRisk = ModeAllow
	diffs := DiffPolicies(a, b)
	if len(diffs) == 0 || diffs[0].RiskDelta != "higher" {
		t.Fatalf("expected higher risk delta diff, got %+v", diffs)
	}
}

func TestDiffPoliciesCoversAllEditableFields(t *testing.T) {
	dir := t.TempDir()
	a := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	b := a
	b.Tools = map[string]ToolOverride{}
	for k, v := range a.Tools {
		b.Tools[k] = v
	}
	b.UnlistedDirectoryDefaults.Read = ModeAllow
	b.Categories.JobRead = ModeDeny
	b.Categories.Herdr.ReadOnly = ModeAsk
	b.Categories.Herdr.Default = ModeAllow
	b.Categories.Exec.Background = BgExecAsk
	b.Tools["muse.read"] = ToolOverride{
		AllowGrant:      boolPtr(true),
		AllowPersistent: boolPtr(true),
	}
	diffs := DiffPolicies(a, b)
	got := map[string]string{}
	for _, d := range diffs {
		got[d.Field] = d.RiskDelta
	}
	want := map[string]string{
		"unlisted_directory_defaults.read": "higher",
		"categories.job_read":              "lower",
		"categories.herdr.read_only":       "lower",
		"categories.herdr.default":         "higher",
		"categories.exec.background":       "lower",
		"tools.muse.read.allow_grant":      "higher",
		"tools.muse.read.allow_persistent": "higher",
	}
	for field, wantDelta := range want {
		if delta, ok := got[field]; !ok {
			t.Errorf("DiffPolicies missing field %q (got %+v)", field, got)
		} else if delta != wantDelta {
			t.Errorf("DiffPolicies[%s] delta = %q, want %q", field, delta, wantDelta)
		}
	}
}

func TestHashMismatchDoesNotLoadTamperedPolicyAndLocksRead(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)
	museHome := cfg.EnsureMuseHomeDir()

	def := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	defBytes, _ := json.MarshalIndent(def, "", "  ")
	if err := SavePolicyAndBaseline(museHome, defBytes); err != nil {
		t.Fatal(err)
	}
	// Tamper policy on disk to relax destructive exec and keep stale baseline hash.
	tampered := def
	tampered.Categories.Exec.Destructive = ModeAllow
	tampered.Profile = ProfileSmooth
	tamperedBytes, _ := json.MarshalIndent(tampered, "", "  ")
	if err := cfg.WriteFileAtomic(PolicyFilePath(museHome), tamperedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded := LoadPolicyWithIntegrity(museHome, []cfg.Project{{Name: "p", Path: dir}}, dir)
	if loaded.Status != "hash_mismatch" {
		t.Fatalf("status = %q, want hash_mismatch", loaded.Status)
	}
	if loaded.Policy.Categories.Exec.Destructive == ModeAllow {
		t.Fatal("tampered policy must NOT be loaded into active Policy on hash_mismatch")
	}
	if loaded.PendingPolicy == nil || loaded.PendingPolicy.Categories.Exec.Destructive != ModeAllow {
		t.Fatal("expected tampered candidate policy in PendingPolicy")
	}
	if len(loaded.Diff) == 0 {
		t.Fatal("expected non-empty Diff on hash_mismatch")
	}

	// Engine must lock down muse.read as well when status == hash_mismatch.
	_ = os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi"), 0o600)
	DefaultApprovalGate.InitFromDisk()
	err := DefaultApprovalGate.EvaluateAndGate("muse.read", dir, map[string]any{"path": "hello.txt"})
	if err == nil || !strings.Contains(err.Error(), `"code":"approval_required"`) || !strings.Contains(err.Error(), `"rule_id":"gate.locked"`) {
		t.Fatalf("expected muse.read to be forced to ask (gate.locked) on hash_mismatch, got %v", err)
	}
}

func TestApplyPolicyCASAndAdminEndpoint(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)
	withAdminToken(t, "admin-cas-token-12345678")

	def := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	raw, _ := json.MarshalIndent(def, "", "  ")
	val, hash1, err := DefaultApprovalGate.ApplyPolicyBytesCAS(raw, "")
	if err != nil || val.HasErrors() || hash1 == "" {
		t.Fatalf("initial ApplyPolicyBytesCAS failed: err=%v issues=%+v hash=%q", err, val.Issues, hash1)
	}

	// Stale base_sha256 must return ErrPolicyConflict.
	updated := def
	updated.Categories.Exec.HighRisk = ModeAllow // emits warning
	rawUpd, _ := json.MarshalIndent(updated, "", "  ")
	if _, _, err := DefaultApprovalGate.ApplyPolicyBytesCAS(rawUpd, "deadbeef"); !errors.Is(err, ErrPolicyConflict) {
		t.Fatalf("expected ErrPolicyConflict for stale hash, got %v", err)
	}

	// Matching base_sha256 via HTTP PUT returns 200 with new hash and warning.
	env, _ := json.Marshal(PutPolicyRequest{BaseSHA256: hash1, Policy: rawUpd})
	req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:8766/admin/approvals/policy", bytes.NewReader(env))
	req.Header.Set("Authorization", "Bearer admin-cas-token-12345678")
	w := httptest.NewRecorder()
	HandleAdminApprovalsPolicy(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var resp AdminPolicyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.SHA256 == "" || resp.SHA256 == hash1 {
		t.Fatalf("unexpected PUT response: %+v", resp)
	}
	hasWarn := false
	for _, it := range resp.Issues {
		if it.Severity == "warning" && it.Code == "relaxed_high_risk" {
			hasWarn = true
		}
	}
	if !hasWarn {
		t.Fatalf("expected relaxed_high_risk warning in PUT response: %+v", resp.Issues)
	}

	// Replaying with old hash1 returns 409 Conflict.
	req2 := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:8766/admin/approvals/policy", bytes.NewReader(env))
	req2.Header.Set("Authorization", "Bearer admin-cas-token-12345678")
	w2 := httptest.NewRecorder()
	HandleAdminApprovalsPolicy(w2, req2)
	if w2.Code != http.StatusConflict {
		t.Fatalf("stale PUT status = %d, want 409 (%s)", w2.Code, w2.Body.String())
	}
}

func TestBackgroundExecModeValidationAndSummary(t *testing.T) {
	dir := t.TempDir()
	base := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	if base.Categories.Exec.Background != BgExecByRisk {
		t.Fatalf("default background mode = %q, want %q", base.Categories.Exec.Background, BgExecByRisk)
	}
	for _, valid := range []string{"", BgExecByRisk, BgExecAsk, BgExecDeny} {
		p := base
		p.Categories.Exec.Background = valid
		raw, _ := json.Marshal(p)
		res := ValidatePolicy(raw, ValidatePolicyOpts{})
		if res.HasErrors() {
			t.Errorf("background=%q should be valid, got issues: %+v", valid, res.Issues)
		}
	}
	// Empty background matches by_risk in DiffPolicies (no spurious diff).
	emptyBg := base
	emptyBg.Categories.Exec.Background = ""
	if diffs := DiffPolicies(emptyBg, base); len(diffs) != 0 {
		t.Fatalf("empty vs by_risk should have no diff, got %+v", diffs)
	}
	// Invalid enum rejected.
	bad := base
	bad.Categories.Exec.Background = "sometimes"
	rawBad, _ := json.Marshal(bad)
	resBad := ValidatePolicy(rawBad, ValidatePolicyOpts{})
	if !resBad.HasErrors() {
		t.Fatal("invalid background mode must fail validation")
	}
	// Sanitized summary includes exec_background.
	sum := SanitizedPolicySummary(emptyBg, "ok")
	if sum["exec_background"] != BgExecByRisk {
		t.Fatalf("SanitizedPolicySummary exec_background = %v, want %q", sum["exec_background"], BgExecByRisk)
	}
}

func TestApplyProfilePresetPreservesUserRulesAndFloors(t *testing.T) {
	dir := t.TempDir()
	p := DefaultApprovalPolicy([]cfg.Project{{Name: "p", Path: dir}}, dir)
	p.CommandRules = []CommandPatternRule{{Action: ModeDeny, Match: "prefix", Pattern: "curl "}}
	p.Tools["muse.read"] = ToolOverride{Mode: ModeAsk}
	// Deliberately relax high-risk before applying presets to confirm floors reset to ask.
	p.Categories.Exec.HighRisk = ModeAllow
	p.Categories.Exec.Destructive = ModeAllow
	p.AutoExecConfigWriteMode = ModeAllow
	p.Categories.Herdr.Default = ModeAllow

	ApplyProfilePreset(&p, ProfileCautious)
	if p.Profile != ProfileCautious || p.UnlistedDirectoryDefaults.Read != ModeDeny ||
		p.Categories.Write != ModeAsk || p.Categories.Exec.Normal != ModeAsk ||
		p.Categories.Exec.Background != BgExecAsk {
		t.Fatalf("cautious preset mismatch: %+v", p)
	}
	ApplyProfilePreset(&p, ProfileSmooth)
	if p.Profile != ProfileSmooth || p.Categories.Exec.RoutineChange != ModeAllow ||
		p.Categories.Exec.Background != BgExecByRisk || p.Categories.Write != ModeAllow {
		t.Fatalf("smooth preset mismatch: %+v", p)
	}
	ApplyProfilePreset(&p, ProfileBalanced)
	if p.Profile != ProfileBalanced || p.UnlistedDirectoryDefaults.Read != ModeAsk ||
		p.Categories.Exec.Normal != ModeAllow || p.Categories.Exec.RoutineChange != ModeAsk ||
		p.Categories.Exec.Background != BgExecByRisk {
		t.Fatalf("balanced preset mismatch: %+v", p)
	}
	// Floors stay ask across all presets.
	if p.Categories.Exec.HighRisk != ModeAsk || p.Categories.Exec.Destructive != ModeAsk ||
		p.AutoExecConfigWriteMode != ModeAsk || p.Categories.Herdr.Default != ModeAsk {
		t.Fatalf("preset failed to keep high-risk floors at ask: %+v", p)
	}
	// User directories, tool overrides, and command rules preserved.
	if len(p.Directories) != 1 || p.Tools["muse.read"].Mode != ModeAsk || len(p.CommandRules) != 1 {
		t.Fatalf("preset wiped user rules: dirs=%d tools=%+v cmd=%+v", len(p.Directories), p.Tools, p.CommandRules)
	}
}
