package session

// Send + reply collection. Live delta events (chat.subscribe) drive
// partial display so the user sees text as it is written; the final
// reply is still confirmed from chat.history, because threaded
// replies never arrive live and only the history shape carries the
// reply_to discriminator separating a genuine reply from proactive
// background pushes.

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"muse/internal/config"
	"muse/internal/protocol"
)

func EventText(e map[string]any) string {
	return protocol.EventText(e)
}

// IsReply reports whether a history event is a genuine assistant reply
// after the baseline seq. Proactive pushes point reply_to_message_id at
// themselves; a reply still being written has no status yet.
func IsReply(e map[string]any, baseline int64) bool {
	return protocol.IsReplyEvent(e, baseline)
}

func History(g *protocol.Gateway, limit int) ([]map[string]any, error) {
	return HistoryIn(g, "", limit)
}

// HistoryIn reads one session's history; sessionID "" is the main chat.
func HistoryIn(g *protocol.Gateway, sessionID string, limit int) ([]map[string]any, error) {
	return g.FetchChatHistory(sessionID, limit)
}

func LastSeq(g *protocol.Gateway) (int64, error) { return LastSeqIn(g, "") }

func LastSeqIn(g *protocol.Gateway, sessionID string) (int64, error) {
	events, err := HistoryIn(g, sessionID, 1)
	if err != nil {
		return 0, err
	}
	var max int64
	for _, e := range events {
		if s := protocol.EventSeq(e); s > max {
			max = s
		}
	}
	return max, nil
}

// DeltaEvent is one parsed live record from chat.subscribe.
type DeltaEvent = protocol.DeltaEvent

// ParseDelta extracts displayable content from one ndjson record.
func ParseDelta(line []byte) DeltaEvent {
	return protocol.ParseDelta(line)
}

// PartialReply returns in-progress assistant text after baseline, for
// display only. Final acceptance still requires IsReply.
func PartialReply(events []map[string]any, baseline int64) string {
	return protocol.PartialReplyText(events, baseline)
}

// SendAndWait is SendAndWaitStream without display callbacks.
func SendAndWait(g *protocol.Gateway, nodeID, text string, wait time.Duration) (string, error) {
	return SendAndWaitStream(g, nodeID, text, wait, nil, nil)
}

func SendAndWaitIn(g *protocol.Gateway, sessionID, nodeID, text string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	return SendAndWaitStreamIn(g, sessionID, nodeID, text, wait, onPartial, onTool)
}

// SendAndWaitStream sends text, streams partial reply text to
// onPartial (full accumulated text each call) and tool/activity
// labels to onTool, and returns the history-confirmed final reply.
// wait<=0 is fire-and-forget. The baseline history read must succeed
// before sending, or an old reply could pass as the new one.
func SendAndWaitStream(g *protocol.Gateway, nodeID, text string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	return SendAndWaitStreamIn(g, "", nodeID, text, wait, onPartial, onTool)
}

// SendAndWaitStreamIn sends into one session ("" = main chat) and
// waits event-driven: chat.subscribe deltas drive partials for the
// main chat, and sessions.updated activity events (verified live
// 2026-12-18 for thread sessions) wake one history check each.
// No timed polling; the only timers are the overall deadline and
// the post-done grace period.
func SendAndWaitStreamIn(g *protocol.Gateway, sessionID, nodeID, text string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	return SendAndWaitItemsIn(g, sessionID, nodeID, text, nil, wait, onPartial, onTool)
}

func SendAndWaitItemsIn(g *protocol.Gateway, sessionID, nodeID, text string, attachPaths []string, wait time.Duration, onPartial func(string), onTool func(string)) (string, error) {
	var items []map[string]any
	if len(attachPaths) > 0 {
		var err error
		items, err = PrepareChatItems(text, attachPaths, config.CurrentProject(), func(filename string, data []byte) (string, error) {
			return UploadFileToWorkspace(g, filename, data)
		})
		if err != nil {
			return "", err
		}
	} else {
		items = []map[string]any{{"type": "text", "text": text}}
	}

	baseline, err := LastSeqIn(g, sessionID)
	if err != nil {
		return "", fmt.Errorf("baseline history read failed, not sending: %w", err)
	}

	// Subscribe before sending so early events are not missed.
	var deltaCh chan protocol.ServiceFrame
	if wait > 0 {
		ch, err := g.OpenChatSubscribe()
		if err != nil {
			return "", fmt.Errorf("subscribe failed, not sending: %w", err)
		}
		deltaCh = ch
		defer g.UnregisterStream(ch)
	}

	echoCh, err := g.OpenChatStream(sessionID, nodeID, items)
	if err != nil {
		return "", err
	}
	g.UnregisterStream(echoCh)
	if wait <= 0 {
		return "", nil
	}

	accumulated := ""
	doneText := ""
	var ndjsonBuf []byte

	emitPartial := func(t string) {
		if onPartial != nil && t != "" && t != accumulated {
			accumulated = t
			onPartial(t)
		}
	}
	// checkHistory pulls history once (event-triggered) and
	// reports the confirmed final reply when it has landed.
	checkHistory := func() (string, bool) {
		events, err := HistoryIn(g, sessionID, 10)
		if err != nil {
			return "", false
		}
		for _, e := range events {
			if IsReply(e, baseline) {
				return EventText(e), true
			}
		}
		emitPartial(PartialReply(events, baseline))
		return "", false
	}

	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	// Active-turn poll: side sessions do not receive delta text
	// events, and sessions.updated can arrive before history commits.
	// Poll every 1.5s ONLY while this turn is actively waiting (and
	// skip when live deltas flowed in the last 3s). Stops immediately
	// when the turn finishes — zero idle polling.
	activePoll := time.NewTicker(1500 * time.Millisecond)
	defer activePoll.Stop()
	var lastDeltaAt time.Time
	var grace <-chan time.Time

	for {
		select {
		case <-deadline.C:
			if doneText != "" {
				return doneText, nil
			}
			if accumulated != "" {
				return accumulated, fmt.Errorf("reply may be incomplete after %s", wait)
			}
			return "", fmt.Errorf("no assistant reply within %s; check history later", wait)
		case <-activePoll.C:
			if !lastDeltaAt.IsZero() && time.Since(lastDeltaAt) < 3*time.Second {
				continue
			}
			if reply, ok := checkHistory(); ok {
				return reply, nil
			}
		case <-grace:
			// Live stream said done but history has not caught
			// up: trust the completed transcript.
			if reply, ok := checkHistory(); ok {
				return reply, nil
			}
			return doneText, nil
		case <-g.Done():
			return accumulated, fmt.Errorf("gateway connection closed while waiting for reply")
		case sf := <-deltaCh:
			if sf.Reset != nil {
				return accumulated, fmt.Errorf("subscribe stream reset while waiting for reply")
			}
			var data []byte
			if sf.Response != nil {
				data = sf.Response.Body
			} else if sf.Chunk != nil {
				data = sf.Chunk.Data
			}
			ndjsonBuf = append(ndjsonBuf, data...)
			for {
				i := bytes.IndexByte(ndjsonBuf, '\n')
				if i < 0 {
					break
				}
				line := ndjsonBuf[:i]
				ndjsonBuf = ndjsonBuf[i+1:]
				if ge, ok := protocol.ParseGatewayEvent(line); ok && !ge.StatusOnly && (ge.Name == "sessions.updated" || ge.Name == "task.status") {
					if sessionID == "" || ge.SessionID == "" || ge.SessionID == sessionID {
						if reply, ok := checkHistory(); ok {
							return reply, nil
						}
					}
					continue
				}
				switch d := ParseDelta(line); d.Kind {
				case "append":
					lastDeltaAt = time.Now()
					emitPartial(MergeDelta(accumulated, d.Text))
				case "done":
					doneText = d.Text
					emitPartial(d.Text)
					if reply, ok := checkHistory(); ok {
						return reply, nil
					}
					grace = time.After(3 * time.Second)
				case "tool":
					if onTool != nil {
						onTool(d.Text)
					}
				}
			}
		}
	}
}

// MergeDelta folds one delta chunk into the accumulated partial.
// Chunks are normally appends, but a cumulative snapshot chunk
// (starts with everything so far) or a retransmitted chunk
// (already the suffix) must not duplicate text in the stream.
func MergeDelta(accumulated, chunk string) string {
	if chunk == "" {
		return accumulated
	}
	if accumulated == "" {
		return chunk
	}
	if strings.HasPrefix(chunk, accumulated) {
		return chunk // cumulative snapshot
	}
	if strings.HasSuffix(accumulated, chunk) {
		return accumulated // retransmitted chunk
	}
	// Boundary overlap: longest suffix of accumulated that is a
	// prefix of chunk, when distinctive enough to not be chance.
	maxK := min(len(accumulated), len(chunk)-1)
	for k := maxK; k >= 4; k-- {
		if (k >= 8 || k*2 >= len(chunk)) &&
			strings.HasSuffix(accumulated, chunk[:k]) {
			return accumulated + chunk[k:]
		}
	}
	return accumulated + chunk
}
