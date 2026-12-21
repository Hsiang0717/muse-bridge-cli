package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"muse/internal/config"

	"muse/internal/session"
)

// Plain text by default; "message_prefix": true restores the
// legacy [project: ...] / [via hc] lines.
func TestOutgoingMessagePrefix(t *testing.T) {
	var old bool
	config.MutateForTest(func(c *config.Config) {
		old = c.MessagePrefix
		c.MessagePrefix = false
	})
	defer func() {
		config.MutateForTest(func(c *config.Config) {
			c.MessagePrefix = old
		})
	}()

	if got := session.OutgoingMessage("hello", true); got != "hello" {
		t.Fatalf("default must be plain text: %q", got)
	}
	if got := session.OutgoingMessage("hello", false); got != "hello" {
		t.Fatalf("default must be plain text: %q", got)
	}

	config.MutateForTest(func(c *config.Config) {
		c.MessagePrefix = true
	})
	got := session.OutgoingMessage("hello", true)
	if !strings.HasPrefix(got, "[project: ") ||
		!strings.Contains(got, "\n[via hc]\nhello") {
		t.Fatalf("legacy prefix not restored: %q", got)
	}
	got = session.OutgoingMessage("hello", false)
	if strings.Contains(got, "[via hc]") || !strings.HasSuffix(got, "\nhello") {
		t.Fatalf("tui legacy prefix wrong: %q", got)
	}
}

// hc origin is labelled from the local fingerprint record, so the
// message body stays plain; unrelated (web/phone) text is not
// mislabelled.
func TestHCSentFingerprintLabel(t *testing.T) {
	prev := session.SetHCSentPathOverride(filepath.Join(t.TempDir(), "hc.jsonl"))
	defer func() { session.SetHCSentPathOverride(prev) }()

	session.RecordHCSent("請 review 這個 PR")
	if !session.WasSentViaHC("請 review 這個 PR") {
		t.Fatal("recorded hc message not recognised")
	}
	// Normalization: whitespace/markdown differences still match.
	if !session.WasSentViaHC("請 review 這個 PR。") {
		t.Fatal("normalized match failed")
	}
	if session.WasSentViaHC("我在手機上打的") {
		t.Fatal("unrelated message mislabelled as hc")
	}

	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]session.SyncMessage{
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
