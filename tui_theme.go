package main

// TUI visual design system: cohesive semantic palettes, multiple
// curated themes, and reusable ANSI-aware chrome helpers (speaker
// headers, aligned selection rows, dynamic semantic dividers, and
// two-column footers). All helpers strictly respect terminal width
// so fitFrame and layout tests remain rock solid from 30x10 upward.

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

type tuiPalette struct {
	Name        string
	Desc        string
	Glamour     string
	Brand       lipgloss.Color // primary brand accent (Muse, headings)
	BrandBg     lipgloss.Color // pill badge background
	BrandFg     lipgloss.Color // pill badge foreground
	User        lipgloss.Color // user speaker accent
	Muse        lipgloss.Color // assistant speaker accent
	Success     lipgloss.Color // healthy status dots, ok states
	Warning     lipgloss.Color // approvals, tools, banners, queue
	Error       lipgloss.Color // errors, failed commands
	Shell       lipgloss.Color // ! local shell mode
	Text        lipgloss.Color // primary readable foreground
	Subtext     lipgloss.Color // secondary metadata
	Muted       lipgloss.Color // subtle dividers, tracks, hints
	SelectedBg  lipgloss.Color // highlight bar background
	SelectedFg  lipgloss.Color // highlight bar foreground
	KeyFg       lipgloss.Color // keycap foreground
	KeyBg       lipgloss.Color // keycap background
	SurfaceBg   lipgloss.Color // subtle card/bar tint
	NoticeFg    lipgloss.Color // transient toast foreground
}

var tuiThemeOrder = []string{"dark", "light", "catppuccin", "nord", "emerald"}

var tuiThemes = map[string]tuiPalette{
	"dark": {
		Name:       "dark",
		Desc:       "深色主題（Tokyo Midnight）",
		Glamour:    "dark",
		Brand:      lipgloss.Color("#7AA2F7"),
		BrandBg:    lipgloss.Color("#3D59A1"),
		BrandFg:    lipgloss.Color("#F8FAFC"),
		User:       lipgloss.Color("#9ECE6A"),
		Muse:       lipgloss.Color("#BB9AF7"),
		Success:    lipgloss.Color("#73DACA"),
		Warning:    lipgloss.Color("#E0AF68"),
		Error:      lipgloss.Color("#F7768E"),
		Shell:      lipgloss.Color("#FF9E64"),
		Text:       lipgloss.Color("#C0CAF5"),
		Subtext:    lipgloss.Color("#8892B0"),
		Muted:      lipgloss.Color("#565F89"),
		SelectedBg: lipgloss.Color("#283457"),
		SelectedFg: lipgloss.Color("#7DCFFF"),
		KeyFg:      lipgloss.Color("#C0CAF5"),
		KeyBg:      lipgloss.Color("#292E42"),
		SurfaceBg:  lipgloss.Color("#1F2335"),
		NoticeFg:   lipgloss.Color("#7DCFFF"),
	},
	"light": {
		Name:       "light",
		Desc:       "淺色主題（Daylight Paper）",
		Glamour:    "light",
		Brand:      lipgloss.Color("#2E59D9"),
		BrandBg:    lipgloss.Color("#2E59D9"),
		BrandFg:    lipgloss.Color("#FFFFFF"),
		User:       lipgloss.Color("#1E7E34"),
		Muse:       lipgloss.Color("#5B3FD1"),
		Success:    lipgloss.Color("#15803D"),
		Warning:    lipgloss.Color("#B45309"),
		Error:      lipgloss.Color("#C53030"),
		Shell:      lipgloss.Color("#C2410C"),
		Text:       lipgloss.Color("#1E293B"),
		Subtext:    lipgloss.Color("#475569"),
		Muted:      lipgloss.Color("#94A3B8"),
		SelectedBg: lipgloss.Color("#DBEAFE"),
		SelectedFg: lipgloss.Color("#1D4ED8"),
		KeyFg:      lipgloss.Color("#1E293B"),
		KeyBg:      lipgloss.Color("#E2E8F0"),
		SurfaceBg:  lipgloss.Color("#F1F5F9"),
		NoticeFg:   lipgloss.Color("#1D4ED8"),
	},
	"catppuccin": {
		Name:       "catppuccin",
		Desc:       "Catppuccin Mocha 柔紫深色",
		Glamour:    "dark",
		Brand:      lipgloss.Color("#CBA6F7"),
		BrandBg:    lipgloss.Color("#58427C"),
		BrandFg:    lipgloss.Color("#FAF5FF"),
		User:       lipgloss.Color("#A6E3A1"),
		Muse:       lipgloss.Color("#F5C2E7"),
		Success:    lipgloss.Color("#94E2D5"),
		Warning:    lipgloss.Color("#F9E2AF"),
		Error:      lipgloss.Color("#F38BA8"),
		Shell:      lipgloss.Color("#FAB387"),
		Text:       lipgloss.Color("#CDD6F4"),
		Subtext:    lipgloss.Color("#A6ADC8"),
		Muted:      lipgloss.Color("#6C7086"),
		SelectedBg: lipgloss.Color("#313244"),
		SelectedFg: lipgloss.Color("#CBA6F7"),
		KeyFg:      lipgloss.Color("#CDD6F4"),
		KeyBg:      lipgloss.Color("#313244"),
		SurfaceBg:  lipgloss.Color("#1E1E2E"),
		NoticeFg:   lipgloss.Color("#89DCEB"),
	},
	"nord": {
		Name:       "nord",
		Desc:       "Nord 極地冰藍",
		Glamour:    "dark",
		Brand:      lipgloss.Color("#88C0D0"),
		BrandBg:    lipgloss.Color("#434C5E"),
		BrandFg:    lipgloss.Color("#ECEFF4"),
		User:       lipgloss.Color("#A3BE8C"),
		Muse:       lipgloss.Color("#81A1C1"),
		Success:    lipgloss.Color("#A3BE8C"),
		Warning:    lipgloss.Color("#EBCB8B"),
		Error:      lipgloss.Color("#BF616A"),
		Shell:      lipgloss.Color("#D08770"),
		Text:       lipgloss.Color("#ECEFF4"),
		Subtext:    lipgloss.Color("#9AA5B4"),
		Muted:      lipgloss.Color("#616E88"),
		SelectedBg: lipgloss.Color("#3B4252"),
		SelectedFg: lipgloss.Color("#88C0D0"),
		KeyFg:      lipgloss.Color("#ECEFF4"),
		KeyBg:      lipgloss.Color("#3B4252"),
		SurfaceBg:  lipgloss.Color("#2E3440"),
		NoticeFg:   lipgloss.Color("#8FBCBB"),
	},
	"emerald": {
		Name:       "emerald",
		Desc:       "Emerald 翡翠終端",
		Glamour:    "dark",
		Brand:      lipgloss.Color("#34D399"),
		BrandBg:    lipgloss.Color("#065F46"),
		BrandFg:    lipgloss.Color("#ECFDF5"),
		User:       lipgloss.Color("#6EE7B7"),
		Muse:       lipgloss.Color("#38BDF8"),
		Success:    lipgloss.Color("#34D399"),
		Warning:    lipgloss.Color("#FBBF24"),
		Error:      lipgloss.Color("#FB7185"),
		Shell:      lipgloss.Color("#FB923C"),
		Text:       lipgloss.Color("#E2E8F0"),
		Subtext:    lipgloss.Color("#94A3B8"),
		Muted:      lipgloss.Color("#475569"),
		SelectedBg: lipgloss.Color("#13382C"),
		SelectedFg: lipgloss.Color("#6EE7B7"),
		KeyFg:      lipgloss.Color("#D1FAE5"),
		KeyBg:      lipgloss.Color("#1E293B"),
		SurfaceBg:  lipgloss.Color("#0F172A"),
		NoticeFg:   lipgloss.Color("#38BDF8"),
	},
}

var (
	currentThemeName = "dark"

	// Extended semantic styles (initialized via applyTheme("dark") in init).
	brandBadgeStyle  lipgloss.Style
	accentStyle      lipgloss.Style
	subtleStyle      lipgloss.Style
	successStyle     lipgloss.Style
	warnStyle        lipgloss.Style
	errorStyle       lipgloss.Style
	promptStyle      lipgloss.Style
	keycapStyle      lipgloss.Style
	selectedRowStyle lipgloss.Style
	selectedDescStyle lipgloss.Style
	noticeStyle      lipgloss.Style
	cardBarStyle     lipgloss.Style
	scrollThumbStyle lipgloss.Style
	scrollTrackStyle lipgloss.Style
	optionNumStyle   lipgloss.Style
	sectionHeadStyle lipgloss.Style
)

func init() {
	applyTheme("dark")
}

func themeUsageText() string {
	return "用法: /theme " + strings.Join(tuiThemeOrder, "|")
}

// applyThemeStyles applies a curated palette to every TUI style.
func applyThemeStyles(p tuiPalette) {
	currentThemeName = p.Name
	glamourStyle = p.Glamour

	// Core exported/legacy style vars preserved for compatibility.
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Brand)
	userStyle = lipgloss.NewStyle().Bold(true).Foreground(p.User)
	museStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Muse)
	toolStyle = lipgloss.NewStyle().Foreground(p.Warning)
	statusStyle = lipgloss.NewStyle().Foreground(p.Subtext)
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(p.SelectedFg)
	shellPromptStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Shell)
	boxStyle = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(p.Warning).
		Padding(0, 1)

	// Extended design-system roles.
	brandBadgeStyle = lipgloss.NewStyle().
		Bold(true).
		Foreground(p.BrandFg).
		Background(p.BrandBg).
		Padding(0, 1)
	accentStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Text)
	subtleStyle = lipgloss.NewStyle().Foreground(p.Muted)
	successStyle = lipgloss.NewStyle().Foreground(p.Success)
	warnStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Warning)
	errorStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Error)
	promptStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Brand)
	keycapStyle = lipgloss.NewStyle().
		Bold(true).
		Foreground(p.KeyFg).
		Background(p.KeyBg)
	selectedRowStyle = lipgloss.NewStyle().
		Bold(true).
		Foreground(p.SelectedFg).
		Background(p.SelectedBg)
	selectedDescStyle = lipgloss.NewStyle().
		Foreground(p.Text).
		Background(p.SelectedBg)
	noticeStyle = lipgloss.NewStyle().Bold(true).Foreground(p.NoticeFg)
	cardBarStyle = lipgloss.NewStyle().Foreground(p.Brand)
	scrollThumbStyle = lipgloss.NewStyle().Foreground(p.Brand)
	scrollTrackStyle = lipgloss.NewStyle().Foreground(p.Muted)
	optionNumStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Brand)
	sectionHeadStyle = lipgloss.NewStyle().Bold(true).Foreground(p.Brand)
}

// --- Reusable UI primitives ---

func renderStatusDot(ok bool) string {
	if ok {
		return successStyle.Render("●")
	}
	return subtleStyle.Render("○")
}

func renderKeyHint(key, label string) string {
	return keycapStyle.Render(key) + statusStyle.Render(" "+label)
}

func renderUserHeader(suffix string) string {
	return userStyle.Render("▎ You" + suffix)
}

func renderMuseHeader(streaming bool) string {
	if streaming {
		return museStyle.Render("✦ Muse") + subtleStyle.Render(" · 回覆中")
	}
	return museStyle.Render("✦ Muse")
}

func renderShellHeader(cmd string) string {
	return shellPromptStyle.Render("▎ ! ") + accentStyle.Render(cmd)
}

// renderComposerDivider draws the single-row separator above the
// input composer with semantic color reflecting active mode:
// "shell" -> warm orange, "approval" -> amber warning, "busy" ->
// brand accent, default -> subtle muted rule.
func renderComposerDivider(width int, mode string) string {
	w := max(width, 1)
	var st lipgloss.Style
	var tag string
	switch mode {
	case "shell":
		st = shellPromptStyle
		tag = " ! 本機指令模式 "
	case "approval":
		st = warnStyle
		tag = " ⚠ 待核准 "
	case "busy":
		st = titleStyle
	default:
		st = subtleStyle
	}
	if tag != "" && w > lipgloss.Width(tag)+6 {
		left := 2
		right := max(w-left-lipgloss.Width(tag), 0)
		return st.Render(strings.Repeat("─", left) + tag + strings.Repeat("─", right))
	}
	return st.Render(strings.Repeat("─", w))
}

// renderAlignedMenuRow renders a two-column menu/panel row with a
// full-width highlight bar on the selected row, staying strictly
// within width terminal cells.
func renderAlignedMenuRow(label, desc string, labelColW int, selected, current bool, width int) string {
	cleanLabel := sanitizeDisplayText(label)
	cleanDesc := sanitizeDisplayText(desc)
	if width <= 0 {
		width = 80
	}
	prefix := "  "
	if selected && current {
		prefix = "›* "
	} else if selected {
		prefix = "› "
	} else if current {
		prefix = "* "
	}

	// Clamp label column so descriptions always get room on wide
	// terminals while narrow terminals gracefully drop padding.
	maxCol := max(width/2-4, 8)
	if labelColW > maxCol {
		labelColW = maxCol
	}
	lw := lipgloss.Width(cleanLabel)
	pad := ""
	if cleanDesc != "" && labelColW > lw {
		pad = strings.Repeat(" ", labelColW-lw)
	}

	if selected {
		var row string
		if cleanDesc != "" {
			row = selectedRowStyle.Render(prefix+cleanLabel+pad+"  ") +
				selectedDescStyle.Render(cleanDesc)
		} else {
			row = selectedRowStyle.Render(prefix + cleanLabel)
		}
		row = truncateLine(row, width)
		if rem := width - lipgloss.Width(row); rem > 0 {
			row += selectedDescStyle.Render(strings.Repeat(" ", rem))
		}
		return row
	}

	labelStyled := accentStyle.Render(cleanLabel)
	if current {
		labelStyled = successStyle.Render(cleanLabel)
	}
	var line string
	if cleanDesc != "" {
		line = subtleStyle.Render(prefix) + labelStyled + pad + subtleStyle.Render("  ") + statusStyle.Render(cleanDesc)
	} else {
		line = subtleStyle.Render(prefix) + labelStyled
	}
	return truncateLine(line, width)
}

// menuLabelColumnWidth computes a balanced label column width for
// a visible slice of labels so descriptions align vertically.
func menuLabelColumnWidth(labels []string) int {
	w := 0
	for _, l := range labels {
		if lw := lipgloss.Width(sanitizeDisplayText(l)); lw > w {
			w = lw
		}
	}
	if w < 10 {
		w = 10
	}
	if w > 28 {
		w = 28
	}
	return w
}

// renderOptionRow renders one interactive choice button with a
// full-width highlight bar on the selected row. Unlike the approval
// picker, option prompts allow free typing so numeric prefixes are
// deliberately omitted to avoid implying digit hotkeys.
func renderOptionRow(index int, label string, selected bool, width int) string {
	_ = index
	clean := sanitizeDisplayText(label)
	if selected {
		row := selectedRowStyle.Render("› " + clean)
		row = truncateLine(row, width)
		if rem := width - lipgloss.Width(row); rem > 0 {
			row += selectedDescStyle.Render(strings.Repeat(" ", rem))
		}
		return row
	}
	line := "  " + statusStyle.Render(clean)
	return truncateLine(line, width)
}

// renderFooterBar places dynamic status on the left and compact
// keycap hints on the right, gracefully dropping right hints when
// the terminal is narrow so the line never overflows width.
func renderFooterBar(leftRendered, rightRendered string, width int) string {
	if width <= 0 {
		width = 80
	}
	lw := lipgloss.Width(leftRendered)
	rw := lipgloss.Width(rightRendered)
	if rightRendered == "" || lw+2+rw > width {
		// Fall back to concatenated single line when tight, still
		// keeping key hints visible if space allows.
		if rightRendered != "" && lw+3 < width {
			return truncateLine(leftRendered+subtleStyle.Render(" · ")+rightRendered, width)
		}
		return truncateLine(leftRendered, width)
	}
	gap := width - lw - rw
	return leftRendered + strings.Repeat(" ", gap) + rightRendered
}
