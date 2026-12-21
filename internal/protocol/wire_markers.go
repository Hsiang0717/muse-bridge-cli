package protocol

// Reverse-engineered upstream message markers embedded inside assistant text.
// Keeping these patterns inside internal/protocol prevents raw upstream token
// formats from leaking across session, TUI, MCP, or terminal packages.

import (
	"regexp"
	"strings"
)

const (
	WidgetTokenPrefix  = "[[hatch_widget:"
	WidgetTokenSuffix  = "]]"
	ChoicesShownPrefix = "[Choices shown with this message:"
)

var (
	// [[hatch_widget:<id>]] embed tokens.
	WidgetTokenRe = regexp.MustCompile(`\[\[hatch_widget:[^\]]*\]\]`)
	// Unclosed token running to end of text (truncated/malformed).
	WidgetTokenTailRe = regexp.MustCompile(`\[\[hatch_widget:[^\]]*$`)
	// [Choices shown with this message: "a", "b".] metadata lines.
	ChoicesShownRe = regexp.MustCompile(`\[Choices shown with this message:[^\n]*\]`)
	choicesQuoteRe = regexp.MustCompile(`"([^"]+)"`)
)

// ParseWidgetTokenID returns the widget id inside a matched
// [[hatch_widget:<id>]] token.
func ParseWidgetTokenID(token string) string {
	return strings.TrimSuffix(strings.TrimPrefix(token, WidgetTokenPrefix), WidgetTokenSuffix)
}

// ExtractChoicesShownOptions extracts quoted choice labels from a matched
// [Choices shown with this message: ...] line.
func ExtractChoicesShownOptions(match string) []string {
	var opts []string
	for _, q := range choicesQuoteRe.FindAllStringSubmatch(match, -1) {
		opts = append(opts, q[1])
	}
	return opts
}

// UpstreamMarkerPrefixes returns the openings of upstream-emitted markers so
// streaming sanitizers can hold back partial marker prefixes.
func UpstreamMarkerPrefixes() []string {
	return []string{WidgetTokenPrefix, ChoicesShownPrefix}
}

// ContainsUpstreamMarker reports whether text still carries any raw upstream
// message marker.
func ContainsUpstreamMarker(text string) bool {
	return strings.Contains(text, WidgetTokenPrefix) ||
		strings.Contains(text, ChoicesShownPrefix)
}
