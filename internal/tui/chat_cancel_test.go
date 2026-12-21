package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"muse/internal/session"
)

func TestChatCancelRouteAndSender(t *testing.T) {
	var gotID string
	s := &session.GatewaySender{
		CancelFn: func(sessionID string) (bool, error) {
			gotID = sessionID
			return true, nil
		},
	}
	cancelled, err := s.CancelChat("sess-abc")
	if err != nil || !cancelled || gotID != "sess-abc" {
		t.Fatalf("CancelChat(sess-abc): cancelled=%v err=%v gotID=%q", cancelled, err, gotID)
	}
	cancelled, err = s.CancelChat("")
	if err != nil || !cancelled || gotID != "" {
		t.Fatalf("CancelChat(main): cancelled=%v err=%v gotID=%q", cancelled, err, gotID)
	}
}

func TestTUIComposerEscTriggersCloudCancelAndNotices(t *testing.T) {
	var calledWith string
	sender := &session.GatewaySender{
		CancelFn: func(sessionID string) (bool, error) {
			calledWith = sessionID
			return true, nil
		},
	}
	m := initialTUIModel(sender)
	m.sess = session.Session{ID: "sess-side-1", Title: "muse: demo"}
	m.sessReady = true
	m.busy = true
	m.gen = 3
	m.remoteActivity = "雲端思考中"

	next, cmd := m.update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(tuiModel)
	if m.busy || m.cancelledGen != 3 || m.remoteActivity != "" {
		t.Fatalf("Esc did not reset active state: busy=%v cancelled=%d remote=%q", m.busy, m.cancelledGen, m.remoteActivity)
	}
	if cmd == nil {
		t.Fatal("Esc while busy must return cancelChatCmd")
	}
	msg := cmd()
	if calledWith != "sess-side-1" {
		t.Fatalf("cancelChatCmd called with %q, want sess-side-1", calledWith)
	}

	next, _ = m.update(msg)
	m = next.(tuiModel)
	if !strings.Contains(m.notice, "已中斷雲端生成") {
		t.Fatalf("expected cancelled notice, got %q", m.notice)
	}

	next, _ = m.update(cancelReplyMsg{cancelled: false})
	m = next.(tuiModel)
	if !strings.Contains(m.notice, "無進行中回合") {
		t.Fatalf("expected no-active-turn notice, got %q", m.notice)
	}

	next, _ = m.update(cancelReplyMsg{err: errors.New("boom")})
	m = next.(tuiModel)
	if !strings.Contains(m.notice, "失敗") {
		t.Fatalf("expected error notice, got %q", m.notice)
	}
}
