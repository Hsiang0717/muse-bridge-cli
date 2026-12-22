package tui

// Pure-logic editable multi-line composer with atomic paste placeholder
// chips, soft-wrap CJK-aware cursor navigation, internal vertical scrolling,
// and a single collision-free ExpandAll() exit. Zero TTY dependencies.

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/i18n"
)

const (
	pasteFoldLines = 8
	pasteFoldRunes = 800
)

type composerCell struct {
	r       rune
	pasteID int // 0 = normal rune / '\n'; >0 = atomic paste chip referencing pastes[pasteID]
}

type pasteChunk struct {
	id    int
	text  string
	lines int
	runes int
	label string
}

type visualSpan struct {
	startPos int // inclusive cell index
	endPos   int // exclusive cell index
	cols     []int
	endCol   int // column immediately after endPos-1 (where cursor sits at end of row)
	text     string
	hasNL    bool // ends at a hard newline (cursor at endPos sits on next row)
}

type composerRender struct {
	Rows        []string
	HiddenAbove int
	HiddenBelow int
	CursorRow   int
	CursorCol   int
	TotalRows   int
}

type composerBuffer struct {
	cells       []composerCell
	pos         int
	pastes      map[int]pasteChunk
	nextPasteID int
	scrollOff   int
	desiredCol  int
	hasDesired  bool
	placeholder string
	focused     bool
	width       int
	maxRows     int
}

func newComposerBuffer() composerBuffer {
	return composerBuffer{
		width:   40,
		maxRows: 4,
	}
}

func composerMaxRows(termHeight int) int {
	return min(6, max(2, termHeight/4))
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func countTextMetrics(s string) (lines, runes int) {
	lines = strings.Count(s, "\n") + 1
	runes = utf8.RuneCountInString(s)
	return lines, runes
}

func formatPasteChipLabel(id, lines, runes int) string {
	if lines >= pasteFoldLines {
		return fmt.Sprintf(i18n.T("[貼上 #%d · %d 行]"), id, lines)
	}
	return fmt.Sprintf(i18n.T("[貼上 #%d · %d 字]"), id, runes)
}

func cellDisplay(c composerCell, pastes map[int]pasteChunk) (text string, width int) {
	if c.pasteID > 0 {
		if ch, ok := pastes[c.pasteID]; ok {
			return ch.label, max(lipgloss.Width(ch.label), 1)
		}
		return "", 0
	}
	if c.r == '\t' {
		return "  ", 2
	}
	s := string(c.r)
	w := lipgloss.Width(s)
	if w < 1 {
		w = 1
	}
	return s, w
}

func (b *composerBuffer) SetFocused(on bool) { b.focused = on }
func (b composerBuffer) Focused() bool       { return b.focused }
func (b *composerBuffer) Focus() tea.Cmd     { b.focused = true; return nil }
func (b *composerBuffer) Blur()              { b.focused = false }
func (b *composerBuffer) SetWidth(w int)     { b.width = max(w, 10) }
func (b composerBuffer) Width() int          { return max(b.width, 10) }
func (b *composerBuffer) SetMaxRows(n int)   { b.maxRows = max(n, 1) }

func (b *composerBuffer) Reset() {
	b.cells = nil
	b.pos = 0
	b.pastes = nil
	b.nextPasteID = 0
	b.scrollOff = 0
	b.hasDesired = false
}

func (b *composerBuffer) SetValue(s string) {
	s = normalizeNewlines(s)
	b.cells = nil
	b.pastes = nil
	b.nextPasteID = 0
	b.scrollOff = 0
	b.hasDesired = false
	for _, r := range s {
		b.cells = append(b.cells, composerCell{r: r})
	}
	b.pos = len(b.cells)
}

func (b composerBuffer) IsEmpty() bool {
	return len(b.cells) == 0
}

func (b composerBuffer) HasVisibleContent() bool {
	return strings.TrimSpace(b.ExpandAll()) != ""
}

func (b composerBuffer) HasPaste() bool {
	for _, c := range b.cells {
		if c.pasteID > 0 {
			return true
		}
	}
	return false
}

func (b composerBuffer) HasNewline() bool {
	for _, c := range b.cells {
		if c.pasteID > 0 {
			if ch, ok := b.pastes[c.pasteID]; ok && strings.Contains(ch.text, "\n") {
				return true
			}
			continue
		}
		if c.r == '\n' {
			return true
		}
	}
	return false
}

func (b composerBuffer) LineCount() int {
	n := 1
	for _, c := range b.cells {
		if c.pasteID == 0 && c.r == '\n' {
			n++
		}
	}
	return n
}

func (b composerBuffer) PasteCount() int {
	n := 0
	for _, c := range b.cells {
		if c.pasteID > 0 {
			n++
		}
	}
	return n
}

// ExpandAll is the SINGLE exit point that expands all structured paste chips
// back into their raw text. It never matches display labels via regex, so
// user-typed text like "[貼上 #1 · 42 行]" never collides with real chips.
func (b composerBuffer) ExpandAll() string {
	var sb strings.Builder
	for _, c := range b.cells {
		if c.pasteID > 0 {
			if ch, ok := b.pastes[c.pasteID]; ok {
				sb.WriteString(ch.text)
			}
			continue
		}
		sb.WriteRune(c.r)
	}
	return sb.String()
}

// DisplayText returns the visual buffer text with chip labels inline.
// Never pass DisplayText() to the model, shell, queue, history, or editor.
func (b composerBuffer) DisplayText() string {
	var sb strings.Builder
	for _, c := range b.cells {
		if c.pasteID > 0 {
			if ch, ok := b.pastes[c.pasteID]; ok {
				sb.WriteString(ch.label)
			}
			continue
		}
		sb.WriteRune(c.r)
	}
	return sb.String()
}

func (b composerBuffer) Cursor() int { return b.pos }

func (b *composerBuffer) SetCursor(pos int) {
	b.pos = min(max(pos, 0), len(b.cells))
	b.hasDesired = false
}

func (b *composerBuffer) CursorStart() { b.SetCursor(0) }
func (b *composerBuffer) CursorEnd()   { b.SetCursor(len(b.cells)) }

func (b *composerBuffer) insertCellsAt(pos int, added []composerCell) {
	if len(added) == 0 {
		return
	}
	pos = min(max(pos, 0), len(b.cells))
	next := make([]composerCell, 0, len(b.cells)+len(added))
	next = append(next, b.cells[:pos]...)
	next = append(next, added...)
	next = append(next, b.cells[pos:]...)
	b.cells = next
	b.pos = pos + len(added)
	b.hasDesired = false
}

func (b *composerBuffer) Insert(text string) {
	text = normalizeNewlines(text)
	if text == "" {
		return
	}
	added := make([]composerCell, 0, utf8.RuneCountInString(text))
	for _, r := range text {
		added = append(added, composerCell{r: r})
	}
	b.insertCellsAt(b.pos, added)
}

func (b *composerBuffer) InsertNewline() {
	b.insertCellsAt(b.pos, []composerCell{{r: '\n'}})
}

func (b *composerBuffer) allocPaste(text string) pasteChunk {
	if b.pastes == nil {
		b.pastes = map[int]pasteChunk{}
	}
	b.nextPasteID++
	lines, runes := countTextMetrics(text)
	ch := pasteChunk{
		id:    b.nextPasteID,
		text:  text,
		lines: lines,
		runes: runes,
		label: formatPasteChipLabel(b.nextPasteID, lines, runes),
	}
	b.pastes[ch.id] = ch
	return ch
}

// InsertPaste inserts pasted text. When lines >= pasteFoldLines or
// runes >= pasteFoldRunes, it folds into a single atomic paste chip.
func (b *composerBuffer) InsertPaste(text string) (folded bool, chunk pasteChunk) {
	text = normalizeNewlines(text)
	lines, runes := countTextMetrics(text)
	if lines >= pasteFoldLines || runes >= pasteFoldRunes {
		ch := b.allocPaste(text)
		b.insertCellsAt(b.pos, []composerCell{{pasteID: ch.id}})
		return true, ch
	}
	b.Insert(text)
	return false, pasteChunk{}
}

// FoldRange folds cells[startPos:endPos] into a single paste chip if it meets
// the fold threshold and contains no existing chips. Used for paste-burst folding.
func (b *composerBuffer) FoldRange(startPos, endPos int) (folded bool, chunk pasteChunk) {
	startPos = min(max(startPos, 0), len(b.cells))
	endPos = min(max(endPos, startPos), len(b.cells))
	if startPos >= endPos {
		return false, pasteChunk{}
	}
	var sb strings.Builder
	for _, c := range b.cells[startPos:endPos] {
		if c.pasteID > 0 {
			return false, pasteChunk{}
		}
		sb.WriteRune(c.r)
	}
	text := sb.String()
	lines, runes := countTextMetrics(text)
	if lines < pasteFoldLines && runes < pasteFoldRunes {
		return false, pasteChunk{}
	}
	ch := b.allocPaste(text)
	next := make([]composerCell, 0, len(b.cells)-(endPos-startPos)+1)
	next = append(next, b.cells[:startPos]...)
	next = append(next, composerCell{pasteID: ch.id})
	next = append(next, b.cells[endPos:]...)
	b.cells = next
	if b.pos > endPos {
		b.pos -= (endPos - startPos) - 1
	} else if b.pos > startPos {
		b.pos = startPos + 1
	}
	b.hasDesired = false
	return true, ch
}

// ExpandNearest expands the paste chip adjacent to cursor (before cursor, then
// at cursor), or the last paste chip in the buffer.
func (b *composerBuffer) ExpandNearest() (bool, pasteChunk) {
	idx := -1
	switch {
	case b.pos > 0 && b.cells[b.pos-1].pasteID > 0:
		idx = b.pos - 1
	case b.pos < len(b.cells) && b.cells[b.pos].pasteID > 0:
		idx = b.pos
	default:
		for i := len(b.cells) - 1; i >= 0; i-- {
			if b.cells[i].pasteID > 0 {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return false, pasteChunk{}
	}
	id := b.cells[idx].pasteID
	ch, ok := b.pastes[id]
	if !ok {
		return false, pasteChunk{}
	}
	delete(b.pastes, id)
	added := make([]composerCell, 0, utf8.RuneCountInString(ch.text))
	for _, r := range ch.text {
		added = append(added, composerCell{r: r})
	}
	next := make([]composerCell, 0, len(b.cells)-1+len(added))
	next = append(next, b.cells[:idx]...)
	next = append(next, added...)
	next = append(next, b.cells[idx+1:]...)
	b.cells = next
	b.pos = idx + len(added)
	b.hasDesired = false
	return true, ch
}

func (b *composerBuffer) deleteRange(start, end int) bool {
	start = min(max(start, 0), len(b.cells))
	end = min(max(end, start), len(b.cells))
	if start >= end {
		return false
	}
	for _, c := range b.cells[start:end] {
		if c.pasteID > 0 {
			delete(b.pastes, c.pasteID)
		}
	}
	b.cells = append(b.cells[:start], b.cells[end:]...)
	b.pos = start
	b.hasDesired = false
	return true
}

func (b *composerBuffer) Backspace() bool {
	if b.pos == 0 {
		return false
	}
	return b.deleteRange(b.pos-1, b.pos)
}

func (b *composerBuffer) Delete() bool {
	if b.pos >= len(b.cells) {
		return false
	}
	return b.deleteRange(b.pos, b.pos+1)
}

func (b *composerBuffer) lineBounds(pos int) (start, end int) {
	pos = min(max(pos, 0), len(b.cells))
	start = pos
	for start > 0 && !(b.cells[start-1].pasteID == 0 && b.cells[start-1].r == '\n') {
		start--
	}
	end = pos
	for end < len(b.cells) && !(b.cells[end].pasteID == 0 && b.cells[end].r == '\n') {
		end++
	}
	return start, end
}

func (b *composerBuffer) DeleteToLineStart() bool {
	start, _ := b.lineBounds(b.pos)
	if start == b.pos {
		return b.Backspace()
	}
	return b.deleteRange(start, b.pos)
}

func (b *composerBuffer) DeleteToLineEnd() bool {
	_, end := b.lineBounds(b.pos)
	if end == b.pos {
		return b.Delete()
	}
	return b.deleteRange(b.pos, end)
}

func (b *composerBuffer) DeleteWordLeft() bool {
	if b.pos == 0 {
		return false
	}
	i := b.pos
	if b.cells[i-1].pasteID > 0 {
		return b.Backspace()
	}
	for i > 0 && b.cells[i-1].pasteID == 0 && unicode.IsSpace(b.cells[i-1].r) && b.cells[i-1].r != '\n' {
		i--
	}
	for i > 0 && b.cells[i-1].pasteID == 0 && !unicode.IsSpace(b.cells[i-1].r) {
		i--
	}
	if i == b.pos {
		i--
	}
	return b.deleteRange(i, b.pos)
}

func (b *composerBuffer) MoveLeft() bool {
	b.hasDesired = false
	if b.pos == 0 {
		return false
	}
	b.pos--
	return true
}

func (b *composerBuffer) MoveRight() bool {
	b.hasDesired = false
	if b.pos >= len(b.cells) {
		return false
	}
	b.pos++
	return true
}

func (b *composerBuffer) MoveWordLeft() bool {
	b.hasDesired = false
	if b.pos == 0 {
		return false
	}
	i := b.pos
	if b.cells[i-1].pasteID > 0 {
		b.pos--
		return true
	}
	for i > 0 && b.cells[i-1].pasteID == 0 && unicode.IsSpace(b.cells[i-1].r) {
		i--
	}
	for i > 0 && b.cells[i-1].pasteID == 0 && !unicode.IsSpace(b.cells[i-1].r) {
		i--
	}
	if i == b.pos {
		i--
	}
	b.pos = i
	return true
}

func (b *composerBuffer) MoveWordRight() bool {
	b.hasDesired = false
	n := len(b.cells)
	if b.pos >= n {
		return false
	}
	i := b.pos
	if b.cells[i].pasteID > 0 {
		b.pos++
		return true
	}
	for i < n && b.cells[i].pasteID == 0 && !unicode.IsSpace(b.cells[i].r) {
		i++
	}
	for i < n && b.cells[i].pasteID == 0 && unicode.IsSpace(b.cells[i].r) {
		i++
	}
	if i == b.pos {
		i++
	}
	b.pos = i
	return true
}

func (b *composerBuffer) MoveLineHome() {
	start, _ := b.lineBounds(b.pos)
	b.pos = start
	b.hasDesired = false
}

func (b *composerBuffer) MoveLineEnd() {
	_, end := b.lineBounds(b.pos)
	b.pos = end
	b.hasDesired = false
}

// CurrentLineAndCursor returns the current logical line's index, display text
// (for / and @ completion detection), cursor rune offset inside that line, and
// whether any paste chip sits before cursor on that line.
// Line offsets are measured in display runes, while ReplaceCurrentLineRange
// operates on cell offsets returned by CurrentLineRangeCells.
func (b composerBuffer) CurrentLineRangeCells() (lineIdx int, lineStart int, lineEnd int) {
	lineStart, lineEnd = b.lineBounds(b.pos)
	lineIdx = 0
	for i := 0; i < lineStart; i++ {
		if b.cells[i].pasteID == 0 && b.cells[i].r == '\n' {
			lineIdx++
		}
	}
	return lineIdx, lineStart, lineEnd
}

// CurrentLineCompletionCtx returns the line text and cursor rune offset for
// slash/@ completion. Paste chips are represented by their label width in
// cell-to-rune mapping so completion never corrupts chips.
func (b composerBuffer) CurrentLineCompletionCtx() (lineIdx int, text string, cursorRune int, cellStarts []int) {
	lineIdx, start, end := b.CurrentLineRangeCells()
	var sb strings.Builder
	runeOff := 0
	for i := start; i < end; i++ {
		if i == b.pos {
			cursorRune = runeOff
		}
		c := b.cells[i]
		var seg string
		if c.pasteID > 0 {
			if ch, ok := b.pastes[c.pasteID]; ok {
				seg = ch.label
			}
		} else {
			seg = string(c.r)
		}
		for _, r := range seg {
			sb.WriteRune(r)
			cellStarts = append(cellStarts, i)
			runeOff++
		}
	}
	if b.pos == end {
		cursorRune = runeOff
	}
	cellStarts = append(cellStarts, end)
	return lineIdx, sb.String(), cursorRune, cellStarts
}

// ReplaceLineRuneSpan replaces a rune range [startRune, endRune) on the current
// logical line with replacement text. Refuses to touch any paste chip cell.
func (b *composerBuffer) ReplaceLineRuneSpan(startRune, endRune int, replacement string) bool {
	_, _, _, cellStarts := b.CurrentLineCompletionCtx()
	if startRune < 0 || endRune < startRune || endRune >= len(cellStarts) {
		return false
	}
	cs := cellStarts[startRune]
	ce := cellStarts[endRune]
	for i := cs; i < ce; i++ {
		if b.cells[i].pasteID > 0 {
			return false
		}
	}
	b.deleteRange(cs, ce)
	added := make([]composerCell, 0, utf8.RuneCountInString(replacement))
	for _, r := range normalizeNewlines(replacement) {
		added = append(added, composerCell{r: r})
	}
	b.insertCellsAt(cs, added)
	return true
}

func (b composerBuffer) buildVisualRows(width int) []visualSpan {
	w := max(width, 4)
	var rows []visualSpan
	cur := visualSpan{startPos: 0}
	col := 0
	var sb strings.Builder

	flush := func(endPos int, hasNL bool) {
		cur.endPos = endPos
		cur.endCol = col
		cur.text = sb.String()
		cur.hasNL = hasNL
		rows = append(rows, cur)
		sb.Reset()
		cur = visualSpan{startPos: endPos}
		if hasNL {
			cur.startPos = endPos + 1
		}
		col = 0
	}

	for i, c := range b.cells {
		if c.pasteID == 0 && c.r == '\n' {
			flush(i, true)
			continue
		}
		disp, cw := cellDisplay(c, b.pastes)
		if col > 0 && col+cw > w {
			flush(i, false)
		}
		cur.cols = append(cur.cols, col)
		if c.pasteID > 0 {
			sb.WriteString(warnStyle.Render(disp))
		} else {
			sb.WriteString(disp)
		}
		col += cw
	}
	flush(len(b.cells), false)
	return rows
}

func (b composerBuffer) cursorVisualCoords(rows []visualSpan) (rowIdx, col int) {
	for ri, r := range rows {
		if b.pos >= r.startPos && b.pos < r.endPos {
			off := b.pos - r.startPos
			if off < len(r.cols) {
				return ri, r.cols[off]
			}
		}
		if b.pos == r.endPos {
			if r.hasNL || ri == len(rows)-1 {
				return ri, r.endCol
			}
			// Soft-wrapped boundary: cursor belongs at start of next visual row.
			continue
		}
	}
	last := len(rows) - 1
	return last, rows[last].endCol
}

func posForVisualCol(r visualSpan, targetCol int) int {
	if len(r.cols) == 0 || targetCol <= 0 {
		return r.startPos
	}
	bestPos := r.startPos
	for i, c := range r.cols {
		if c <= targetCol {
			bestPos = r.startPos + i
		} else {
			break
		}
	}
	if targetCol >= r.endCol && (r.hasNL || len(r.cols) > 0) {
		return r.endPos
	}
	return bestPos
}

// MoveUp moves cursor one visual row up. Returns false when already on row 0
// so the caller can trigger history recall at the boundary.
func (b *composerBuffer) MoveUp(width int) bool {
	rows := b.buildVisualRows(width)
	ri, col := b.cursorVisualCoords(rows)
	if ri == 0 {
		return false
	}
	target := col
	if b.hasDesired {
		target = b.desiredCol
	}
	b.pos = posForVisualCol(rows[ri-1], target)
	b.hasDesired = true
	b.desiredCol = target
	return true
}

// MoveDown moves cursor one visual row down. Returns false when already on the
// last visual row so the caller can trigger history recall at the boundary.
func (b *composerBuffer) MoveDown(width int) bool {
	rows := b.buildVisualRows(width)
	ri, col := b.cursorVisualCoords(rows)
	if ri >= len(rows)-1 {
		return false
	}
	target := col
	if b.hasDesired {
		target = b.desiredCol
	}
	b.pos = posForVisualCol(rows[ri+1], target)
	b.hasDesired = true
	b.desiredCol = target
	return true
}

func (b composerBuffer) VisualRowCount(width int) int {
	return len(b.buildVisualRows(width))
}

func (b composerBuffer) VisibleRowCount(width, maxRows int) int {
	maxRows = max(maxRows, 1)
	total := b.VisualRowCount(width)
	if total < 1 {
		return 1
	}
	return min(total, maxRows)
}

// Render renders the visible window of composer rows, adjusting scrollOff so
// the cursor row always stays visible.
func (b *composerBuffer) Render(width, maxRows int) composerRender {
	w := max(width, 4)
	maxRows = max(maxRows, 1)
	if len(b.cells) == 0 {
		ph := b.placeholder
		if ph != "" {
			ph = subtleStyle.Render(truncateLine(ph, w))
		}
		b.scrollOff = 0
		return composerRender{
			Rows:      []string{ph},
			CursorRow: 0,
			CursorCol: 0,
			TotalRows: 1,
		}
	}
	rows := b.buildVisualRows(w)
	curRow, curCol := b.cursorVisualCoords(rows)
	total := len(rows)
	if b.scrollOff > max(total-maxRows, 0) {
		b.scrollOff = max(total-maxRows, 0)
	}
	if b.scrollOff < 0 {
		b.scrollOff = 0
	}
	if curRow < b.scrollOff {
		b.scrollOff = curRow
	} else if curRow >= b.scrollOff+maxRows {
		b.scrollOff = curRow - maxRows + 1
	}
	end := min(b.scrollOff+maxRows, total)
	out := make([]string, 0, end-b.scrollOff)
	for i := b.scrollOff; i < end; i++ {
		out = append(out, rows[i].text)
	}
	return composerRender{
		Rows:        out,
		HiddenAbove: b.scrollOff,
		HiddenBelow: total - end,
		CursorRow:   curRow - b.scrollOff,
		CursorCol:   min(curCol, max(w-1, 0)),
		TotalRows:   total,
	}
}
