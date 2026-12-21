package main

// User-uploaded attachments in synced history. Verified live
// 2026-12-21 (probe-history, main):
// payload.metadata.attachments[] = {bytes_len, caption, filename,
// height, kind, mime_type, path, sha256, transcription, width}.
// Before this, attachment-only user messages rendered as bare text
// (or were dropped when the text was empty), so the transcript
// silently lost what was actually sent.

import (
	"fmt"
	"strings"
)

type historyAttachment struct {
	Filename      string
	Kind          string
	Mime          string
	Caption       string
	Transcription string
	Bytes         int64
	Width         int
	Height        int
}

func parseHistoryAttachments(e map[string]any) []historyAttachment {
	md, _ := eventPayload(e)["metadata"].(map[string]any)
	raw, _ := md["attachments"].([]any)
	var out []historyAttachment
	for _, item := range raw {
		a, ok := item.(map[string]any)
		if !ok {
			continue
		}
		att := historyAttachment{
			Filename:      strField(a, "filename"),
			Kind:          strField(a, "kind"),
			Mime:          strField(a, "mime_type"),
			Caption:       strField(a, "caption"),
			Transcription: strField(a, "transcription"),
		}
		if n, ok := a["bytes_len"].(float64); ok {
			att.Bytes = int64(n)
		}
		if n, ok := a["width"].(float64); ok {
			att.Width = int(n)
		}
		if n, ok := a["height"].(float64); ok {
			att.Height = int(n)
		}
		out = append(out, att)
	}
	return out
}

// attachmentLines renders one summary line per attachment, plus an
// indented caption / transcription line when present. Everything
// passes the central sanitizer; the transcription is truncated so
// a long voice note cannot flood the transcript.
func attachmentLines(atts []historyAttachment) []string {
	var lines []string
	for _, a := range atts {
		name := sanitizeDisplayText(a.Filename)
		if name == "" {
			name = sanitizeDisplayText(a.Kind)
		}
		if name == "" {
			name = tr("附件")
		}
		var meta []string
		if a.Mime != "" {
			meta = append(meta, sanitizeDisplayText(a.Mime))
		}
		if a.Bytes > 0 {
			meta = append(meta, humanBytes(a.Bytes))
		}
		if a.Width > 0 && a.Height > 0 {
			meta = append(meta, fmt.Sprintf("%dx%d", a.Width, a.Height))
		}
		line := tr("[附件] ") + name
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, ", ") + ")"
		}
		lines = append(lines, line)
		if c := strings.Join(strings.Fields(sanitizeDisplayText(a.Caption)), " "); c != "" {
			lines = append(lines, "  "+c)
		}
		if t := strings.Join(strings.Fields(sanitizeDisplayText(a.Transcription)), " "); t != "" {
			if r := []rune(t); len(r) > 200 {
				t = string(r[:200]) + "…"
			}
			lines = append(lines, tr("  逐字稿：")+t)
		}
	}
	return lines
}
