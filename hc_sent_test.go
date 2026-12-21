package main

import (
	"path/filepath"
	"strings"
	"testing"

	cfg "muse/internal/config"
)

// Plain text by default; "message_prefix": true restores the
// legacy [project: ...] / [via hc] lines.
func TestOutgoingMessagePrefix(t *testing.T) {
	var old bool
	cfg.MutateForTest(func(c *cfg.Config) {
		old = c.MessagePrefix
		c.MessagePrefix = false
	})
	defer func() {
		cfg.MutateForTest(func(c *cfg.Config) {
			c.MessagePrefix = old
		})
	}()

	if got := outgoingMessage("hello", true); got != "hello" {
		t.Fatalf("default must be plain text: %q", got)
	}
	if got := outgoingMessage("hello", false); got != "hello" {
		t.Fatalf("default must be plain text: %q", got)
	}

	cfg.MutateForTest(func(c *cfg.Config) {
		c.MessagePrefix = true
	})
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
	prev := setHCSentPathOverride(filepath.Join(t.TempDir(), "hc.jsonl"))
	defer func() { setHCSentPathOverride(prev) }()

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
