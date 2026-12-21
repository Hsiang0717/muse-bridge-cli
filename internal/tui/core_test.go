package tui

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"muse/internal/session"
	"muse/internal/terminal"
)

func TestIsReply(t *testing.T) {
	base := map[string]any{
		"event_name": "message.assistant",
		"seq":        float64(10),
		"payload": map[string]any{
			"display_text": "hi", "status": "completed", "message_id": "m1",
		},
	}
	if !session.IsReply(base, 9) {
		t.Fatal("genuine reply rejected")
	}
	if session.IsReply(base, 10) {
		t.Fatal("old reply accepted")
	}
	push := map[string]any{
		"event_name": "message.assistant", "seq": float64(11),
		"reply_to_message_id": "m2",
		"payload": map[string]any{
			"display_text": "background", "status": "completed", "message_id": "m2",
		},
	}
	if session.IsReply(push, 9) {
		t.Fatal("proactive push accepted as reply")
	}
	partial := map[string]any{
		"event_name": "message.assistant", "seq": float64(12),
		"payload": map[string]any{"display_text": "partial", "message_id": "m3"},
	}
	if session.IsReply(partial, 9) {
		t.Fatal("unfinished reply accepted")
	}
	quote := map[string]any{
		"event_name": "message.assistant", "seq": float64(13),
		"reply_to_message_id": "user-msg",
		"payload": map[string]any{
			"display_text": "answer", "status": "completed", "message_id": "m4",
		},
	}
	if !session.IsReply(quote, 9) {
		t.Fatal("quoting reply rejected")
	}
}

type mockSender struct{ got []string }

func (m *mockSender) Send(text string) (string, error) {
	m.got = append(m.got, text)
	return "reply to: " + text, nil
}

func TestTerminalLoop(t *testing.T) {
	in := strings.NewReader("hello\n<<<BEGIN>>>\nline1\nline2\n<<<SEND>>>\n\n")
	var out bytes.Buffer
	mock := &mockSender{}
	terminal.RunTerminal(in, &out, mock)
	// Messages are plain text (no [project: ...] / [via hc]
	// prefix); markers stay stable.
	if len(mock.got) != 2 || mock.got[0] != "hello" ||
		mock.got[1] != "line1\nline2" {
		t.Fatalf("sender got %q", mock.got)
	}
	// Each message is acknowledged on arrival, before its reply.
	// (With an instant mock sender the acks may all land before the
	// first reply, so check the markers, not the exact interleave.)
	got := out.String()
	for _, marker := range []string{
		"<<<MUSE-READY>>>", "<<<MUSE-RECEIVED #1>>>", "<<<MUSE-RECEIVED #2>>>",
		"reply to: " + mock.got[0], "reply to: " + mock.got[1],
	} {
		if !strings.Contains(got, marker) {
			t.Fatalf("output missing %q:\n%q", marker, got)
		}
	}
	if strings.Count(got, "<<<MUSE-REPLY-BEGIN>>>") != 2 ||
		strings.Count(got, "<<<MUSE-REPLY-END>>>") != 2 {
		t.Fatalf("reply markers unbalanced:\n%q", got)
	}
}

// blockingSender holds the first reply until released, simulating a
// slow gateway turn.
type blockingSender struct {
	release chan struct{}
	once    sync.Once
}

func (b *blockingSender) Send(text string) (string, error) {
	b.once.Do(func() { <-b.release })
	return "reply to: " + text, nil
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A message that arrives while a reply is still generating must be
// acknowledged immediately (queued), not after the reply lands —
// otherwise the sending agent cannot tell queued from lost.
func TestTerminalAckWhileBusy(t *testing.T) {
	inR, inW := io.Pipe()
	out := &lockedBuffer{}
	sender := &blockingSender{release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		terminal.RunTerminal(inR, out, sender)
		close(done)
	}()

	waitFor := func(marker string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(out.String(), marker) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("never saw %q; output:\n%q", marker, out.String())
	}

	if _, err := io.WriteString(inW, "first\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("<<<MUSE-RECEIVED #1>>>")
	if _, err := io.WriteString(inW, "second\n"); err != nil {
		t.Fatal(err)
	}
	// First reply is still blocked, yet the second message is acked.
	waitFor("<<<MUSE-RECEIVED #2>>>")
	if strings.Contains(out.String(), "<<<MUSE-REPLY-BEGIN>>>") {
		t.Fatalf("reply printed before release:\n%q", out.String())
	}
	close(sender.release)
	inW.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("terminal loop did not finish")
	}
	got := out.String()
	if strings.Index(got, "first") > strings.Index(got, "second") ||
		strings.Count(got, "<<<MUSE-REPLY-BEGIN>>>") != 2 {
		t.Fatalf("replies out of order or missing:\n%q", got)
	}
}
