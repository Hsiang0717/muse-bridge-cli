package main

// Responsive gradient half-block ASCII wordmark and Editorial Studio
// welcome hero card for Muse. Strictly respects terminal width from
// 30x10 upward so layout tests never overflow.

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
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
func renderGradientLine(line string, stops []lipgloss.Color) string {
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
		sub := subtleStyle.Render("✦ ") + accentStyle.Render(tr("welcome.subtitle"))
		out = append(out, truncateLine(sub, width))
		return out
	case width >= 34:
		out := make([]string, 0, len(museLogoCompact)+1)
		for _, row := range museLogoCompact {
			out = append(out, renderGradientLine(row, stops))
		}
		out = append(out, truncateLine(subtleStyle.Render("✦ "+tr("welcome.subtitle.short")), width))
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
func renderWelcomeHero(sess session, sessReady bool, hc hcStatus, width int) []string {
	if width <= 0 {
		width = 80
	}
	proj := currentProject()
	sessText := sess.label()
	if !sessReady {
		sessText = trf("welcome.sess.connecting", defaultProjectSessionTitle(proj))
	} else if sess.ID != "" {
		sessText = trf("welcome.sess.bound", sessText)
	}
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	agentsLine := agentsWelcomeText(proj, home)
	mcpOK := getFileMCPState().Running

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
		subtleStyle.Render(tr("welcome.project"))+accentStyle.Render(projectDisplayName(proj))+subtleStyle.Render("  "+shortenPath(proj, max(innerW-22, 10))),
		subtleStyle.Render(tr("welcome.session"))+renderStatusDot(sessReady)+" "+statusStyle.Render(sessText),
		subtleStyle.Render(tr("welcome.mcp"))+renderStatusDot(mcpOK)+" "+statusStyle.Render(fileMCPStatusText(true)),
		subtleStyle.Render(tr("welcome.herdr"))+renderStatusDot(hc.Found)+" "+statusStyle.Render("Herdr/"+hc.text(true)),
		subtleStyle.Render(tr("welcome.collab"))+statusStyle.Render(tr("welcome.collab.text")),
	)
	if agentsLine != "" {
		rows = append(rows, subtleStyle.Render(tr("welcome.rules"))+statusStyle.Render(agentsLine))
	}
	if width >= 54 {
		rows = append(rows, subtleStyle.Render(tr("welcome.terminal"))+subtleStyle.Render(shortenPath(fmt.Sprintf("hc run --bg --name muse %s terminal", exe), max(innerW-10, 12))))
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

	quickBar := renderKeyHint("/", tr("hint.slash")) + subtleStyle.Render(" · ") +
		renderKeyHint("@", tr("hint.files")) + subtleStyle.Render(" · ") +
		renderKeyHint("!", tr("hint.shell")) + subtleStyle.Render(" · ") +
		renderKeyHint("Ctrl+B", tr("hint.sidebar")) + subtleStyle.Render(" · ") +
		renderKeyHint("?", tr("hint.shortcuts")) + subtleStyle.Render(" · ") +
		renderKeyHint("/help", tr("hint.help"))
	lines = append(lines, "", centerBlockLine(quickBar, width), "")
	return lines
}
