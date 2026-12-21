package session

// Temporary diagnostic: read chat.history for one session and print
// each event payload shape (key tree + types, truncated string
// previews, secrets and URL queries redacted), to reverse how
// non-text presentation items (e.g. assistant images) arrive.
// Read-only: one history GET, no sends, no file writes.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	"muse/internal/protocol"
)

func CmdProbeHistory(args []string) int {
	session := "" // empty: project session; "main": main chat; else raw id
	limit := 20
	fetchMedia := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--session" && i+1 < len(args):
			session = args[i+1]
			i++
		case args[i] == "--fetch-media":
			fetchMedia = true
		case args[i] == "--limit" && i+1 < len(args):
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "error: --limit needs a positive number")
				return 2
			}
			limit = n
			i++
		default:
			fmt.Fprintln(os.Stderr, "usage: muse probe-history [--session <id|main>] [--limit N] [--fetch-media]")
			return 2
		}
	}

	s := &GatewaySender{}
	sessionID := session
	switch session {
	case "":
		sess, err := s.ResolveProjectSession()
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: resolve project session:", err)
			return 1
		}
		sessionID = sess.ID
		fmt.Printf("project session: %s (id %s…)\n", sess.Title, sess.ID[:min(8, len(sess.ID))])
	case "main":
		sessionID = ""
		fmt.Println("session: main chat")
	default:
		fmt.Printf("session: %s…\n", sessionID[:min(8, len(sessionID))])
	}

	gw, _, err := s.Get()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: gateway:", err)
		return 1
	}
	events, err := HistoryIn(gw, sessionID, limit)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: history:", err)
		return 1
	}
	fmt.Printf("history: %d events (limit %d)\n", len(events), limit)
	for _, e := range events {
		name, _ := e["event_name"].(string)
		mark := ""
		if name == "message.assistant" && strings.TrimSpace(EventText(e)) == "" {
			mark = "  <-- empty eventText (TUI drops this)"
		}
		fmt.Printf("\n=== seq=%d event_name=%s%s ===\n", protocol.EventSeq(e), name, mark)
		for _, line := range ProbeShapeLines("", e, 0) {
			fmt.Println(line)
		}
	}
	if fetchMedia {
		ProbeFetchMedia(gw, events)
	}
	return 0
}

// ProbeFetchMedia tries to download each delta.presentation image
// through the gateway tunnel: the payload variants.original URL host
// does not resolve publicly, so replay its path as a daemon GET and
// report byte count + sha256 against the payload byte_len. The path
// comes from the server payload, not a hardcoded endpoint.
func ProbeFetchMedia(gw *protocol.Gateway, events []map[string]any) {
	for _, e := range events {
		if e["event_name"] != "delta.presentation" {
			continue
		}
		p := protocol.EventPayload(e)
		data, _ := p["data"].(map[string]any)
		images, _ := data["images"].([]any)
		for _, raw := range images {
			img, _ := raw.(map[string]any)
			variants, _ := img["variants"].(map[string]any)
			orig, _ := variants["original"].(string)
			u, err := url.Parse(orig)
			if err != nil || u.Path == "" {
				fmt.Printf("\nfetch-media seq=%d: unparseable variants.original\n", protocol.EventSeq(e))
				continue
			}
			want, _ := img["byte_len"].(float64)
			body, err := gw.FetchMediaRaw(u.Path)
			if err != nil {
				fmt.Printf("\nfetch-media seq=%d GET %s -> error: %v\n", protocol.EventSeq(e), u.Path, err)
				continue
			}
			sum := sha256.Sum256(body)
			fmt.Printf("\nfetch-media seq=%d GET %s -> %d bytes (payload byte_len=%d, match=%v) sha256=%s\n",
				protocol.EventSeq(e), u.Path, len(body), int64(want), int64(len(body)) == int64(want), hex.EncodeToString(sum[:]))
		}
	}
}

// ProbeShapeLines renders a decoded JSON value as an indented key
// tree: maps sorted by key, arrays with length (first 3 elements
// expanded), scalars with type and a redacted/truncated preview.
func ProbeShapeLines(key string, v any, depth int) []string {
	indent := strings.Repeat("  ", depth)
	label := key
	if label == "" {
		label = "(root)"
	}
	switch t := v.(type) {
	case map[string]any:
		lines := []string{fmt.Sprintf("%s%s: object(%d keys)", indent, label, len(t))}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lines = append(lines, ProbeShapeLines(k, t[k], depth+1)...)
		}
		return lines
	case []any:
		lines := []string{fmt.Sprintf("%s%s: array(len=%d)", indent, label, len(t))}
		for i, el := range t {
			if i >= 3 {
				lines = append(lines, fmt.Sprintf("%s  …(%d more)", indent, len(t)-3))
				break
			}
			lines = append(lines, ProbeShapeLines(fmt.Sprintf("[%d]", i), el, depth+1)...)
		}
		return lines
	case string:
		return []string{fmt.Sprintf("%s%s: string(len=%d) %s", indent, label, len(t), ProbeStringPreview(key, t))}
	case float64:
		return []string{fmt.Sprintf("%s%s: number(%v)", indent, label, t)}
	case bool:
		return []string{fmt.Sprintf("%s%s: bool(%v)", indent, label, t)}
	case nil:
		return []string{fmt.Sprintf("%s%s: null", indent, label)}
	default:
		return []string{fmt.Sprintf("%s%s: %T", indent, label, v)}
	}
}

// ProbeStringPreview truncates a string value for display, redacting
// sensitive keys entirely and stripping URL query/fragment (signed
// URLs carry credentials there).
func ProbeStringPreview(key, s string) string {
	lk := strings.ToLower(key)
	for _, bad := range []string{"token", "cookie", "secret", "password", "auth", "credential", "api_key", "apikey"} {
		if strings.Contains(lk, bad) {
			return "<redacted>"
		}
	}
	shown := s
	if strings.Contains(shown, "://") {
		if i := strings.IndexAny(shown, "?#"); i >= 0 {
			shown = shown[:i] + "?<redacted>"
		}
	}
	runes := []rune(shown)
	if len(runes) > 160 {
		shown = string(runes[:160]) + "…"
	}
	return strconv.Quote(shown)
}
