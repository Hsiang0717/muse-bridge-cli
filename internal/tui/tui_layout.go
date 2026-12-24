package tui

// Viewport/composer/menu geometry, markdown rendering, completion refresh,
// and line-wrapped viewport synchronization for the Bubble Tea TUI.

import (
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

func (m *tuiModel) hasDraft() bool {
	return m.composer.LineCount() > 1 || m.composer.HasPaste()
}

// composerInputWidth is the available text width inside the composer.
func (m tuiModel) composerInputWidth() int {
	margin := 2 // compact: "> "
	if m.composerFramed() {
		margin = 6 // framed: "│ > " + " │"
	}
	return max(m.width-margin, 10)
}

// composerRows is the visible row count of the composer (1..maxRows),
// clamped so the viewport always retains at least 1 row.
// Must not depend on compMenuRows/optionMenuRows (they subtract draftRowCount).
func (m tuiModel) composerRows() int {
	maxRows := composerMaxRows(m.height)
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	if avail := m.height - chrome; avail < maxRows {
		maxRows = max(avail, 1)
	}
	return m.composer.VisibleRowCount(m.composerInputWidth(), maxRows)
}

// draftRowCount returns the extra rows occupied by the composer beyond the
// single baseline input row already counted in composerChromeRows().
func (m *tuiModel) draftRowCount() int {
	return max(m.composerRows()-1, 0)
}

// expandedDraft is the SINGLE exit boundary expanding all structured paste
// chips back to raw text. Every outbound path (submitText, queue, history,
// shellCmd, Ctrl+G editor, /restart RestartState) MUST route through it.
func (m tuiModel) expandedDraft() string {
	return m.composer.ExpandAll()
}

// bannerRows is 1 while the update banner shows, else 0.
func (m *tuiModel) bannerRows() int {
	if m.updateBanner != "" {
		return 1
	}
	return 0
}

// bodyTop is the first conversation row: header 2 + banner?.
func (m *tuiModel) bodyTop() int { return 2 + m.bannerRows() }

// checkUpdateBanner re-reads muse-version.txt; a newer on-disk exe
// shows a banner row. The TUI is never restarted without consent.
func (m *tuiModel) checkUpdateBanner() {
	banner := mcp.UpdateBannerText(config.BuildVersion, mcp.DiskVersion(config.ExeDir()))
	if banner != m.updateBanner {
		m.updateBanner = banner
		m.layout()
	}
}

// readingMaxWidth caps the centered conversation column on wide
// terminals (Editorial Studio layout) for comfortable reading.
const readingMaxWidth = 104

// chatAreaWidth is the horizontal width available to the chat pane
// (reading column + centering margin + scrollbar), excluding any
// open right-hand telemetry sidebar.
func (m tuiModel) chatAreaWidth() int {
	if m.sidebarVisible() {
		return max(m.width-sidebarWidth, 20)
	}
	return max(m.width, 12)
}

// chatLeftOffset returns the left margin used to center the reading
// column on wide terminals. Shared by rendering and mouse selection.
func (m tuiModel) chatLeftOffset() int {
	avail := m.chatAreaWidth() - scrollbarCols
	if avail > readingMaxWidth+4 {
		return (avail - readingMaxWidth) / 2
	}
	return 0
}

// chatContentWidth is the wrapped viewport content width.
func (m tuiModel) chatContentWidth() int {
	avail := m.chatAreaWidth() - scrollbarCols
	if avail > readingMaxWidth+4 {
		return readingMaxWidth
	}
	return max(avail, 10)
}

// scrollbarX is the 0-based terminal column of the scrollbar glyph.
func (m tuiModel) scrollbarX() int {
	return max(m.chatAreaWidth()-1, 0)
}

// composerFramed reports whether the terminal is large enough to
// render the rounded bordered composer box instead of compact mode.
func (m tuiModel) composerFramed() bool {
	return m.height >= 12 && m.width >= 36
}

// composerChromeRows returns rows reserved at the bottom for the
// composer + footer (4 when framed: top border, input, bottom
// border, footer; 3 when compact: divider, input, footer).
func (m tuiModel) composerChromeRows() int {
	if m.composerFramed() {
		return 4
	}
	return 3
}

// compFramed reports whether the floating completion menu renders
// with a top+bottom rounded card border.
func (m tuiModel) compFramed() bool {
	return m.height >= 14 && m.width >= 40
}

// compMenuRows returns the exact terminal rows occupied by the
// completion menu (0 when closed).
func (m tuiModel) compMenuRows() int {
	if !m.comp.Open {
		return 0
	}
	if m.compFramed() {
		return m.compVisibleCount() + 2
	}
	return m.compVisibleCount() + 1
}

// layout sizes the viewport around header, completion menu, draft
// lines, input, and footer so the total height always equals the
// terminal height, even on very short terminals.
func (m *tuiModel) layout() {
	if !m.ready {
		return
	}
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	h := m.height - chrome - m.compMenuRows() - m.optionMenuRows() - m.queueDockRows() - m.draftRowCount()
	if h < 1 {
		h = 1
	}
	m.view.SetWidth(m.chatContentWidth())
	m.view.SetHeight(h)
	m.composer.SetWidth(m.composerInputWidth())
	m.composer.SetMaxRows(m.composerRows())
}

func (m *tuiModel) compVisibleCount() int {
	n := len(m.comp.Items)
	if n == 0 {
		n = 1 // "no matches / loading" line
	}
	if n > 8 {
		n = 8
	}
	chrome := 2 + m.composerChromeRows() + m.bannerRows()
	borderRows := 1
	if m.compFramed() {
		borderRows = 2
	}
	if maxMenu := m.height - chrome - m.optionMenuRows() - m.queueDockRows() - m.draftRowCount() - borderRows - 1; n > maxMenu {
		n = max(maxMenu, 1)
	}
	return n
}

type glamourCacheKey struct {
	style string
	width int
}

var (
	glamourCacheMu sync.Mutex
	glamourCache   = map[glamourCacheKey]*glamour.TermRenderer{}
)

// renderMarkdown renders assistant markdown wrapped to the
// viewport width (glamour defaults to 80, which truncates on
// narrow terminals and wastes wide ones).
func (m *tuiModel) renderMarkdown(text string) string {
	width := m.view.Width()
	if width <= 0 {
		width = max(m.width-scrollbarCols, 20)
	}
	key := glamourCacheKey{
		style: glamourStyle,
		width: max(width-2, 20),
	}
	glamourCacheMu.Lock()
	defer glamourCacheMu.Unlock()
	r := glamourCache[key]
	if r == nil {
		var err error
		r, err = glamour.NewTermRenderer(
			glamour.WithStylePath(key.style),
			glamour.WithWordWrap(key.width),
		)
		if err != nil {
			return text
		}
		glamourCache[key] = r
	}
	out, err := r.Render(text)
	if err != nil {
		return text
	}
	return strings.TrimRight(out, "\n")
}

func (m *tuiModel) updatePlaceholder() {
	ph := placeholderFor(m.busy, len(m.pending), len(m.localPending), m.sessReady, m.placeholderTick)
	if m.shellMode {
		ph = i18n.T("輸入本機指令，Enter 執行 · Esc 離開本機指令模式")
	}
	ph = strings.Split(ph, "\n")[0]
	if m.width > 0 {
		ph = truncateLine(ph, max(m.width-4, 10))
	}
	m.composer.placeholder = ph
}

// refreshCompletion recomputes the menu from the current input.
// Returns a command when the project file list needs loading.
func (m *tuiModel) refreshCompletion() tea.Cmd {
	if m.shellMode || m.showShortcuts || m.panel.Open || m.editor.open || m.approvalActive() {
		m.comp = completionState{}
		m.layout()
		return nil
	}
	lineIdx, value, cursorRune, _ := m.composer.CurrentLineCompletionCtx()
	if value == m.compDismissed {
		m.comp = completionState{}
		m.layout()
		return nil
	}
	m.compDismissed = ""
	prevKind, prevQuery, prevIdx := m.comp.Kind, m.comp.Query, m.comp.Idx
	m.ensureSkills()
	projects, currentProj := config.ListProjects()
	st := detectCompletionCtx(value, cursorRune, m.files, m.skills, menuContext{
		projects: projects, currentProj: currentProj,
		sessions: m.knownSessions, currentSess: m.sess.ID,
		bellOn:            m.bellOnReply,
		diffExpanded:      m.diffExpanded,
		jobs:              m.jobs,
		localProfile:      m.localProfile,
		localPolicyStatus: m.localPolicyStatus,
		localLocked:       m.localLocked,
		localPausedUntil:  m.localPausedUntil,
		localPendingCount: len(m.localPending),
		localGrantsCount:  len(m.localGrants),
	})
	// Slash completion only applies on a single-line buffer starting at line 0.
	if st.Open && st.Kind == compSlash && (lineIdx > 0 || m.composer.HasNewline()) {
		st = completionState{}
	}
	if st.Open && st.Kind == prevKind && st.Query == prevQuery && prevIdx < len(st.Items) {
		st.Idx = prevIdx
	}
	m.comp = st
	m.layout()
	if st.Open && st.Kind == compFile && m.filesRoot != config.CurrentProject() && !m.filesLoading {
		m.filesLoading = true
		return fileListCmd(config.CurrentProject())
	}
	return nil
}

// applySelectedCompletion inserts the selected menu item.
func (m *tuiModel) applySelectedCompletion() {
	if !m.comp.Open || len(m.comp.Items) == 0 {
		return
	}
	item := m.comp.Items[m.comp.Idx]
	_, lineText, _, _ := m.composer.CurrentLineCompletionCtx()
	insert := item.Insert
	if m.comp.Kind == compFile && strings.Contains(insert, " ") &&
		!strings.HasSuffix(insert, "/") {
		insert = "@\"" + strings.TrimPrefix(insert, "@") + "\""
	}
	if m.comp.Kind == compFile && !strings.HasSuffix(insert, "/") {
		insert += " "
	}
	if !m.composer.ReplaceLineRuneSpan(m.comp.Start, m.comp.End, insert) {
		// Fallback when no chip conflicts.
		value, cursor := applyCompletion(lineText, m.comp, item)
		m.composer.SetValue(value)
		m.composer.SetCursor(cursor)
	}
	m.compDismissed = ""
	m.refreshCompletion()
}

// refreshWelcomeHC updates the welcome block's hc line in place
// once detection finishes, so the startup block is not stale.
func (m *tuiModel) refreshWelcomeHC() {
	for i := 0; i < len(m.lines) && i < 12; i++ {
		if strings.Contains(m.lines[i], "Herdr/hc:") {
			m.lines[i] = welcomeHCLine(m.hc)
			return
		}
	}
}

func (m *tuiModel) refresh() {
	content := strings.Join(m.lines, "\n")
	if m.busy || m.stream != "" || len(m.tools) > 0 {
		content += "\n" + renderMuseHeader(m.busy) + "\n"
		for _, t := range m.tools {
			content += renderToolLine(t) + "\n"
		}
		content += indentMessageBody(m.stream)
	}
	if m.approvalActive() {
		content += "\n" + m.approvalBox()
	} else if m.localApprovalActive() {
		content += "\n" + m.localApprovalBox()
	}
	// Last defense: whatever path produced these lines (slash
	// output, shell blocks, errors, labels), no internal marker
	// reaches the screen, selection, or export raw.
	content = session.SanitizeDisplayText(content)
	// Wrap every line to the viewport width so long CJK text,
	// welcome paths, and tool lines wrap instead of being cut off
	// at the right edge. contentLines is the wrapped coordinate
	// space, keeping mouse selection aligned with what's shown.
	if m.view.Width() > 0 {
		var wrapped []string
		for _, l := range strings.Split(content, "\n") {
			wrapped = append(wrapped, wrapLine(l, m.view.Width())...)
		}
		content = strings.Join(wrapped, "\n")
	}
	m.contentLines = strings.Split(content, "\n")
	changed := content != m.lastContent
	wasNear := m.followBottom ||
		isNearBottom(m.view.YOffset(), m.view.TotalLineCount(), m.view.Height())
	oldOffset := m.view.YOffset()
	m.view.SetContent(content)
	total := m.view.TotalLineCount()
	switch {
	case changed && wasNear:
		m.view.GotoBottom()
		m.resetScrollToBottom()
	case changed:
		// Scrolled up: keep position, flag new content below.
		m.view.SetYOffset(oldOffset)
		if total > m.lastTotal || m.stream != "" {
			m.newBelow = true
		}
		m.syncFollowState()
	case m.followBottom:
		m.view.GotoBottom()
	default:
		m.view.SetYOffset(oldOffset)
		m.syncFollowState()
	}
	m.lastContent = content
	m.lastTotal = total
}
