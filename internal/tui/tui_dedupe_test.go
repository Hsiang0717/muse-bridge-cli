package tui

// Regression tests for the screenshot bugs: duplicated assistant
// message after a !shell block (sync echo not deduped), duplicated
// streamed line (cumulative delta chunk), two placeholder lines /
// stale frame rows, and header truncation.

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"muse/internal/session"
)

func dedupeModel(t *testing.T, w, h int) tuiModel {
	t.Helper()
	m := layoutModel(t, w, h)
	m.lines = nil
	m.refresh()
	return m
}

func countOccurrences(m tuiModel, substr string) int {
	return strings.Count(stripANSI(strings.Join(m.lines, "\n")), substr)
}

// Partial -> final (delta transcript) -> sync echo (history text
// with different markdown/whitespace) must render exactly once,
// even when a !shell block lands between final and sync.
func TestSyncEchoAfterShellNotDuplicated(t *testing.T) {
	m := dedupeModel(t, 200, 50)
	m.rememberEcho("user", "單行指令看得到嗎")
	reply := "看不到。\n\n- `/session new` 切換後，訊息會出現在那個 session 裡\n- `/help` 這些純本機"
	m.lines = append(m.lines, museStyle.Render("Muse"), m.renderMarkdown(reply), "")
	m.rememberEcho("assistant", reply)
	// User runs !cls; shell block appends at the end.
	m.appendShellBlock(shellMsg{cmd: "cls"})
	// Sync poll now delivers user+assistant echoes; history text
	// differs in markdown spacing from the delta transcript.
	added := m.renderSync([]session.SyncMessage{
		{Seq: 10, ID: "u1", Role: "user", Text: "[project: C:\\proj]\n單行指令看得到嗎"},
		{Seq: 11, ID: "a1", Role: "assistant", Text: "看不到。\n- /session new 切換後，訊息會出現在那個 session 裡\n- /help 這些純本機"},
	})
	if added != 0 {
		t.Fatalf("sync echo added %d messages, want 0", added)
	}
	if n := countOccurrences(m, "session new"); n != 1 {
		t.Fatalf("assistant message rendered %d times, want 1:\n%s", n, strings.Join(m.lines, "\n"))
	}
	// A genuinely new message with a higher seq still renders,
	// even with identical text.
	added = m.renderSync([]session.SyncMessage{
		{Seq: 12, ID: "a2", Role: "assistant", Text: "看不到。\n- /session new 切換後，訊息會出現在那個 session 裡\n- /help 這些純本機"},
	})
	if added != 1 {
		t.Fatalf("new identical message added %d, want 1", added)
	}
}

// Unstable message IDs across polls: fingerprint + seq watermark
// stops re-appending the same synced message.
func TestSyncUnstableIDsNotDuplicated(t *testing.T) {
	m := dedupeModel(t, 120, 40)
	msg := session.SyncMessage{Seq: 5, ID: "rand-1", Role: "assistant", Text: "這是從網頁送來的回覆內容，夠長可以辨識。"}
	if added := m.renderSync([]session.SyncMessage{msg}); added != 1 {
		t.Fatalf("first sync added %d", added)
	}
	msg.ID = "rand-2" // same message, new id next poll
	if added := m.renderSync([]session.SyncMessage{msg}); added != 0 {
		t.Fatalf("second sync added %d, want 0", added)
	}
}

// Esc-interrupted partial is replaced in place by the completed
// history reply, not appended as a second copy.
func TestInterruptedPartialReplacedByFinal(t *testing.T) {
	m := dedupeModel(t, 120, 40)
	m.busy = true
	m.gen = 1
	m.stream = "一個例外：如果多行文字第一行以 / 開頭，程式就不當指令"
	mm, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = mm.(tuiModel)
	if m.pendingPartial == nil {
		t.Fatal("pendingPartial not recorded on interrupt")
	}
	final := "一個例外：如果多行文字第一行以 / 開頭，程式就不當指令，會整段當一般訊息送給我。"
	added := m.renderSync([]session.SyncMessage{
		{Seq: 7, ID: "a9", Role: "assistant", Text: final},
	})
	if added != 1 {
		t.Fatalf("final added %d", added)
	}
	if n := countOccurrences(m, "一個例外"); n != 1 {
		t.Fatalf("partial+final rendered %d times:\n%s", n, strings.Join(m.lines, "\n"))
	}
	if strings.Contains(strings.Join(m.lines, "\n"), "已中斷") {
		t.Fatal("interrupt note should be replaced by final")
	}
}

// Shell output arriving while busy is deferred until after the
// reply, as its own block, never interleaved into the stream.
func TestShellDeferredWhileBusy(t *testing.T) {
	m := dedupeModel(t, 120, 40)
	m.busy = true
	m.gen = 1
	m.stream = "回覆串流中"
	mm, _ := m.Update(shellMsg{cmd: "cls", out: "shell-output"})
	m = mm.(tuiModel)
	if len(m.pendingShell) != 1 || countOccurrences(m, "shell-output") != 0 {
		t.Fatalf("shell not deferred: pending=%d lines=%v", len(m.pendingShell), m.lines)
	}
	mm, _ = m.Update(replyMsg{gen: 1, text: "最終回覆內容在這裡"})
	m = mm.(tuiModel)
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if strings.Index(joined, "最終回覆") > strings.Index(joined, "! cls") {
		t.Fatalf("shell block should follow reply:\n%s", joined)
	}
	if countOccurrences(m, "shell-output") != 1 {
		t.Fatalf("shell output count wrong:\n%s", joined)
	}
}

func TestMergeDeltaNoDuplication(t *testing.T) {
	cases := []struct{ acc, chunk, want string }{
		{"", "abc", "abc"},
		{"abc", "def", "abcdef"},
		{"abc", "abcdef", "abcdef"}, // cumulative snapshot
		{"abcdef", "def", "abcdef"}, // retransmitted chunk
		{"開頭，程式就不當指令", "開頭，程式就不當指令，會整段送給我", "開頭，程式就不當指令，會整段送給我"},
		{"abcdefghij", "efghijXYZ", "abcdefghijXYZ"}, // boundary overlap
		{"abc", "", "abc"},
	}
	for _, c := range cases {
		if got := session.MergeDelta(c.acc, c.chunk); got != c.want {
			t.Errorf("mergeDelta(%q,%q) = %q, want %q", c.acc, c.chunk, got, c.want)
		}
	}
}

// Placeholder is one line, empty draft reserves no rows, and the
// frame is exactly terminal height with no line over width, at
// screenshot-like and narrow sizes.
func TestPlaceholderSingleLineAndFrame(t *testing.T) {
	for _, sz := range [][2]int{{200, 50}, {140, 40}, {80, 24}} {
		m := layoutModel(t, sz[0], sz[1])
		m.multiLines = []string{""} // accidental Ctrl+J on empty input
		m.layout()
		m.refresh()
		for tick := 0; tick < 24; tick++ {
			m.placeholderTick = tick
			m.updatePlaceholder()
			if strings.Contains(m.input.Placeholder, "\n") {
				t.Fatalf("placeholder has newline: %q", m.input.Placeholder)
			}
		}
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) != sz[1] {
			t.Fatalf("%dx%d frame height %d", sz[0], sz[1], len(lines))
		}
		promptLines := 0
		for i, l := range lines {
			if lipgloss.Width(l) > sz[0] {
				t.Fatalf("%dx%d line %d width %d", sz[0], sz[1], i, lipgloss.Width(l))
			}
			plain := stripANSI(l)
			if strings.HasPrefix(plain, "> ") || strings.HasPrefix(plain, "│ > ") {
				promptLines++
			}
		}
		if promptLines != 1 {
			t.Fatalf("%dx%d prompt lines %d, want 1:\n%s", sz[0], sz[1], promptLines, stripANSI(view))
		}
	}
}

// Header shows session label intact at wide width and ellipsizes
// the project name (not the session) when narrow.
func TestHeaderSessionIntact(t *testing.T) {
	m := layoutModel(t, 200, 50)
	h := headerLines(m.sess, true, m.hc, 200)
	if !strings.Contains(stripANSI(h[0]), "Session: "+m.sess.Title) {
		t.Fatalf("wide header lost session: %q", stripANSI(h[0]))
	}
	if !strings.Contains(stripANSI(h[1]), "hc: muse@t8m live") {
		t.Fatalf("header line2 missing hc: %q", stripANSI(h[1]))
	}
	h = headerLines(session.Session{ID: "x", Title: "muse: muse-agent"}, true, m.hc, 80)
	if !strings.Contains(stripANSI(h[0]), "Session: muse: muse-agent") {
		t.Fatalf("narrow header chopped session: %q", stripANSI(h[0]))
	}
	for _, l := range h {
		if lipgloss.Width(l) > 80 {
			t.Fatalf("header overflow: %q", stripANSI(l))
		}
	}
}
