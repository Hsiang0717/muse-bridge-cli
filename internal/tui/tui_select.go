package tui

// Mouse text selection + keyboard copy for the conversation area.
//
// Drag with the left button to select (reverse-video highlight);
// release keeps the selection and, by default, copies it
// (config copy_on_release). Ctrl+C copies when a selection exists
// (otherwise it keeps its quit meaning), Ctrl+Shift+C always
// copies, Esc clears the selection, Shift+arrows extend it.
// Copy uses the native clipboard plus an OSC 52 escape (Windows
// Terminal / SSH friendly); either succeeding counts as copied.
//
// Selection coordinates are content coordinates: absolute line
// index in the viewport content + terminal cell column. That keeps
// the selection correct across scrolling, and extraction reads the
// same rendered lines the user sees (ANSI stripped, CJK wide
// runes handled by cell width).

import (
	"fmt"
	"os"
	"strings"

	"github.com/atotto/clipboard"
	"github.com/aymanbagabas/go-osc52/v2"
	tea "charm.land/bubbletea/v2"
	"github.com/mattn/go-runewidth"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/session"
)

// textSelection is an inclusive cell range in content coordinates.
// anchor is where the drag started, head where it currently ends;
// either may come first.
type textSelection struct {
	active   bool
	dragging bool
	moved    bool
	anchorLn int
	anchorCl int
	headLn   int
	headCl   int
}

// ordered returns (startLn, startCl, endLn, endCl) in reading order.
func (s textSelection) ordered() (int, int, int, int) {
	if s.anchorLn < s.headLn ||
		(s.anchorLn == s.headLn && s.anchorCl <= s.headCl) {
		return s.anchorLn, s.anchorCl, s.headLn, s.headCl
	}
	return s.headLn, s.headCl, s.anchorLn, s.anchorCl
}

// lineRange returns the selected cell columns [c1, c2] (inclusive)
// for content line ln, or ok=false when the line is not selected.
// width is the viewport width; middle lines select to the edge.
func (s textSelection) lineRange(ln, width int) (c1, c2 int, ok bool) {
	if !s.active {
		return 0, 0, false
	}
	sl, sc, el, ec := s.ordered()
	if ln < sl || ln > el {
		return 0, 0, false
	}
	c1, c2 = 0, max(width-1, 0)
	if ln == sl {
		c1 = sc
	}
	if ln == el {
		c2 = ec
	}
	if c1 > c2 {
		return 0, 0, false
	}
	return c1, c2, true
}

// --- ANSI-aware cells ---

type termCell struct {
	esc   string // escape sequences preceding the rune
	r     rune
	width int // terminal cells occupied (0, 1, or 2)
	col   int // starting column
}

// parseCells splits a rendered line into cells, keeping ANSI escape
// sequences attached to the rune that follows them. Wide (CJK)
// runes occupy 2 columns; combining marks 0.
func parseCells(line string) []termCell {
	var cells []termCell
	var esc strings.Builder
	col := 0
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == 0x1b {
			// Consume the escape sequence into esc.
			start := i
			i++
			if i < len(runes) && runes[i] == '[' {
				// CSI: until final byte 0x40-0x7e.
				i++
				for i < len(runes) && !(runes[i] >= 0x40 && runes[i] <= 0x7e) {
					i++
				}
			} else if i < len(runes) && runes[i] == ']' {
				// OSC: until BEL or ST.
				i++
				for i < len(runes) && runes[i] != 0x07 &&
					!(runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '\\') {
					i++
				}
				if i < len(runes) && runes[i] == 0x1b {
					i++ // consume the backslash of ST
				}
			}
			// i now at final byte (or past end); loop's i++ moves on.
			esc.WriteString(string(runes[start:min(i+1, len(runes))]))
			continue
		}
		w := runewidth.RuneWidth(r)
		cells = append(cells, termCell{esc: esc.String(), r: r, width: w, col: col})
		esc.Reset()
		col += w
	}
	if esc.Len() > 0 {
		// Trailing escapes (e.g. reset) attach to a zero-width cell
		// so they survive highlight rebuilds.
		cells = append(cells, termCell{esc: esc.String(), r: 0, width: 0, col: col})
	}
	return cells
}

// stripANSI returns the plain text of a rendered line.
func stripANSI(line string) string {
	var b strings.Builder
	for _, c := range parseCells(line) {
		if c.r != 0 {
			b.WriteRune(c.r)
		}
	}
	return b.String()
}

// sliceCellsText extracts plain text for cell columns [c1, c2]
// inclusive. A wide rune is included when either of its cells is
// in range. Columns past the line end contribute nothing (trailing
// padding is trimmed by the caller).
func sliceCellsText(line string, c1, c2 int) string {
	var b strings.Builder
	for _, c := range parseCells(line) {
		if c.r == 0 {
			continue
		}
		end := c.col + max(c.width, 1) - 1
		if end >= c1 && c.col <= c2 {
			b.WriteRune(c.r)
		}
	}
	return b.String()
}

// extractSelectionText reads the selected text from content lines:
// ANSI stripped, trailing spaces trimmed per line, lines joined
// with \n. Leading/trailing empty lines from the drag are dropped.
func extractSelectionText(lines []string, sel textSelection, width int) string {
	if !sel.active {
		return ""
	}
	sl, _, el, _ := sel.ordered()
	sl = max(sl, 0)
	el = min(el, len(lines)-1)
	if sl > el {
		return ""
	}
	var out []string
	for ln := sl; ln <= el; ln++ {
		c1, c2, ok := sel.lineRange(ln, width)
		if !ok {
			out = append(out, "")
			continue
		}
		out = append(out, strings.TrimRight(sliceCellsText(lines[ln], c1, c2), " \t"))
	}
	for len(out) > 0 && out[0] == "" {
		out = out[1:]
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

// highlightLine renders one visible line with the selected cell
// range in reverse video. Original colors are preserved outside
// (and under) the selection; reverse is re-asserted after any
// escape sequence inside the selection so resets cannot cancel it.
func highlightLine(line string, c1, c2 int) string {
	var b strings.Builder
	inSel := false
	for _, c := range parseCells(line) {
		end := c.col + max(c.width, 1) - 1
		selected := c.r != 0 && end >= c1 && c.col <= c2
		b.WriteString(c.esc)
		if selected && !inSel {
			b.WriteString("\x1b[7m")
			inSel = true
		} else if selected && c.esc != "" {
			b.WriteString("\x1b[7m") // esc may have reset attributes
		} else if !selected && inSel {
			b.WriteString("\x1b[27m")
			inSel = false
		}
		if c.r != 0 {
			b.WriteRune(c.r)
		}
	}
	if inSel {
		b.WriteString("\x1b[27m")
	}
	return b.String()
}

// applySelectionHighlight highlights the selected range in the
// visible viewport body. yOffset is the content line at body row 0.
func applySelectionHighlight(body string, sel textSelection, yOffset, width int) string {
	if !sel.active {
		return body
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if c1, c2, ok := sel.lineRange(yOffset+i, width); ok {
			lines[i] = highlightLine(line, c1, c2)
		}
	}
	return strings.Join(lines, "\n")
}

// --- clipboard ---

// clipboardWrite is replaceable in tests. It tries the native
// clipboard and OSC 52; either succeeding is success. OSC 52 is
// what Windows Terminal (and SSH sessions) honor; the native path
// covers terminals that ignore OSC 52.
var clipboardWrite = func(text string) error {
	nativeErr := clipboard.WriteAll(text)
	_, oscErr := osc52.New(text).WriteTo(os.Stdout)
	if nativeErr == nil || oscErr == nil {
		return nil
	}
	return nativeErr
}

// copySelection copies the current selection and reports via the
// footer notice. Returns false when there is nothing to copy.
func (m *tuiModel) copySelection() bool {
	text := extractSelectionText(m.contentLines, m.sel, m.view.Width())
	if text == "" {
		return false
	}
	if err := clipboardWrite(text); err != nil {
		m.setNotice(i18n.T("複製失敗: ") + err.Error())
		return true
	}
	m.setNotice(fmt.Sprintf(i18n.T("已複製 %d 字元（Ctrl+C）"), len([]rune(text))))
	return true
}

// setNotice shows a one-line result/error in the footer instead
// of appending it to the conversation.
func (m *tuiModel) setNotice(s string) {
	m.notice = session.SanitizeDisplayText(strings.TrimSpace(s))
	m.noticeTicks = 4 // ~8s at the 2s tick; long enough to read
}

func (m *tuiModel) clearSelection() {
	m.sel = textSelection{}
}

// screenToContent maps a mouse position in the conversation area
// to content coordinates, clamping to the viewport. ok=false when
// the position is on the scrollbar columns (handled elsewhere).
func (m tuiModel) screenToContent(x, y int) (ln, cl int, ok bool) {
	if x >= m.chatAreaWidth()-scrollbarCols {
		return 0, 0, false
	}
	row := y - m.bodyTop() // header 2 rows + banner?
	row = min(max(row, 0), max(m.view.Height()-1, 0))
	ln = m.view.YOffset() + row
	if total := len(m.contentLines); total > 0 {
		ln = min(ln, total-1)
	}
	cl = min(max(x-m.chatLeftOffset(), 0), max(m.view.Width()-1, 0))
	return ln, cl, true
}

// handleSelectionMouse processes left-button press/motion/release
// for text selection. handled=false lets the caller fall through
// to menu/footer/input handling. Dragging near the top/bottom
// edge auto-scrolls one line per motion event and extends the
// selection into the newly revealed content.
func (m *tuiModel) handleSelectionMouse(msg tea.MouseMsg) (handled bool) {
	ev := msg.Mouse()
	// Release: button may be reported as none.
	if _, isRelease := msg.(tea.MouseReleaseMsg); isRelease {
		if !m.sel.dragging {
			return false
		}
		m.sel.dragging = false
		if !m.sel.moved {
			m.clearSelection() // plain click clears
			return true
		}
		if config.CopyOnRelease() {
			m.copySelection()
		}
		return true
	}
	if ev.Button != tea.MouseLeft {
		return false
	}
	inViewport := ev.Y >= m.bodyTop() && ev.Y < m.bodyTop()+m.view.Height()
	switch msg.(type) {
	case tea.MouseClickMsg:
		if !inViewport || m.showShortcuts {
			return false
		}
		ln, cl, ok := m.screenToContent(ev.X, ev.Y)
		if !ok {
			return false // scrollbar columns
		}
		m.sel = textSelection{
			active: true, dragging: true,
			anchorLn: ln, anchorCl: cl, headLn: ln, headCl: cl,
		}
		return true
	case tea.MouseMotionMsg:
		if !m.sel.dragging {
			return false
		}
		// Auto-scroll at the edges so a drag can extend past the
		// visible range.
		if ev.Y <= m.bodyTop() {
			m.scrollLines(-1)
		} else if ev.Y >= m.bodyTop()+m.view.Height()-1 {
			m.scrollLines(1)
		}
		ln, cl, ok := m.screenToContent(ev.X, ev.Y)
		if !ok {
			cl = max(m.view.Width()-1, 0)
			row := min(max(ev.Y-m.bodyTop(), 0), max(m.view.Height()-1, 0))
			ln = m.view.YOffset() + row
			if total := len(m.contentLines); total > 0 {
				ln = min(ln, total-1)
			}
		}
		m.sel.headLn, m.sel.headCl = ln, cl
		if ln != m.sel.anchorLn || cl != m.sel.anchorCl {
			m.sel.moved = true
		}
		return true
	}
	return false
}

// extendSelectionKeyboard implements Shift+arrows: start a
// selection at the last visible line if none, then move the head.
// The view follows the head when it leaves the visible range.
func (m *tuiModel) extendSelectionKeyboard(key string) {
	if !m.sel.active {
		ln := min(m.view.YOffset()+m.view.Height()-1, max(len(m.contentLines)-1, 0))
		m.sel = textSelection{active: true, moved: true,
			anchorLn: ln, anchorCl: 0, headLn: ln, headCl: 0}
	}
	switch key {
	case "shift+up":
		m.sel.headLn = max(m.sel.headLn-1, 0)
	case "shift+down":
		m.sel.headLn = min(m.sel.headLn+1, max(len(m.contentLines)-1, 0))
	case "shift+left":
		m.sel.headCl = max(m.sel.headCl-1, 0)
	case "shift+right":
		m.sel.headCl = min(m.sel.headCl+1, max(m.view.Width()-1, 0))
	}
	m.sel.moved = true
	// Keep the head visible.
	if m.sel.headLn < m.view.YOffset() {
		m.view.SetYOffset(m.sel.headLn)
		m.syncFollowState()
	} else if m.sel.headLn >= m.view.YOffset()+m.view.Height() {
		m.view.SetYOffset(m.sel.headLn - m.view.Height() + 1)
		m.syncFollowState()
	}
}
