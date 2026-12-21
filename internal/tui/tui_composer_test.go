package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/config"
)

func TestComposerBufferAtomicPasteAndCollisionSafety(t *testing.T) {
	cb := newComposerBuffer()
	cb.SetWidth(40)
	cb.Insert("prefix ")
	big := strings.Join([]string{"l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8", "l9"}, "\n")
	folded, ch := cb.InsertPaste(big)
	if !folded || ch.lines != 9 || ch.label != "[貼上 #1 · 9 行]" {
		t.Fatalf("expected folded 9-line chip, got folded=%v ch=%+v", folded, ch)
	}
	// User manually types the exact same label string — must stay literal.
	cb.Insert(" [貼上 #1 · 9 行] suffix")
	got := cb.ExpandAll()
	want := "prefix " + big + " [貼上 #1 · 9 行] suffix"
	if got != want {
		t.Fatalf("ExpandAll mismatch:\ngot:  %q\nwant: %q", got, want)
	}
	// Cursor moves atomically over chip: left from end stops before literal, etc.
	cb2 := newComposerBuffer()
	cb2.Insert("a")
	cb2.InsertPaste(big)
	cb2.Insert("b")
	if cb2.Cursor() != 3 { // [a, chip, b]
		t.Fatalf("cursor = %d, want 3", cb2.Cursor())
	}
	cb2.MoveLeft() // before 'b'
	cb2.Backspace() // deletes entire chip in 1 step
	if cb2.ExpandAll() != "ab" || cb2.PasteCount() != 0 {
		t.Fatalf("atomic backspace failed: text=%q pastes=%d", cb2.ExpandAll(), cb2.PasteCount())
	}
}

func TestComposerBufferSingleLongLineFoldAndExpandNearest(t *testing.T) {
	cb := newComposerBuffer()
	long := strings.Repeat("x", 850)
	folded, ch := cb.InsertPaste(long)
	if !folded || ch.lines != 1 || ch.runes != 850 || !strings.Contains(ch.label, "850 字") {
		t.Fatalf("expected single long line chip, got folded=%v ch=%+v", folded, ch)
	}
	ok, expanded := cb.ExpandNearest()
	if !ok || expanded.id != ch.id {
		t.Fatalf("ExpandNearest failed: ok=%v ch=%+v", ok, expanded)
	}
	if cb.PasteCount() != 0 || cb.ExpandAll() != long {
		t.Fatalf("expanded content mismatch: pastes=%d len=%d", cb.PasteCount(), len(cb.ExpandAll()))
	}
}

func TestComposerBufferVerticalCursorAndCJKWrap(t *testing.T) {
	cb := newComposerBuffer()
	cb.SetValue("第一行測試文字\n第二行\n第三行比較長")
	// Cursor at end of line 3.
	if !cb.MoveUp(20) {
		t.Fatal("MoveUp from row 2 should succeed")
	}
	if !cb.MoveUp(20) {
		t.Fatal("MoveUp from row 1 should succeed")
	}
	if cb.MoveUp(20) {
		t.Fatal("MoveUp from row 0 should return false for history recall")
	}
	if !cb.MoveDown(20) || !cb.MoveDown(20) {
		t.Fatal("MoveDown through rows should succeed")
	}
	if cb.MoveDown(20) {
		t.Fatal("MoveDown from last row should return false for history recall")
	}
	// Soft-wrap CJK line at narrow width.
	cb2 := newComposerBuffer()
	cb2.SetValue(strings.Repeat("中", 15)) // 30 cells
	cr := cb2.Render(10, 4)
	if cr.TotalRows != 3 {
		t.Fatalf("CJK wrap rows = %d, want 3", cr.TotalRows)
	}
	for _, row := range cr.Rows {
		if w := lipgloss.Width(row); w > 10 {
			t.Fatalf("wrapped row width %d > 10: %q", w, row)
		}
	}
}

func TestComposerBufferScrollIndicatorsAndHeightCap(t *testing.T) {
	cb := newComposerBuffer()
	lines := make([]string, 12)
	for i := range lines {
		lines[i] = fmt.Sprintf("row %d", i)
	}
	cb.SetValue(strings.Join(lines, "\n"))
	maxR := composerMaxRows(24) // min(6, max(2, 6)) = 6
	if maxR != 6 {
		t.Fatalf("composerMaxRows(24) = %d, want 6", maxR)
	}
	cr := cb.Render(40, maxR)
	if len(cr.Rows) != 6 || cr.HiddenAbove != 6 || cr.HiddenBelow != 0 {
		t.Fatalf("bottom scroll render: len=%d above=%d below=%d", len(cr.Rows), cr.HiddenAbove, cr.HiddenBelow)
	}
	cb.CursorStart()
	cr = cb.Render(40, maxR)
	if cr.HiddenAbove != 0 || cr.HiddenBelow != 6 || cr.CursorRow != 0 {
		t.Fatalf("top scroll render: above=%d below=%d curRow=%d", cr.HiddenAbove, cr.HiddenBelow, cr.CursorRow)
	}
}

func TestComposerPasteChipAllExitsExpand(t *testing.T) {
	big := strings.Join([]string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"}, "\n")

	// 1. Submit expands chip
	m := testModel(t)
	sent := make(chan string, 2)
	m.sender = captureSender(sent)
	m2, _ := m.Update(tea.PasteMsg{Content: big})
	m = m2.(tuiModel)
	if m.composer.PasteCount() != 1 {
		t.Fatalf("expected 1 folded chip, got %d", m.composer.PasteCount())
	}
	m2, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	m2, _ = m.Update(cmd())
	m = m2.(tuiModel)
	if got := waitSent(t, sent); got != big {
		t.Fatalf("submit leaked chip:\ngot:  %q\nwant: %q", got, big)
	}
	if len(m.history) == 0 || m.history[len(m.history)-1] != big {
		t.Fatalf("history leaked chip: %v", m.history)
	}

	// 2. Busy queue expands chip
	m = testModel(t)
	m.busy = true
	m2, _ = m.Update(tea.PasteMsg{Content: big})
	m = m2.(tuiModel)
	m2, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	m2, _ = m.Update(cmd())
	m = m2.(tuiModel)
	if len(m.queue) != 1 || m.queue[0] != big {
		t.Fatalf("queue leaked chip: %v", m.queue)
	}

	// 3. Ctrl+O expands chip inline
	m = testModel(t)
	m2, _ = m.Update(tea.PasteMsg{Content: big})
	m = m2.(tuiModel)
	m2, _ = m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	m = m2.(tuiModel)
	if m.composer.PasteCount() != 0 || m.expandedDraft() != big {
		t.Fatalf("Ctrl+O failed: pastes=%d text=%q", m.composer.PasteCount(), m.expandedDraft())
	}

	// 4. /restart RestartState expands chip (via helper)
	m = testModel(t)
	m2, _ = m.Update(tea.PasteMsg{Content: big})
	m = m2.(tuiModel)
	parts := strings.Split(m.expandedDraft(), "\n")
	if len(parts) != 9 || parts[0] != "a1" || config.RestartDraftInput(parts[len(parts)-1]) != "a9" {
		t.Fatalf("restart expanded parts mismatch: %v", parts)
	}
}

func TestComposerPasteBurstFoldsLargeBurst(t *testing.T) {
	m := testModel(t)
	m = typeText(m, "line1")
	m2, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m2.(tuiModel)
	for i := 2; i <= 10; i++ {
		m = typeText(m, fmt.Sprintf("line%d", i))
		if i < 10 {
			m2, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			m = m2.(tuiModel)
		}
	}
	m.foldActivePasteBurst()
	if m.composer.PasteCount() != 1 {
		t.Fatalf("expected large paste burst to fold into 1 chip, got %d", m.composer.PasteCount())
	}
	if !strings.Contains(m.expandedDraft(), "line1\nline2") || !strings.Contains(m.expandedDraft(), "line10") {
		t.Fatalf("folded burst lost lines: %q", m.expandedDraft())
	}
}
