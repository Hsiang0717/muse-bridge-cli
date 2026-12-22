package mcp

import (
	"encoding/json"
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
