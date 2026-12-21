package session

// Central display sanitizer: the single pipeline every piece of
// text passes through before it can reach the screen, the
// transcript export, the clipboard, or a search result.
//
// Why central: internal machine markers kept leaking one surface
// at a time (AGENTS.md injection block, then [[hatch_widget:...]]
// option tokens). Fixing each render site individually means the
// next marker leaks through whichever site was forgotten. So
// renderSync, streaming partials, the final reply, refresh()
// (last defense over all conversation lines), View() status/header,
// export, /copy, and /search all funnel through here, and the
// dedupe normalizer uses the same cleaned text so echoes match.
//
// Verified gateway shape (2026-12-18, live history probe):
// payload.widgets[] = {kind, widget_id, data:{options:[...]},
// display_text, fallback_text, state:{version, data:{selectedText}}}
// while display_text carries the raw [[hatch_widget:<id>]] token.
// Option text therefore comes from the payload, never from parsing
// the token; a token without payload data degrades to a summary
// line, never to a fake button.

import (
	"regexp"
	"strings"

	"muse/internal/i18n"
	"muse/internal/protocol"
)

func FirstLine(text string) string {
	if i := strings.Index(text, "\n"); i >= 0 {
		return text[:i] + " …"
	}
	return text
}

// DisplayWidget is one gateway widget attached to a message.
type DisplayWidget struct {
	ID       string
	Kind     string // "option" for choice buttons; anything else is a card
	Options  []string
	Selected string // state.data.selectedText, set once tapped in the App
	Fallback string
}

// ParseEventWidgets extracts payload.widgets from a history event.
func ParseEventWidgets(e map[string]any) []DisplayWidget {
	raw, _ := protocol.EventPayload(e)["widgets"].([]any)
	var out []DisplayWidget
	for _, item := range raw {
		w, ok := item.(map[string]any)
		if !ok {
			continue
		}
		dw := DisplayWidget{
			ID:       protocol.StrField(w, "widget_id"),
			Kind:     protocol.StrField(w, "kind"),
			Fallback: protocol.StrField(w, "fallback_text"),
		}
		if data, ok := w["data"].(map[string]any); ok {
			if opts, ok := data["options"].([]any); ok {
				for _, o := range opts {
					if s, ok := o.(string); ok && strings.TrimSpace(s) != "" {
						dw.Options = append(dw.Options, s)
					}
				}
			}
		}
		if state, ok := w["state"].(map[string]any); ok {
			if sd, ok := state["data"].(map[string]any); ok {
				dw.Selected = protocol.StrField(sd, "selectedText")
			}
		}
		out = append(out, dw)
	}
	return out
}

// OptionWidget returns the first usable choice widget (kind
// "option" with at least one option), or nil.
func OptionWidget(widgets []DisplayWidget) *DisplayWidget {
	for i := range widgets {
		if widgets[i].Kind == "option" && len(widgets[i].Options) > 0 {
			return &widgets[i]
		}
	}
	return nil
}

// WidgetSummary is the readable stand-in rendered in the
// conversation for a widget: the choices themselves, plus the
// App-selected one when known. Never the raw token.
func WidgetSummary(w DisplayWidget) string {
	if w.Kind == "option" && len(w.Options) > 0 {
		opts := make([]string, len(w.Options))
		for i, o := range w.Options {
			opts[i] = SanitizeDisplayText(o)
		}
		s := i18n.T("[選項：") + strings.Join(opts, " / ") + "]"
		if w.Selected != "" {
			s += i18n.T("（已選：") + SanitizeDisplayText(w.Selected) + i18n.T("）")
		}
		return s
	}
	if fb := strings.TrimSpace(SanitizeDisplayText(w.Fallback)); fb != "" {
		return i18n.T("[卡片：") + FirstLine(fb) + "]"
	}
	return i18n.T("[卡片，請在 App 查看]")
}

const (
	// UnmatchedWidgetSummary replaces a widget token whose payload
	// we do not have (streaming delta, prose mention, old history).
	// It must never look pressable: there is no option text behind it.
	UnmatchedWidgetSummary = "[選項按鈕，請在 App 點選或直接打字回覆]"
	InternalMarkerSummary  = "[內部標記]"
)

var (
	// [[hatch_widget:<id>]] embed tokens.
	widgetTokenRe = regexp.MustCompile(`\[\[hatch_widget:[^\]]*\]\]`)
	// Unclosed token running to end of text (truncated/malformed).
	widgetTokenTailRe = regexp.MustCompile(`\[\[hatch_widget:[^\]]*$`)
	// Terminal protocol markers; framing for hc, never TUI content.
	museMarkerRe = regexp.MustCompile(`<<<MUSE-(?:READY|RECEIVED(?:\s+#\d+)?|REPLY-(?:BEGIN|END))>>>`)
	// [Choices shown with this message: "a", "b".] metadata lines.
	choicesShownRe = regexp.MustCompile(`\[Choices shown with this message:[^\n]*\]`)
	choicesQuoteRe = regexp.MustCompile(`"([^"]+)"`)
	// <hc from="t87">...</hc> source wrappers from other agents.
	hcWrapperOpenRe  = regexp.MustCompile(`<hc(?:\s[^>]*)?>`)
	hcFromAttrRe     = regexp.MustCompile(`<hc\b[^>]*\bfrom="([^"]+)"[^>]*>`)
	hcWrapperCloseRe = regexp.MustCompile(`</hc>`)
	// [hc-target] foreground info lines from herdr.hc results.
	hcTargetLineRe = regexp.MustCompile(`(?m)^[ \t]*\[hc-target\][^\n]*\n?`)
)

// ExtractHCFrom extracts the sender from a <hc from="..."> wrapper, if any.
func ExtractHCFrom(text string) string {
	if m := hcFromAttrRe.FindStringSubmatch(text); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// SanitizeInfo reports what the pipeline removed, for the one-line
// indicators the TUI already shows (hc origin, AGENTS.md loaded).
type SanitizeInfo struct {
	ViaHC       bool
	HCFrom      string
	AgentsFiles int
}

// SanitizeDisplayText cleans text for any display surface. It is
// idempotent: cleaning cleaned text changes nothing.
func SanitizeDisplayText(text string) string {
	clean, _ := SanitizeDisplay(text, nil)
	return clean
}

// SanitizeDisplay is the pipeline. widgets, when known, lets a
// token be replaced by its real summary; without them the token
// degrades to UnmatchedWidgetSummary.
func SanitizeDisplay(text string, widgets []DisplayWidget) (string, SanitizeInfo) {
	var info SanitizeInfo
	rest := text
	// Legacy machine prefixes + AGENTS.md block, any interleaving
	// (same contract StripMessageMarkersInfo always had).
	for {
		var n int
		rest, n = StripAgentsBlockInfo(rest)
		info.AgentsFiles += n
		line, tail, found := strings.Cut(rest, "\n")
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "[project:") && strings.HasSuffix(trimmed, "]"):
		case trimmed == ViaHCMarker:
			info.ViaHC = true
		default:
			goto prefixesDone
		}
		if !found {
			rest = ""
			goto prefixesDone
		}
		rest = tail
	}
prefixesDone:
	// An AGENTS.md block can also sit mid-text (gateway
	// display_text); StripAgentsBlockInfo already handled every
	// occurrence above, this is just belt-and-braces for blocks
	// that appear after a non-marker first line.
	if strings.Contains(rest, "<agents-md ") {
		var n int
		rest, n = StripAgentsBlockInfo(rest)
		info.AgentsFiles += n
	}
	rest = hcTargetLineRe.ReplaceAllString(rest, "")
	if hcWrapperOpenRe.MatchString(rest) {
		info.ViaHC = true
		if from := ExtractHCFrom(rest); from != "" {
			info.HCFrom = from
		}
	}
	rest = hcWrapperOpenRe.ReplaceAllString(rest, "")
	rest = hcWrapperCloseRe.ReplaceAllString(rest, "")
	// Choices metadata: keep the choice texts as a summary, drop
	// the machine phrasing. When payload widgets are present the
	// caller renders their summary separately, so drop it entirely.
	rest = choicesShownRe.ReplaceAllStringFunc(rest, func(m string) string {
		if OptionWidget(widgets) != nil {
			return ""
		}
		var opts []string
		for _, q := range choicesQuoteRe.FindAllStringSubmatch(m, -1) {
			opts = append(opts, q[1])
		}
		if len(opts) == 0 {
			return i18n.T("[選項]")
		}
		return i18n.T("[選項：") + strings.Join(opts, " / ") + "]"
	})
	// Widget tokens: matched payload -> summary (or nothing when
	// the caller renders the summary itself); unmatched -> honest
	// non-pressable summary. A token alone on its line is removed
	// with the line when a summary will be appended separately.
	byID := map[string]DisplayWidget{}
	for _, w := range widgets {
		byID[w.ID] = w
	}
	rest = widgetTokenRe.ReplaceAllStringFunc(rest, func(m string) string {
		id := strings.TrimSuffix(strings.TrimPrefix(m, "[[hatch_widget:"), "]]")
		if w, ok := byID[id]; ok {
			if w.Kind == "option" {
				return "" // summary + interactive menu rendered by caller
			}
			return WidgetSummary(w)
		}
		return i18n.T(UnmatchedWidgetSummary)
	})
	rest = widgetTokenTailRe.ReplaceAllString(rest, i18n.T(UnmatchedWidgetSummary))
	// Terminal protocol markers: drop whole-line ones, summarize
	// inline mentions so prose about them stays readable.
	rest = museMarkerRe.ReplaceAllStringFunc(rest, func(m string) string {
		return InternalMarkerSummary
	})
	rest = dropMarkerOnlyLines(rest)
	// Collapse blank runs left by removals; preserve the rest.
	for strings.Contains(rest, "\n\n\n") {
		rest = strings.ReplaceAll(rest, "\n\n\n", "\n\n")
	}
	return strings.Trim(rest, " \t\r\n"), info
}

// dropMarkerOnlyLines removes lines that contain nothing but an
// internal-marker summary (protocol framing on its own line).
func dropMarkerOnlyLines(text string) string {
	if !strings.Contains(text, InternalMarkerSummary) {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, l := range lines {
		if strings.TrimSpace(l) == InternalMarkerSummary {
			continue
		}
		kept = append(kept, l)
	}
	return strings.Join(kept, "\n")
}

// markerPrefixes are the openings of every internal marker. A
// streaming partial ending in a prefix of one of these (or in an
// unclosed marker) must hold that tail back: showing half a token
// for one frame is the same bug as showing the whole token.
var markerPrefixes = []string{
	"[[hatch_widget:",
	"[Choices shown with this message:",
	"<<<MUSE-",
	"<agents-md ",
	"[project:",
	"[via hc]",
	"[hc-target]",
	"<hc from=",
	"</hc>",
	"以下是本機的常駐指令",
}

// SanitizeStreamingText cleans a streaming partial. Besides the
// full pipeline, it holds back any trailing fragment that could
// still grow into an internal marker once the next chunk lands.
func SanitizeStreamingText(text string) string {
	return SanitizeDisplayText(HoldBackPartialMarker(text))
}

// HoldBackPartialMarker trims a trailing partial marker: either an
// unclosed marker start (no closing bracket yet) or a suffix that
// is a proper prefix of a known marker opening.
func HoldBackPartialMarker(text string) string {
	// Unclosed full openings.
	for _, open := range []string{"[[hatch_widget:", "[Choices shown with this message:", "<<<MUSE-", "<agents-md "} {
		if i := strings.LastIndex(text, open); i >= 0 {
			tail := text[i:]
			closed := strings.Contains(tail, "]]") || strings.Contains(tail, ">>>") ||
				strings.Contains(tail, "</agents-md>") ||
				(open == "[Choices shown with this message:" && strings.Contains(tail, "]"))
			if !closed {
				text = text[:i]
			}
		}
	}
	// Suffix that is a proper prefix of a marker opening.
	best := 0
	for _, open := range markerPrefixes {
		maxK := min(len(open)-1, len(text))
		for k := maxK; k > best; k-- {
			if strings.HasSuffix(text, open[:k]) {
				best = k
				break
			}
		}
	}
	if best > 0 {
		text = text[:len(text)-best]
	}
	return text
}

// ContainsInternalMarker reports whether text still carries any
// raw internal marker. Used by tests as the leak detector over
// every surface; production code sanitizes instead of checking.
func ContainsInternalMarker(text string) bool {
	for _, s := range []string{
		"[[hatch_widget:", "[Choices shown with this message:",
		"<<<MUSE-", "<agents-md ", "</agents-md>",
		"[via hc]", "[hc-target]",
	} {
		if strings.Contains(text, s) {
			return true
		}
	}
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[project:") && strings.HasSuffix(t, "]") {
			return true
		}
	}
	return hcWrapperOpenRe.MatchString(text)
}
