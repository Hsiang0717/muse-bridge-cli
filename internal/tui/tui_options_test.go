package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/session"
)

func optionSyncMsg(seq int64, id string, options ...string) session.SyncMessage {
	return session.SyncMessage{
		Seq: seq, ID: id, Role: "assistant",
		Text: "要部署嗎？\n\n[[hatch_widget:widget-" + id + "]]",
		Widgets: []session.DisplayWidget{{
			ID: "widget-" + id, Kind: "option", Options: options,
		}},
	}
}

func captureSender(sent chan string) *session.GatewaySender {
	return &session.GatewaySender{SendFn: func(sessionID, text string, _, _ func(string)) (string, error) {
		sent <- text
		return "好", nil
	}}
}

func waitSent(t *testing.T, sent chan string) string {
	t.Helper()
	select {
	case s := <-sent:
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("nothing sent")
		return ""
	}
}

// Latest unanswered prompt is interactive; summary line renders;
// no raw token anywhere in lines or View.
func TestOptionPromptActivatesFromSync(t *testing.T) {
	m := testModel(t)
	m.lines = nil
	m.renderSync([]session.SyncMessage{optionSyncMsg(10, "a1", "部署", "先不要")})
	if m.activeOptions == nil || len(m.activeOptions.options) != 2 {
		t.Fatalf("prompt not active: %+v", m.activeOptions)
	}
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if session.ContainsInternalMarker(joined) || !strings.Contains(joined, "[選項：部署 / 先不要]") {
		t.Fatalf("summary missing or token leaked:\n%s", joined)
	}
	m.refresh()
	view := stripANSI(m.View())
	if session.ContainsInternalMarker(view) || !strings.Contains(view, "› 部署") ||
		!strings.Contains(view, "Enter 送出") {
		t.Fatalf("option menu missing in view:\n%s", view)
	}
}

// Enter sends the selected option's exact text (App tap parity),
// once only; navigation wraps with ↑↓ and Ctrl+P/N.
func TestOptionKeyboardSendExactTextOnce(t *testing.T) {
	m := testModel(t)
	sent := make(chan string, 4)
	m.sender = captureSender(sent)
	m.renderSync([]session.SyncMessage{optionSyncMsg(10, "a1", "部署選單鍵盤版", "只部署", "等一起")})
	m = pressKey(m, tea.KeyDown)
	if m.activeOptions.idx != 1 {
		t.Fatalf("down idx = %d", m.activeOptions.idx)
	}
	m2, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	m = m2.(tuiModel)
	m2, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	m = m2.(tuiModel)
	if m.activeOptions.idx != 1 {
		t.Fatalf("ctrl+n/p idx = %d", m.activeOptions.idx)
	}
	m = pressKey(m, tea.KeyEnter)
	if got := waitSent(t, sent); got != "只部署" {
		t.Fatalf("sent %q, want exact option text", got)
	}
	if m.activeOptions != nil {
		t.Fatal("prompt must be consumed after Enter")
	}
	// Double Enter cannot resend (busy now; empty input).
	m = pressKey(m, tea.KeyEnter)
	select {
	case extra := <-sent:
		t.Fatalf("double Enter resent %q", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

// Esc dismisses without sending; re-sync of the same widget does
// not resurrect it.
func TestOptionEscDismiss(t *testing.T) {
	m := testModel(t)
	sent := make(chan string, 1)
	m.sender = captureSender(sent)
	msg := optionSyncMsg(10, "a1", "部署", "先不要")
	m.renderSync([]session.SyncMessage{msg})
	m = pressKey(m, tea.KeyEsc)
	if m.activeOptions != nil {
		t.Fatal("Esc must dismiss prompt")
	}
	msg.ID = "a1-again" // unstable id, same widget
	m.renderSync([]session.SyncMessage{msg})
	if m.activeOptions != nil {
		t.Fatal("dismissed prompt resurrected on re-sync")
	}
	select {
	case s := <-sent:
		t.Fatalf("Esc sent %q", s)
	default:
	}
}

// Answered prompts never activate: selectedText in payload, or a
// later user message in history.
func TestOptionAnsweredNeverActivates(t *testing.T) {
	m := testModel(t)
	msg := optionSyncMsg(10, "a1", "部署", "先不要")
	msg.Widgets[0].Selected = "部署"
	m.renderSync([]session.SyncMessage{msg})
	if m.activeOptions != nil {
		t.Fatal("selected prompt must not activate")
	}
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if !strings.Contains(joined, "已選：部署") {
		t.Fatalf("selected summary missing:\n%s", joined)
	}

	m2 := testModel(t)
	m2.renderSync([]session.SyncMessage{
		optionSyncMsg(10, "b1", "甲", "乙"),
		{Seq: 11, ID: "u1", Role: "user", Text: "我自己打的回覆"},
	})
	if m2.activeOptions != nil {
		t.Fatal("prompt answered by later user message must expire")
	}
}

// Typing is never blocked: with a draft present Enter sends the
// typed text, not the option; that also expires the prompt.
func TestOptionTypingNotBlocked(t *testing.T) {
	m := testModel(t)
	sent := make(chan string, 2)
	m.sender = captureSender(sent)
	m.renderSync([]session.SyncMessage{optionSyncMsg(10, "a1", "部署", "先不要")})
	m = typeText(m, "先等一下")
	m2, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = m2.(tuiModel)
	if !m.enterPending || cmd == nil {
		t.Fatalf("typed enter should defer behind confirm timer: pending=%v cmd=%v", m.enterPending, cmd != nil)
	}
	m2, _ = m.Update(cmd())
	m = m2.(tuiModel)
	if got := waitSent(t, sent); got != "先等一下" {
		t.Fatalf("typed reply sent %q", got)
	}
	if m.activeOptions != nil {
		t.Fatal("typed send must expire prompt")
	}
}

// Mouse click on an option row sends it (App tap parity).
func TestOptionMouseClickSends(t *testing.T) {
	m := testModel(t)
	sent := make(chan string, 2)
	m.sender = captureSender(sent)
	m.renderSync([]session.SyncMessage{optionSyncMsg(10, "a1", "部署", "先不要")})
	m.layout()
	m.refresh()
	start, end := m.optionRowRange()
	if start < 0 || end-start != 3 {
		t.Fatalf("option rows = %d..%d", start, end)
	}
	// Click second option row.
	m2, _ := m.Update(tea.MouseMsg{
		X: 3, Y: start + 1,
		Button: tea.MouseButtonLeft, Action: tea.MouseActionPress,
	})
	m = m2.(tuiModel)
	if got := waitSent(t, sent); got != "先不要" {
		t.Fatalf("click sent %q", got)
	}
	if m.activeOptions != nil {
		t.Fatal("click must consume prompt")
	}
}

// A newer prompt supersedes the older one; only the latest is
// interactive.
func TestOptionLatestWins(t *testing.T) {
	m := testModel(t)
	m.renderSync([]session.SyncMessage{
		optionSyncMsg(10, "a1", "舊甲", "舊乙"),
		optionSyncMsg(12, "a2", "新甲", "新乙"),
	})
	if m.activeOptions == nil || m.activeOptions.widgetID != "widget-a2" {
		t.Fatalf("latest prompt not active: %+v", m.activeOptions)
	}
}

// Token without payload (streaming/final delta) shows the honest
// summary, never a fake button; the prompt arrives via sync echo
// even though dedupe skips re-rendering the reply.
func TestOptionPromptArrivesViaSyncEcho(t *testing.T) {
	m := testModel(t)
	m.busy = true
	m.gen = 1
	m2, _ := m.Update(partialMsg{gen: 1, text: "要部署嗎？\n\n[[hatch_wid"})
	m = m2.(tuiModel)
	if strings.Contains(m.stream, "hatch") || strings.Contains(m.stream, "[[") {
		t.Fatalf("stream leaked partial token: %q", m.stream)
	}
	m2, _ = m.Update(replyMsg{gen: 1, text: "要部署嗎？\n\n[[hatch_widget:widget-a1]]"})
	m = m2.(tuiModel)
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if session.ContainsInternalMarker(joined) {
		t.Fatalf("final reply leaked token:\n%s", joined)
	}
	if m.activeOptions != nil {
		t.Fatal("no payload yet: must not invent a prompt")
	}
	// Sync echo: dedupe skips the duplicate render, but the
	// widget payload still activates the prompt.
	m.renderSync([]session.SyncMessage{optionSyncMsg(10, "a1", "部署", "先不要")})
	if m.activeOptions == nil {
		t.Fatal("prompt did not arrive via sync echo")
	}
	if n := strings.Count(stripANSI(strings.Join(m.lines, "\n")), "要部署嗎"); n != 1 {
		t.Fatalf("reply rendered %d times:\n%s", n, strings.Join(m.lines, "\n"))
	}
}

// Layout stays exact with the pinned option menu at small sizes.
func TestOptionMenuLayout(t *testing.T) {
	for _, sz := range [][2]int{{100, 30}, {60, 20}, {40, 12}} {
		m := layoutModel(t, sz[0], sz[1])
		m.renderSync([]session.SyncMessage{optionSyncMsg(10, "a1", "部署選單鍵盤版，並繼續做其他事", "只部署", "等一起")})
		m.layout()
		m.refresh()
		assertLayout(t, "options", m, sz[0], sz[1])
	}
}
