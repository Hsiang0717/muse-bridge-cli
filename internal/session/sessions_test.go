package session

import (
	"strings"
	"testing"

	"muse/internal/config"
)

func TestParseSessionsMainNormalized(t *testing.T) {
	d := map[string]any{"sessions": []any{
		map[string]any{"session_id": "main-uuid", "title": "Main chat", "is_thread": false, "updated_at_ms": float64(100)},
		map[string]any{"session_id": "abc-123", "title": "muse: proj", "is_thread": true, "updated_at_ms": float64(300)},
		map[string]any{"session_id": "def-456", "title": "old", "is_thread": true, "archived": true, "updated_at_ms": float64(200)},
	}}
	list := ParseSessions(d)
	if len(list) != 3 || list[0].ID != "" {
		t.Fatalf("main must be first with empty id: %+v", list)
	}
	if list[1].ID != "abc-123" {
		t.Fatalf("threads sorted by updated desc: %+v", list)
	}
}

func TestFindSession(t *testing.T) {
	list := []Session{
		{ID: "", Title: "main"},
		{ID: "abc-123", Title: "muse: proj", IsThread: true},
		{ID: "def-456", Title: "herdr: proj", IsThread: true},
	}
	if s, ok := FindSession(list, "main"); !ok || s.ID != "" {
		t.Fatalf("main: %+v %v", s, ok)
	}
	if s, ok := FindSession(list, "MUSE: PROJ"); !ok || s.ID != "abc-123" {
		t.Fatalf("exact title ci: %+v %v", s, ok)
	}
	if s, ok := FindSession(list, "herdr"); !ok || s.ID != "def-456" {
		t.Fatalf("substring: %+v %v", s, ok)
	}
	if s, ok := FindSession(list, "abc"); !ok || s.ID != "abc-123" {
		t.Fatalf("id prefix: %+v %v", s, ok)
	}
	if _, ok := FindSession(list, "proj"); ok {
		t.Fatal("ambiguous substring must not match")
	}
	if _, ok := FindSession(list, "nope"); ok {
		t.Fatal("unknown must not match")
	}
}

func histEvent(seq int64, name, text, status string) map[string]any {
	return map[string]any{
		"seq": float64(seq), "event_name": name,
		"payload": map[string]any{
			"message_id":   "m" + string(rune('0'+seq)),
			"display_text": text, "status": status,
		},
	}
}

func TestSyncMessagesAndDedupe(t *testing.T) {
	events := []map[string]any{
		histEvent(2, "message.assistant", "回覆", "complete"),
		histEvent(1, "message.user", "問題", ""),
		histEvent(3, "message.assistant", "寫一半", ""), // in progress: skipped
		histEvent(4, "delta.presentation", "x", ""), // card: fallback line, never dropped
	}
	msgs := SyncMessages(events)
	if len(msgs) != 3 || msgs[0].Role != "user" || msgs[1].Role != "assistant" ||
		len(msgs[2].PresentationLines) != 1 {
		t.Fatalf("sync extract: %+v", msgs)
	}
	seen := map[string]bool{}
	if got := DedupeSync(msgs, seen); len(got) != 3 {
		t.Fatalf("first dedupe: %d", len(got))
	}
	if got := DedupeSync(msgs, seen); len(got) != 0 {
		t.Fatalf("second dedupe must be empty: %d", len(got))
	}
	// A message from another surface arrives later.
	msgs2 := SyncMessages(append(events, histEvent(5, "message.user", "web 來的", "")))
	got := DedupeSync(msgs2, seen)
	if len(got) != 1 || got[0].Text != "web 來的" {
		t.Fatalf("incremental sync: %+v", got)
	}
}

func TestSyncSourceLabel(t *testing.T) {
	e := histEvent(1, "message.user", "hi", "")
	e["payload"].(map[string]any)["metadata"] = map[string]any{"source": "web"}
	msgs := SyncMessages([]map[string]any{e})
	if len(msgs) != 1 || msgs[0].Source != "web" {
		t.Fatalf("source: %+v", msgs)
	}
	// Live gateway shape: metadata.client_app_id="hatch-web" even when source="runtime".
	w := histEvent(3, "message.user", "from web", "")
	w["source"] = "runtime"
	w["payload"].(map[string]any)["metadata"] = map[string]any{"client_app_id": "hatch-web"}
	msgs = SyncMessages([]map[string]any{w})
	if len(msgs) != 1 || msgs[0].Source != "hatch-web" {
		t.Fatalf("client_app_id source: %+v", msgs)
	}
	// Proactive push: self-referential reply_to.
	p := histEvent(2, "message.assistant", "背景通知", "")
	p["reply_to_message_id"] = "m2"
	msgs = SyncMessages([]map[string]any{p})
	if len(msgs) != 1 || msgs[0].Source != "背景" {
		t.Fatalf("proactive: %+v", msgs)
	}
}

func TestProjectSessionPersistence(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	config.SetProjectSession(dir, config.SessionBinding{ID: "sid-1", Title: "muse: x", IsThread: true})
	id, title, ok := config.ProjectSession(dir)
	if !ok || id != "sid-1" || title != "muse: x" {
		t.Fatalf("project session: %q %q %v", id, title, ok)
	}
	config.SetHerdrSession(config.SessionBinding{ID: "sid-2", Title: "herdr: x", IsThread: true})
	if id, _, ok := config.HerdrSession(); !ok || id != "sid-2" {
		t.Fatalf("herdr session: %q %v", id, ok)
	}
	if !strings.HasPrefix(config.DefaultProjectSessionTitle("/a/b/proj"), "muse: proj") {
		t.Fatal("default title")
	}
}
