package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"muse/internal/i18n"
)

func TestToastQueueNewestFirstAndDedupeAndCap(t *testing.T) {
	m := layoutModel(t, 100, 30)
	m.enqueueNotice("first", 2)
	m.enqueueNotice("first", 3) // dedupe active, refresh ticks
	m.enqueueNotice("second", 4)
	m.enqueueNotice("third", 2)

	if m.notice != "third" || m.noticeTicks != 2 {
		t.Fatalf("expected newest active third (2), got %q (%d)", m.notice, m.noticeTicks)
	}
	if len(m.noticeQueue) != 2 {
		t.Fatalf("expected 2 queued unread toasts, got %d: %+v", len(m.noticeQueue), m.noticeQueue)
	}
	if got := m.noticeDisplayText(); got != "third (+2)" {
		t.Fatalf("unexpected noticeDisplayText: %q", got)
	}

	m.tickNotice() // 2 -> 1
	m.tickNotice() // 1 -> 0, resume second (4)
	if m.notice != "second" || m.noticeTicks != 4 || len(m.noticeQueue) != 1 {
		t.Fatalf("expected resumed second (4) with 1 remaining, got %q (%d) q=%+v", m.notice, m.noticeTicks, m.noticeQueue)
	}
	for i := 0; i < 4; i++ {
		m.tickNotice()
	}
	if m.notice != "first" || m.noticeTicks != 3 || len(m.noticeQueue) != 0 {
		t.Fatalf("expected resumed first (3) with empty queue, got %q (%d) q=%+v", m.notice, m.noticeTicks, m.noticeQueue)
	}
	for i := 0; i < 3; i++ {
		m.tickNotice()
	}
	if m.notice != "" || m.noticeDisplayText() != "" {
		t.Fatalf("expected empty notice after expiry, got %q", m.notice)
	}

	// Re-emitting a toast already in backlog promotes it without duplicating.
	m.enqueueNotice("old", 3)
	m.enqueueNotice("mid", 3)
	m.enqueueNotice("old", 5)
	if m.notice != "old" || m.noticeTicks != 5 || len(m.noticeQueue) != 1 || m.noticeQueue[0].text != "mid" {
		t.Fatalf("expected promoted old without duplicate, active=%q(%d) q=%+v", m.notice, m.noticeTicks, m.noticeQueue)
	}

	// Cap keeps newest toastQueueMax items behind active toast.
	m = layoutModel(t, 100, 30)
	for i := 0; i <= toastQueueMax+2; i++ {
		m.enqueueNotice(string(rune('A'+i)), 2)
	}
	if len(m.noticeQueue) != toastQueueMax {
		t.Fatalf("expected queue capped at %d, got %d", toastQueueMax, len(m.noticeQueue))
	}
	if m.notice != "H" || m.noticeQueue[0].text != "G" || m.noticeQueue[toastQueueMax-1].text != "C" {
		t.Fatalf("expected newest active H with G..C queued, got active=%q q=%+v", m.notice, m.noticeQueue)
	}
}

func TestKeybindingsYAMLSwapValidationAndDynamicShortcuts(t *testing.T) {
	// Valid swap between two actions succeeds cleanly.
	cfg, warns := parseKeybindingsYAML(`
# swap sidebar and stash
draft_stash: ctrl+b
sidebar_toggle: [ctrl+s] # trailing comment
`)
	if len(warns) != 0 {
		t.Fatalf("expected no warnings for valid swap, got %v", warns)
	}
	if !cfg.matches("draft_stash", "ctrl+b") || !cfg.matches("sidebar_toggle", "ctrl+s") {
		t.Fatalf("swap not applied: %+v", cfg.byAction)
	}

	// Bare single-char and reserved keys are rejected with warnings.
	cfg2, warns2 := parseKeybindingsYAML(`
draft_stash: x
sidebar_toggle: enter
unknown_action: ctrl+y
`)
	if len(warns2) == 0 {
		t.Fatal("expected warnings for invalid/reserved/unknown keys")
	}
	if !cfg2.matches("draft_stash", "ctrl+s") || !cfg2.matches("sidebar_toggle", "ctrl+b") {
		t.Fatalf("invalid overrides should fall back to defaults: %+v", cfg2.byAction)
	}

	// Collision without swap falls back to defaults.
	cfg3, warns3 := parseKeybindingsYAML(`
draft_stash: ctrl+b
`)
	if len(warns3) == 0 {
		t.Fatal("expected collision warning")
	}
	if !cfg3.matches("draft_stash", "ctrl+s") {
		t.Fatalf("collision should keep defaults: %+v", cfg3.byAction)
	}

	// Home loader reads keybindings.yml and returns defaults when missing.
	tmp := t.TempDir()
	def, defWarns := loadKeybindingsFromHome(tmp)
	if len(defWarns) != 0 || !def.matches("help_shortcuts", "f1") {
		t.Fatalf("missing file should yield defaults without warnings: %+v %v", def, defWarns)
	}
	if err := os.WriteFile(filepath.Join(tmp, keybindingsFileName), []byte("help_shortcuts: f8\ndraft_stash: alt+s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, lWarns := loadKeybindingsFromHome(tmp)
	if len(lWarns) != 0 || !loaded.matches("help_shortcuts", "f8") || !loaded.matches("draft_stash", "alt+s") {
		t.Fatalf("loaded overrides mismatch: %+v %v", loaded.byAction, lWarns)
	}

	// Dynamic shortcut help reflects active bindings and includes B1/B2 hints.
	m := layoutModel(t, 120, 40)
	m.keybindings = loaded
	body := stripANSI(m.renderShortcutsBody())
	if !strings.Contains(body, "F8 / ?") || !strings.Contains(body, "Alt+S") {
		t.Fatalf("dynamic shortcuts visible body missing updated keys:\n%s", body)
	}
	full := stripANSI(strings.Join(shortcutLinesFor(loaded), "\n"))
	if !strings.Contains(full, "Shift+↑ / ↓") || !strings.Contains(full, i18n.T("kb.approval_bg_scroll")) {
		t.Fatalf("dynamic shortcuts full list missing approval bg scroll hint:\n%s", full)
	}

	// Runtime dispatch honors rebound help_shortcuts key (F8 opens and closes).
	mm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyF8})
	m = mm.(tuiModel)
	if !m.showShortcuts {
		t.Fatal("rebound F8 should open shortcuts overlay")
	}
	mm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyF8})
	m = mm.(tuiModel)
	if m.showShortcuts {
		t.Fatal("rebound F8 should close shortcuts overlay")
	}

	// i18n keys exist in both zh-TW and en.
	orig := i18n.CurrentLang()
	defer i18n.ApplyLang(orig)
	for _, lang := range []string{"zh-TW", "en"} {
		i18n.ApplyLang(lang)
		for _, k := range []string{"kb.draft_stash", "kb.approval_bg_scroll", "kb.warn_ignored"} {
			if v := i18n.T(k); v == "" || v == k {
				t.Fatalf("lang=%s missing i18n key %q", lang, k)
			}
		}
	}
}
