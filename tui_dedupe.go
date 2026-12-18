package main

// Deduplication for the three ways one message can reach the TUI:
// live partial deltas, the history-confirmed final reply, and idle
// history sync. Message IDs are the primary key, but they are not
// always present/stable and the final text returned by the send path
// (delta transcript) can differ in whitespace/markdown from the
// history display_text, so own-send/own-reply echoes are also matched
// by normalized content. Without this, sync re-appended the whole
// assistant message after later blocks (e.g. a !shell result),
// which looked like interleaved duplication in the conversation.

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
)

// normalizeForDedupe reduces text to its letter/digit/CJK core so
// markdown markers, punctuation, whitespace, and any legacy
// [project: ...] / [via hc] prefixes do not defeat echo matching.
func normalizeForDedupe(text string) string {
	// Same cleaned text the user sees, so a raw history echo
	// (widget token, markers) matches the rendered summary.
	text = sanitizeDisplayText(text)
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func contentFingerprint(role, text string) string {
	sum := sha256.Sum256([]byte(role + "\x00" + normalizeForDedupe(text)))
	return hex.EncodeToString(sum[:8])
}

// echoEntry is one message this TUI already rendered itself (own
// send or own reply). Its history echo must be skipped exactly once.
type echoEntry struct {
	role string
	norm string
}

const maxEchoEntries = 32

func (m *tuiModel) rememberEcho(role, text string) {
	norm := normalizeForDedupe(text)
	if norm == "" {
		return
	}
	m.echoes = append(m.echoes, echoEntry{role: role, norm: norm})
	if len(m.echoes) > maxEchoEntries {
		m.echoes = m.echoes[len(m.echoes)-maxEchoEntries:]
	}
}

// consumeEcho reports whether text is the history echo of a message
// already rendered here, consuming that echo record. Matching is
// normalized equality, or containment when the shorter side is long
// enough to be distinctive (delta transcript vs history text, or a
// partial that later completed).
func (m *tuiModel) consumeEcho(role, text string) bool {
	norm := normalizeForDedupe(text)
	if norm == "" {
		return false
	}
	for i, e := range m.echoes {
		if e.role != role {
			continue
		}
		if e.norm == norm || echoContains(e.norm, norm) {
			m.echoes = append(m.echoes[:i], m.echoes[i+1:]...)
			return true
		}
	}
	return false
}

func echoContains(a, b string) bool {
	short, long := a, b
	if len([]rune(short)) > len([]rune(long)) {
		short, long = long, short
	}
	// Require a distinctive length and that the shorter text is
	// most of the longer one, so a short generic reply ("收到")
	// never swallows a different longer message.
	if len([]rune(short)) < 20 {
		return false
	}
	if float64(len([]rune(short))) < 0.6*float64(len([]rune(long))) {
		return false
	}
	return strings.Contains(long, short)
}

// partialBlock tracks an interrupted partial reply already shown in
// lines, so the completed history version replaces it in place
// instead of being appended as a second copy.
type partialBlock struct {
	start int
	count int
	norm  string
}

// replacePartial swaps the interrupted partial block for the final
// rendered block. Returns false when msg is not that completion.
func (m *tuiModel) replacePartial(msg syncMessage) bool {
	if m.pendingPartial == nil || msg.Role != "assistant" {
		return false
	}
	norm := normalizeForDedupe(msg.Text)
	p := m.pendingPartial
	if norm == "" || !(strings.HasPrefix(norm, p.norm) || echoContains(p.norm, norm)) {
		return false
	}
	if p.start < 0 || p.start+p.count > len(m.lines) {
		m.pendingPartial = nil
		return false
	}
	clean := sanitizeDisplayText(msg.Text)
	block := []string{museStyle.Render("Muse"), m.renderMarkdown(clean), ""}
	for _, w := range msg.Widgets {
		block = append(block[:len(block)-1], statusStyle.Render(widgetSummary(w)), "")
	}
	out := make([]string, 0, len(m.lines)-p.count+len(block))
	out = append(out, m.lines[:p.start]...)
	out = append(out, block...)
	out = append(out, m.lines[p.start+p.count:]...)
	m.lines = out
	m.pendingPartial = nil
	m.lastReply = clean
	return true
}
