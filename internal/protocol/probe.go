package protocol

// Temporary diagnostic: open chat.subscribe and print raw ndjson
// records, to verify whether side (project) sessions push live
// events and what shape they take. Read-only; prints event names,
// top-level keys and a truncated line. No credentials are printed.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ProbeSessionResolver resolves the gateway and target session for probe
// commands, keeping internal/protocol decoupled from internal/session.
type ProbeSessionResolver func(sessionArg string) (gw *Gateway, sessionID, title string, err error)

func CmdProbeSubscribe(args []string, resolve ProbeSessionResolver) int {
	seconds := 60
	withSessionID := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--seconds" && i+1 < len(args):
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "error: --seconds needs a positive number")
				return 2
			}
			seconds = n
			i++
		case args[i] == "--with-session-id":
			withSessionID = true
		default:
			fmt.Fprintln(os.Stderr, "usage: muse probe-subscribe [--seconds N] [--with-session-id]")
			return 2
		}
	}

	gw, sessionID, title, err := resolve("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: resolve project session:", err)
		return 1
	}
	fmt.Printf("project session: %s (id %s…)\n", title, sessionID[:min(8, len(sessionID))])

	subID := ""
	if withSessionID {
		subID = sessionID
		fmt.Println("subscribe params: capabilities + session_id")
	} else {
		fmt.Println("subscribe params: capabilities only")
	}
	ch, err := gw.OpenChatSubscribeSession(subID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: open subscribe:", err)
		return 1
	}
	defer gw.UnregisterStream(ch)
	fmt.Printf("subscribed, listening %ds — trigger a message in the project session now\n", seconds)

	counts := map[string]int{}
	var buf []byte
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for time.Now().Before(deadline) {
		select {
		case sf := <-ch:
			var data []byte
			kind := ""
			if sf.Response != nil {
				data = sf.Response.Body
				kind = fmt.Sprintf("response status=%d", sf.Response.Status)
			} else if sf.Chunk != nil {
				data = sf.Chunk.Data
				kind = "chunk"
			} else if sf.Reset != nil {
				fmt.Printf("[%s] reset frame\n", time.Now().Format("15:04:05"))
				continue
			}
			if len(data) == 0 {
				fmt.Printf("[%s] %s (empty)\n", time.Now().Format("15:04:05"), kind)
				continue
			}
			buf = append(buf, data...)
			for {
				i := bytes.IndexByte(buf, '\n')
				if i < 0 {
					break
				}
				line := bytes.TrimSpace(buf[:i])
				buf = buf[i+1:]
				if len(line) == 0 {
					continue
				}
				name, keys := ProbeLineShape(line)
				counts[name]++
				shown := string(line)
				if len(shown) > 600 {
					shown = shown[:600] + "…(truncated)"
				}
				fmt.Printf("[%s] %s event=%s keys=%s\n  %s\n",
					time.Now().Format("15:04:05"), kind, name, strings.Join(keys, ","), shown)
			}
		case <-time.After(500 * time.Millisecond):
		}
	}
	if len(bytes.TrimSpace(buf)) > 0 {
		fmt.Printf("leftover partial line (%d bytes): %s\n", len(buf), string(buf[:min(600, len(buf))]))
	}
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Println("summary:")
	if len(names) == 0 {
		fmt.Println("  (no events received)")
	}
	for _, n := range names {
		fmt.Printf("  %s x%d\n", n, counts[n])
	}
	return 0
}

// ProbeLineShape extracts the event name and sorted top-level keys
// (plus payload keys as payload.<k>) from one ndjson record.
func ProbeLineShape(line []byte) (string, []string) {
	var ev map[string]any
	if err := json.Unmarshal(line, &ev); err != nil {
		return "(non-json)", nil
	}
	name := ""
	for _, k := range []string{"event", "type", "event_name"} {
		if v, ok := ev[k].(string); ok && v != "" {
			name = v
			break
		}
	}
	if name == "" {
		name = "(unnamed)"
	}
	var keys []string
	for k := range ev {
		keys = append(keys, k)
	}
	if p, ok := ev["payload"].(map[string]any); ok {
		for k := range p {
			keys = append(keys, "payload."+k)
		}
	}
	sort.Strings(keys)
	return name, keys
}
