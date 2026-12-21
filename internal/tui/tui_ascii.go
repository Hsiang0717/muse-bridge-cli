package tui

// Responsive gradient half-block ASCII wordmark and Editorial Studio
// welcome hero card for Muse. Strictly respects terminal width from
// 30x10 upward so layout tests never overflow.

import (
	"fmt"
	"image/color"
	"os"
	"strings"

	"charm.land/lipgloss/v2"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/mcp"
	"muse/internal/session"
)

// Wide half-block architectural MUSE wordmark (width: 39 cells, 5 rows).
var museLogoWide = []string{
	"███╗   ███╗ ██╗   ██╗ ███████╗ ███████╗",
	"████╗ ████║ ██║   ██║ ██╔════╝ ██╔════╝",
	"██╔████╔██║ ██║   ██║ ███████╗ █████╗  ",
	"██║╚██╔╝██║ ██║   ██║ ╚════██║ ██╔══╝  ",
	"██║ ╚═╝ ██║ ╚██████╔╝ ███████║ ███████╗",
}

// Medium compact half-block MUSE wordmark (width: 27 cells, 3 rows).
var museLogoCompact = []string{
	"█▄ ▄█  █  █  ▄▀▀▀  █▀▀▀",
	"█ ▀ █  █  █  ▀▀▀▄  █▀▀ ",
	"▀   ▀  ▀▄▄▀  ▀▀▀   ▀▀▀▀",
}

// renderGradientLine colors each rune horizontally across palette stops.
func renderGradientLine(line string, stops []color.Color) string {
	if len(stops) == 0 {
		return titleStyle.Render(line)
	}
	runes := []rune(line)
	n := len(runes)
	if n == 0 {
		return ""
	}
	var b strings.Builder
	for i, r := range runes {
		if r == ' ' {
			b.WriteRune(' ')
			continue
		}
		idx := 0
		if n > 1 && len(stops) > 1 {
			idx = (i * (len(stops) - 1)) / (n - 1)
		}
		b.WriteString(lipgloss.NewStyle().Bold(true).Foreground(stops[idx]).Render(string(r)))
	}
	return b.String()
}

// renderMuseLogo returns responsive gradient ASCII art sized for width.
func renderMuseLogo(width int) []string {
	stops := activePalette.Gradient
	switch {
	case width >= 50:
		out := make([]string, 0, len(museLogoWide)+1)
		for _, row := range museLogoWide {
			out = append(out, renderGradientLine(row, stops))
		}
		sub := subtleStyle.Render("✦ ") + accentStyle.Render(i18n.T("welcome.subtitle"))
		out = append(out, truncateLine(sub, width))
		return out
	case width >= 34:
		out := make([]string, 0, len(museLogoCompact)+1)
		for _, row := range museLogoCompact {
			out = append(out, renderGradientLine(row, stops))
		}
		out = append(out, truncateLine(subtleStyle.Render("✦ "+i18n.T("welcome.subtitle.short")), width))
		return out
	default:
		return []string{
			truncateLine(brandBadgeStyle.Render("✦ MUSE")+" "+subtleStyle.Render("cloud agent"), width),
		}
	}
}

// centerBlockLine horizontally centers a styled line inside width when
// space allows, falling back to a 2-space indent on narrow screens.
func centerBlockLine(rendered string, width int) string {
	w := lipgloss.Width(rendered)
	if width <= 0 || w >= width {
		return truncateLine(rendered, width)
	}
	pad := (width - w) / 2
	if pad < 1 {
		return rendered
	}
	return subtleStyle.Render(strings.Repeat(" ", pad)) + rendered
}

// renderWelcomeHero builds the Editorial Studio startup hero:
// responsive gradient ASCII logo + rounded workspace status card +
// quick-action keycap strip. Uses real Muse runtime state only.
func renderWelcomeHero(sess session.Session, sessReady bool, hc session.HCStatus, width int) []string {
	if width <= 0 {
		width = 80
	}
	proj := config.CurrentProject()
	sessText := sess.Label()
	if !sessReady {
		sessText = i18n.Tf("welcome.sess.connecting", config.DefaultProjectSessionTitle(proj))
	} else if sess.ID != "" {
		sessText = i18n.Tf("welcome.sess.bound", sessText)
	}
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	agentsLine := session.AgentsWelcomeText(proj, home)
	mcpOK := mcp.GetFileMCPState().Running

	var lines []string
	if width >= 44 {
		lines = append(lines, borderStyle.Render(strings.Repeat("─", width)), "")
	}
	for _, logoLine := range renderMuseLogo(width) {
		lines = append(lines, centerBlockLine(logoLine, width))
	}
	lines = append(lines, "")

	// Build status card rows.
	cardW := min(width-2, 84)
	if cardW < 26 {
		cardW = max(width, 20)
	}
	innerW := max(cardW-4, 16)

	var rows []string
	rows = append(rows,
		subtleStyle.Render(i18n.T("welcome.project"))+accentStyle.Render(projectDisplayName(proj))+subtleStyle.Render("  "+shortenPath(proj, max(innerW-22, 10))),
		subtleStyle.Render(i18n.T("welcome.session"))+renderStatusDot(sessReady)+" "+statusStyle.Render(sessText),
		subtleStyle.Render(i18n.T("welcome.mcp"))+renderStatusDot(mcpOK)+" "+statusStyle.Render(mcp.FileMCPStatusText(true)),
		subtleStyle.Render(i18n.T("welcome.herdr"))+renderStatusDot(hc.Found)+" "+statusStyle.Render("Herdr/"+hc.Text(true)),
		subtleStyle.Render(i18n.T("welcome.collab"))+statusStyle.Render(i18n.T("welcome.collab.text")),
	)
	if agentsLine != "" {
		rows = append(rows, subtleStyle.Render(i18n.T("welcome.rules"))+statusStyle.Render(agentsLine))
	}
	if width >= 54 {
		rows = append(rows, subtleStyle.Render(i18n.T("welcome.terminal"))+subtleStyle.Render(shortenPath(fmt.Sprintf("hc run --bg --name muse %s terminal", exe), max(innerW-10, 12))))
	}

	if width >= 42 {
		card := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(activePalette.Border).
			Padding(0, 1).
			Width(cardW - 2).
			Render(strings.Join(rows, "\n"))
		for _, cl := range strings.Split(card, "\n") {
			lines = append(lines, centerBlockLine(cl, width))
		}
	} else {
		bar := cardBarStyle.Render("┃ ")
		for _, r := range rows {
			lines = append(lines, truncateLine(bar+r, width))
		}
	}

	quickBar := renderKeyHint("/", i18n.T("hint.slash")) + subtleStyle.Render(" · ") +
		renderKeyHint("@", i18n.T("hint.files")) + subtleStyle.Render(" · ") +
		renderKeyHint("!", i18n.T("hint.shell")) + subtleStyle.Render(" · ") +
		renderKeyHint("Ctrl+B", i18n.T("hint.sidebar")) + subtleStyle.Render(" · ") +
		renderKeyHint("?", i18n.T("hint.shortcuts")) + subtleStyle.Render(" · ") +
		renderKeyHint("/help", i18n.T("hint.help"))
	lines = append(lines, "", centerBlockLine(quickBar, width), "")
	return lines
}
