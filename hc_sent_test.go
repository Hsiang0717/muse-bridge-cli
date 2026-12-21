package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Plain text by default; "message_prefix": true restores the
// legacy [project: ...] / [via hc] lines.
func TestOutgoingMessagePrefix(t *testing.T) {
	loadConfig()
	cfgMu.Lock()
	old := cfgVal.MessagePrefix
	cfgVal.MessagePrefix = false
	cfgMu.Unlock()
	defer func() {
		cfgMu.Lock()
		cfgVal.MessagePrefix = old
		cfgMu.Unlock()
	}()

	if got := outgoingMessage("hello", true); got != "hello" {
		t.Fatalf("default must be plain text: %q", got)
	}
	if got := outgoingMessage("hello", false); got != "hello" {
		t.Fatalf("default must be plain text: %q", got)
	}

	cfgMu.Lock()
	cfgVal.MessagePrefix = true
	cfgMu.Unlock()
	got := outgoingMessage("hello", true)
	if !strings.HasPrefix(got, "[project: ") ||
		!strings.Contains(got, "\n[via hc]\nhello") {
		t.Fatalf("legacy prefix not restored: %q", got)
	}
	got = outgoingMessage("hello", false)
	if strings.Contains(got, "[via hc]") || !strings.HasSuffix(got, "\nhello") {
		t.Fatalf("tui legacy prefix wrong: %q", got)
	}
}

// hc origin is labelled from the local fingerprint record, so the
// message body stays plain; unrelated (web/phone) text is not
// mislabelled.
func TestHCSentFingerprintLabel(t *testing.T) {
	hcSentPathOverride = filepath.Join(t.TempDir(), "hc.jsonl")
	defer func() { hcSentPathOverride = "" }()

	recordHCSent("請 review 這個 PR")
	if !wasSentViaHC("請 review 這個 PR") {
		t.Fatal("recorded hc message not recognised")
	}
	// Normalization: whitespace/markdown differences still match.
	if !wasSentViaHC("請 review 這個 PR。") {
		t.Fatal("normalized match failed")
	}
	if wasSentViaHC("我在手機上打的") {
		t.Fatal("unrelated message mislabelled as hc")
	}

	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]syncMessage{
		{Seq: 1, ID: "a", Role: "user", Text: "請 review 這個 PR"},
		{Seq: 2, ID: "b", Role: "user", Text: "我在手機上打的"},
	})
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if strings.Count(joined, "⇄ Agent") != 1 || strings.Count(joined, "hc") != 1 {
		t.Fatalf("exactly one Agent [hc] turn role expected:\n%s", joined)
	}
	if strings.Count(joined, "● You") != 1 {
		t.Fatalf("exactly one You turn role expected:\n%s", joined)
	}
	if strings.Contains(joined, "[via hc]") || strings.Contains(joined, "[project:") {
		t.Fatalf("no machine markers expected:\n%s", joined)
	}
}
