package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/protocol"
	"muse/internal/session"
)

func TestPinnedApprovalLayoutScrollAndPrecedence(t *testing.T) {
	sizes := [][2]int{{120, 40}, {80, 24}, {40, 15}, {30, 10}}
	longDetail := strings.Repeat("詳細說明行 content detail line\n", 25)
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m := layoutModel(t, w, h)
		m.pending = []protocol.Approval{{
			ID:     "cloud-long",
			Title:  "確認執行長細節付款與部署操作",
			Detail: longDetail,
			Options: []protocol.ApprovalOption{
				{Label: "Allow once"},
				{Label: "Deny"},
			},
		}}
		m.pickerOpen = true
		m.pickerDetail = true
		m.layout()
		m.refresh()
		assertLayout(t, "pinned-f2", m, w, h)

		pinStart, pinEnd := m.pinnedApprovalRowRange()
		if pinStart < 0 || pinEnd <= pinStart {
			t.Fatalf("[%dx%d] expected pinned F2 modal row range, got %d..%d", w, h, pinStart, pinEnd)
		}
		if strings.Contains(m.view.View(), "確認執行長細節付款與部署操作") {
			t.Fatalf("[%dx%d] F2 modal leaked into m.view", w, h)
		}
		if !strings.Contains(m.View().Content, "Allow once") {
			t.Fatalf("[%dx%d] pinned F2 modal missing option text:\n%s", w, h, stripANSI(m.View().Content))
		}
		if h >= 15 && !strings.Contains(m.View().Content, "F2") {
			t.Fatalf("[%dx%d] pinned F2 modal missing footer hint:\n%s", w, h, stripANSI(m.View().Content))
		}

		// Local F3 modal with long facts & agent note.
		m2 := layoutModel(t, w, h)
		m2.localPending = []mcp.PendingApproval{{
			ID:            "local-long",
			Nonce:         "n1",
			Tool:          "muse.exec",
			Risk:          mcp.RiskHighRisk,
			CommandOrPath: strings.Repeat("echo long-command ", 10),
			TargetDir:     `C:\some\very\deep\workspace\path`,
			Questions:     mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "partially_reversible"},
			AgentNote: &mcp.ExecDeclaration{
				Reason:   longDetail,
				Scope:    "project",
				Risk:     "high",
				Expected: "ok",
			},
		}}
		m2.localPickerOpen = true
		m2.layout()
		m2.refresh()
		assertLayout(t, "pinned-f3", m2, w, h)
		if strings.Contains(m2.view.View(), "echo long-command") {
			t.Fatalf("[%dx%d] F3 modal leaked into m.view", w, h)
		}
		if h >= 15 && !strings.Contains(m2.View().Content, "F3") {
			t.Fatalf("[%dx%d] pinned F3 modal missing footer hint:\n%s", w, h, stripANSI(m2.View().Content))
		}
	}

	// Official cloud wins over local in pinned slot.
	m := layoutModel(t, 100, 30)
	m.pending = []protocol.Approval{{ID: "c1", Title: "Cloud Title", Options: []protocol.ApprovalOption{{Label: "Yes"}}}}
	m.pickerOpen = true
	m.localPending = []mcp.PendingApproval{{
		ID: "l1", Nonce: "n1", Tool: "muse.exec", Risk: mcp.RiskNormal, CommandOrPath: "echo local-only",
		Questions: mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"},
	}}
	m.localPickerOpen = true
	m.layout()
	m.refresh()
	if got := stripANSI(m.View().Content); !strings.Contains(got, "Cloud Title") || strings.Contains(got, "echo local-only") {
		t.Fatalf("official cloud approval should take pinned slot priority:\n%s", got)
	}

	// Overlay precedence hides pinned modal.
	m.panel.Open = true
	if m.pinnedApprovalVisible() || m.pinnedApprovalRows() != 0 {
		t.Fatal("open panel should hide pinned approval modal")
	}
	m.panel.Open = false
	m.showShortcuts = true
	if m.pinnedApprovalVisible() || m.pinnedApprovalRows() != 0 {
		t.Fatal("shortcuts overlay should hide pinned approval modal")
	}
	m.showShortcuts = false
	m.jobMgr.open = true
	if m.pinnedApprovalVisible() || m.pinnedApprovalRows() != 0 {
		t.Fatal("job manager overlay should hide pinned approval modal")
	}
}

func TestPinnedApprovalCapRowsExactAndWidthBounded(t *testing.T) {
	head := []string{"[badge]"}
	body := []string{"detail-1", "detail-2", "detail-3", "detail-4", "detail-5"}
	tail := []string{"[1] Allow  [2] Deny", "footer hint"}
	for _, maxRows := range []int{0, 1, 2, 3, 4, 5, 6, 8} {
		got := capApprovalBoxLines(head, body, tail, 32, maxRows)
		if maxRows == 0 {
			if got != "" {
				t.Fatalf("maxRows=0 should return empty, got %q", got)
			}
			continue
		}
		lines := strings.Split(got, "\n")
		if len(lines) != maxRows {
			t.Fatalf("maxRows=%d got %d lines:\n%s", maxRows, len(lines), got)
		}
		for i, l := range lines {
			if lw := lipgloss.Width(l); lw > 32 {
				t.Fatalf("maxRows=%d line %d width %d > 32: %q", maxRows, i, lw, l)
			}
		}
		if maxRows >= 5 && (!strings.Contains(got, "[1] Allow") || !strings.Contains(got, "footer hint")) {
			t.Fatalf("maxRows=%d should keep options and footer pinned:\n%s", maxRows, got)
		}
	}
}

func TestPinnedApprovalViewportScrollAndPgSwitcher(t *testing.T) {
	m := layoutModel(t, 100, 30)
	m.lines = nil
	for i := 0; i < 80; i++ {
		m.lines = append(m.lines, fmt.Sprintf("history line %d", i))
	}
	m.pending = []protocol.Approval{
		{ID: "a1", Title: "One", Options: []protocol.ApprovalOption{{Label: "Yes"}}},
		{ID: "a2", Title: "Two", Options: []protocol.ApprovalOption{{Label: "Yes"}}},
	}
	m.pickerOpen = true
	m.pickerOpenedAt = time.Now().Add(-time.Second)
	m.layout()
	m.refresh()
	bottom := m.view.YOffset()

	// Wheel outside modal scrolls viewport.
	m = wheel(m, tea.MouseWheelUp, false, 10, m.bodyTop()+1)
	if m.view.YOffset() >= bottom {
		t.Fatalf("wheel outside pinned modal should scroll up: off=%d bottom=%d", m.view.YOffset(), bottom)
	}
	offAfterOutside := m.view.YOffset()

	// Wheel inside modal is swallowed.
	pinStart, _ := m.pinnedApprovalRowRange()
	m = wheel(m, tea.MouseWheelDown, false, 10, pinStart)
	if m.view.YOffset() != offAfterOutside {
		t.Fatalf("wheel over pinned modal should not scroll viewport: %d -> %d", offAfterOutside, m.view.YOffset())
	}

	// Shift+Up / Shift+Down scroll viewport in F2 modal.
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if m.view.YOffset() >= offAfterOutside {
		t.Fatalf("Shift+Up in F2 modal should scroll up: %d -> %d", offAfterOutside, m.view.YOffset())
	}
	offAfterShiftUp := m.view.YOffset()
	m2, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if m.view.YOffset() <= offAfterShiftUp {
		t.Fatalf("Shift+Down in F2 modal should scroll down: %d -> %d", offAfterShiftUp, m.view.YOffset())
	}

	// PgDn still switches multi-pending item in F2 modal.
	m = pressKey(m, tea.KeyPgDown)
	if m.pickerSelectedID != "a2" {
		t.Fatalf("PgDn in F2 modal should switch to a2, got %q", m.pickerSelectedID)
	}

	// Same Shift+Up/Down & PgUp/PgDn contract in F3 local modal.
	m.pickerOpen = false
	m.localPending = []mcp.PendingApproval{
		{ID: "l1", Nonce: "n1", Tool: "muse.exec", Risk: mcp.RiskNormal, CommandOrPath: "cmd1", Questions: mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"}},
		{ID: "l2", Nonce: "n2", Tool: "muse.exec", Risk: mcp.RiskNormal, CommandOrPath: "cmd2", Questions: mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"}},
	}
	m.localPickerOpen = true
	m.localSelectedID = "l1"
	m.layout()
	m.refresh()
	offBefore := m.view.YOffset()
	m2, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift})
	m = m2.(tuiModel)
	if m.view.YOffset() >= offBefore {
		t.Fatalf("Shift+Up in F3 modal should scroll up: %d -> %d", offBefore, m.view.YOffset())
	}
	m = pressKey(m, tea.KeyPgDown)
	if m.localSelectedID != "l2" {
		t.Fatalf("PgDn in F3 modal should switch to l2, got %q", m.localSelectedID)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestProbeGitStatusAndStaleGuard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not found")
	}
	nonGit := t.TempDir()
	if st := probeGitStatus(nonGit); st.ok {
		t.Fatalf("expected ok=false outside git repo, got %+v", st)
	}

	repo := t.TempDir()
	runGitTest(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "a.txt")
	runGitTest(t, repo, "commit", "-m", "init")

	clean := probeGitStatus(repo)
	if !clean.ok || clean.branch != "main" || clean.dirty || clean.detached {
		t.Fatalf("expected clean main branch, got %+v", clean)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirty := probeGitStatus(repo)
	if !dirty.ok || dirty.branch != "main" || !dirty.dirty {
		t.Fatalf("expected dirty main branch, got %+v", dirty)
	}
	runGitTest(t, repo, "checkout", "--detach", "HEAD")
	det := probeGitStatus(repo)
	if !det.ok || !det.detached || len(det.branch) != 7 || !det.dirty {
		t.Fatalf("expected detached dirty short SHA, got %+v", det)
	}

	// Stale gitStatusMsg for another root must be ignored.
	m := layoutModel(t, 120, 30)
	cur := config.CurrentProject()
	m.git = gitStatus{root: cur, branch: "current", ok: true}
	mm, _ := m.Update(gitStatusMsg{status: gitStatus{root: filepath.Join(nonGit, "other"), branch: "stale", ok: true}})
	m = mm.(tuiModel)
	if m.git.branch != "current" {
		t.Fatalf("stale gitStatusMsg overwrote branch: %q", m.git.branch)
	}
	mm, _ = m.Update(gitStatusMsg{status: gitStatus{root: cur, branch: "fresh", dirty: true, ok: true}})
	m = mm.(tuiModel)
	if m.git.branch != "fresh" || !m.git.dirty {
		t.Fatalf("matching gitStatusMsg not applied: %+v", m.git)
	}
}

func TestHeaderLinesWithMeta(t *testing.T) {
	sess := session.Session{ID: "s1", Title: "muse: demo"}
	hc := session.HCStatus{Found: true, Name: "muse", Address: "t1"}
	git := gitStatus{root: config.CurrentProject(), branch: "feat/demo", dirty: true, ok: true}
	h := headerLinesWithMeta(sess, true, hc, 200, git, "[Approvals locked]")
	l0 := stripANSI(h[0])
	for _, want := range []string{"Session: muse: demo", "⎇ feat/demo*", "[Approvals locked]"} {
		if !strings.Contains(l0, want) {
			t.Fatalf("wide header missing %q: %q", want, l0)
		}
	}
	for _, l := range h {
		if lipgloss.Width(l) > 200 {
			t.Fatalf("wide header overflow: %q", stripANSI(l))
		}
	}

	// Narrow width preserves Session: and never overflows.
	hn := headerLinesWithMeta(sess, true, hc, 60, git, "[Approvals paused]")
	if !strings.Contains(stripANSI(hn[0]), "Session: muse: demo") {
		t.Fatalf("narrow header chopped session: %q", stripANSI(hn[0]))
	}
	for _, l := range hn {
		if lipgloss.Width(l) > 60 {
			t.Fatalf("narrow header overflow (%d > 60): %q", lipgloss.Width(l), stripANSI(l))
		}
	}
}

func TestQuietScrollbarAndSidebarMCPWidth(t *testing.T) {
	short := renderWithScrollbar("a\nb\nc", 10, 5, 3, 0)
	if strings.Contains(short, "█") || strings.Contains(short, "│") {
		t.Fatalf("non-scrollable content should omit scrollbar thumb/track:\n%q", short)
	}
	tall := renderWithScrollbar("a\nb\nc\nd\ne", 10, 5, 20, 4)
	if !strings.Contains(tall, "█") || !strings.Contains(tall, "│") {
		t.Fatalf("scrollable content should show scrollbar thumb and track:\n%q", tall)
	}

	states := []mcp.FileMCPState{
		{Running: true, Daemon: true, URL: "https://example"},
		{Running: true, URL: "https://example"},
		{Running: true},
		{Attempted: true, Err: "another muse owns :8765"},
		{Attempted: true, Err: "bind failed"},
		{},
	}
	keys := []string{
		"sidebar.mcp.running_daemon",
		"sidebar.mcp.running",
		"sidebar.mcp.running_noserve",
		"sidebar.mcp.busy",
		"sidebar.mcp.stopped",
		"sidebar.mcp.idle",
	}
	origLang := i18n.CurrentLang()
	defer i18n.ApplyLang(origLang)
	for _, lang := range []string{"zh-TW", "en"} {
		i18n.ApplyLang(lang)
		for _, k := range keys {
			val := i18n.T(k)
			if val == k || val == "" {
				t.Fatalf("lang=%s missing i18n key %q", lang, k)
			}
			if lipgloss.Width(val) > 25 {
				t.Fatalf("lang=%s key %q too wide (%d > 25): %q", lang, k, lipgloss.Width(val), val)
			}
		}
		for _, st := range states {
			got := sidebarFileMCPText(st)
			if w := lipgloss.Width(got); w > 25 {
				t.Fatalf("lang=%s sidebarFileMCPText(%+v) width %d > 25: %q", lang, st, w, got)
			}
		}
	}

	m := layoutModel(t, 130, 35)
	m.sidebarOpen = true
	m.git = gitStatus{root: config.CurrentProject(), branch: "main", dirty: true, ok: true}
	m.localLocked = true
	sb := m.renderSidebar(20)
	if !strings.Contains(stripANSI(sb), "⎇ main*") {
		t.Fatalf("sidebar missing git badge:\n%s", stripANSI(sb))
	}
	if !strings.Contains(stripANSI(sb), i18n.T("[授權已鎖定]")) {
		t.Fatalf("sidebar missing approval lock badge:\n%s", stripANSI(sb))
	}
	for i, line := range strings.Split(sb, "\n") {
		if w := lipgloss.Width(line); w > sidebarWidth {
			t.Fatalf("sidebar line %d width %d > %d: %q", i, w, sidebarWidth, stripANSI(line))
		}
	}
}

func TestPinnedApprovalLivePendingCountLayout(t *testing.T) {
	// F2 cloud approval: 1 -> 2 -> 1 while modal stays open and prevID remains selected.
	m := layoutModel(t, 100, 30)
	a1 := protocol.Approval{ID: "a1", Title: "Cloud One", Options: []protocol.ApprovalOption{{Label: "Allow"}, {Label: "Deny"}}}
	a2 := protocol.Approval{ID: "a2", Title: "Cloud Two", Options: []protocol.ApprovalOption{{Label: "Allow"}, {Label: "Deny"}}}

	mm, _ := m.Update(approvalsMsg{pending: []protocol.Approval{a1}})
	m = mm.(tuiModel)
	if !m.pickerOpen || m.pickerSelectedID != "a1" {
		t.Fatalf("expected F2 modal open on a1, open=%v id=%q", m.pickerOpen, m.pickerSelectedID)
	}
	assertLayout(t, "f2-live-1", m, 100, 30)
	f2Rows1 := m.pinnedApprovalRows()
	f2ViewH1 := m.view.Height()

	mm, _ = m.Update(approvalsMsg{pending: []protocol.Approval{a1, a2}})
	m = mm.(tuiModel)
	if m.pickerSelectedID != "a1" {
		t.Fatalf("expected selected ID a1 preserved on 1->2, got %q", m.pickerSelectedID)
	}
	assertLayout(t, "f2-live-1to2", m, 100, 30)
	if m.pinnedApprovalRows() <= f2Rows1 {
		t.Fatalf("expected F2 pinned rows to grow on 1->2: %d -> %d", f2Rows1, m.pinnedApprovalRows())
	}
	if m.view.Height() >= f2ViewH1 {
		t.Fatalf("expected F2 viewport height to shrink on 1->2: %d -> %d", f2ViewH1, m.view.Height())
	}

	mm, _ = m.Update(approvalsMsg{pending: []protocol.Approval{a1}})
	m = mm.(tuiModel)
	if m.pickerSelectedID != "a1" {
		t.Fatalf("expected selected ID a1 preserved on 2->1, got %q", m.pickerSelectedID)
	}
	assertLayout(t, "f2-live-2to1", m, 100, 30)
	if m.pinnedApprovalRows() != f2Rows1 || m.view.Height() != f2ViewH1 {
		t.Fatalf("expected F2 geometry restored on 2->1: rows %d!=%d viewH %d!=%d",
			m.pinnedApprovalRows(), f2Rows1, m.view.Height(), f2ViewH1)
	}

	// F3 local approval: 1 -> 2 -> 1 while modal stays open and prevID remains selected.
	ml := layoutModel(t, 100, 30)
	l1 := mcp.PendingApproval{
		ID: "l1", Nonce: "n1", Tool: "muse.exec", Risk: mcp.RiskNormal, CommandOrPath: "echo one",
		Questions: mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"},
	}
	l2 := mcp.PendingApproval{
		ID: "l2", Nonce: "n2", Tool: "muse.exec", Risk: mcp.RiskNormal, CommandOrPath: "echo two",
		Questions: mcp.ThreeQuestions{ImpactScope: "in_project", NetworkEffect: "local_only", Reversibility: "reversible"},
	}

	mm, _ = ml.Update(localApprovalsMsg{state: mcp.AdminApprovalsState{Pending: []mcp.PendingApproval{l1}, PolicyStatus: "ok"}})
	ml = mm.(tuiModel)
	if !ml.localPickerOpen || ml.localSelectedID != "l1" {
		t.Fatalf("expected F3 modal open on l1, open=%v id=%q", ml.localPickerOpen, ml.localSelectedID)
	}
	assertLayout(t, "f3-live-1", ml, 100, 30)
	f3Rows1 := ml.pinnedApprovalRows()
	f3ViewH1 := ml.view.Height()

	mm, _ = ml.Update(localApprovalsMsg{state: mcp.AdminApprovalsState{Pending: []mcp.PendingApproval{l1, l2}, PolicyStatus: "ok"}})
	ml = mm.(tuiModel)
	if ml.localSelectedID != "l1" {
		t.Fatalf("expected selected ID l1 preserved on 1->2, got %q", ml.localSelectedID)
	}
	assertLayout(t, "f3-live-1to2", ml, 100, 30)
	if ml.pinnedApprovalRows() <= f3Rows1 {
		t.Fatalf("expected F3 pinned rows to grow on 1->2: %d -> %d", f3Rows1, ml.pinnedApprovalRows())
	}
	if ml.view.Height() >= f3ViewH1 {
		t.Fatalf("expected F3 viewport height to shrink on 1->2: %d -> %d", f3ViewH1, ml.view.Height())
	}

	mm, _ = ml.Update(localApprovalsMsg{state: mcp.AdminApprovalsState{Pending: []mcp.PendingApproval{l1}, PolicyStatus: "ok"}})
	ml = mm.(tuiModel)
	if ml.localSelectedID != "l1" {
		t.Fatalf("expected selected ID l1 preserved on 2->1, got %q", ml.localSelectedID)
	}
	assertLayout(t, "f3-live-2to1", ml, 100, 30)
	if ml.pinnedApprovalRows() != f3Rows1 || ml.view.Height() != f3ViewH1 {
		t.Fatalf("expected F3 geometry restored on 2->1: rows %d!=%d viewH %d!=%d",
			ml.pinnedApprovalRows(), f3Rows1, ml.view.Height(), f3ViewH1)
	}

	// F3 tamperChanged while modal open and 1 -> 0 while already tampered.
	mm, _ = ml.Update(localApprovalsMsg{state: mcp.AdminApprovalsState{Pending: []mcp.PendingApproval{l1}, PolicyStatus: "hash_mismatch"}})
	ml = mm.(tuiModel)
	assertLayout(t, "f3-live-tamper", ml, 100, 30)
	gotH := ml.view.Height()
	ml.layout()
	if ml.view.Height() != gotH {
		t.Fatalf("expected F3 viewport height synced after tamperChanged: got %d, want %d", gotH, ml.view.Height())
	}
	mm, _ = ml.Update(localApprovalsMsg{state: mcp.AdminApprovalsState{Pending: nil, PolicyStatus: "hash_mismatch"}})
	ml = mm.(tuiModel)
	assertLayout(t, "f3-live-tamper-1to0", ml, 100, 30)
	gotH = ml.view.Height()
	ml.layout()
	if ml.view.Height() != gotH {
		t.Fatalf("expected F3 viewport height synced after 1->0 while tampered: got %d, want %d", gotH, ml.view.Height())
	}
}
