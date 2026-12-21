package session

import (
	"strings"
	"testing"
)

func presentationEvent(kind, title, fallback, msgID string) map[string]any {
	return map[string]any{
		"event_name": "delta.presentation",
		"seq":        float64(7),
		"payload": map[string]any{
			"kind":          kind,
			"display_text":  title,
			"fallback_text": fallback,
			"message_id":    msgID,
			"id":            "widget-x",
		},
	}
}

func TestPresentationFallbackLines(t *testing.T) {
	// Shape verified live 2026-12-20 (probe-history, main).
	file := presentationEvent("file", "AGENTS.md",
		"[AGENTS.md](sandbox://workspace/proactivity/agents-md-draft/AGENTS.md)\n", "m1")
	lines := PresentationFallbackLines(file)
	if len(lines) != 2 || lines[0] != "[檔案] AGENTS.md" ||
		!strings.Contains(lines[1], "sandbox://workspace/proactivity/agents-md-draft/AGENTS.md") {
		t.Fatalf("file lines = %q", lines)
	}

	task := presentationEvent("browser_task", "Task completed", "Task completed", "browser-task:browser-task:x")
	if lines := PresentationFallbackLines(task); len(lines) != 1 || lines[0] != "[瀏覽器任務] Task completed" {
		t.Fatalf("browser_task lines = %q", lines)
	}

	// Detail shape verified live 2026-12-21 (probe-history, main).
	detail := presentationEvent("browser_task", "盯台積電", "盯台積電", "browser-task:browser-task:y")
	detail["payload"].(map[string]any)["data"] = map[string]any{
		"activity_title": "盯台積電", "display_state": "completed",
		"display_status": "已完成", "status": "Completed",
		"step_count": float64(12),
		"current_site": map[string]any{
			"domain": "github.com", "page_title": "examples/MUSE.md",
			"url": "https://github.com/example",
		},
		"latest_tab": map[string]any{"title": "t", "url": "https://github.com/example"},
		"latest_screenshot": map[string]any{
			"bytes": float64(2048), "width": float64(1280), "height": float64(720),
		},
	}
	lines = PresentationFallbackLines(detail)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"[瀏覽器任務] 盯台積電", "已完成 · 12 步", "github.com — examples/MUSE.md", "https://github.com/example", "截圖 1280x720, 2.0KB"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("browser_task detail missing %q: %q", want, joined)
		}
	}

	tomb := presentationEvent("browser_task", "Task completed", "Task completed", "browser-task-tombstone:browser-task:x")
	if lines := PresentationFallbackLines(tomb); lines != nil {
		t.Fatalf("tombstone lines = %q, want nil", lines)
	}

	img := presentationEvent("image", "圖", "![圖](sandbox://workspace/a.webp)\n", "m2")
	if lines := PresentationFallbackLines(img); lines != nil {
		t.Fatalf("image lines = %q, want nil (handled by tui_image.go)", lines)
	}

	unknown := presentationEvent("shopping_card", "鞋子", "鞋子 NT$1,000\nhttps://example.com/x", "m3")
	lines = PresentationFallbackLines(unknown)
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "[卡片:shopping_card] 鞋子") {
		t.Fatalf("unknown kind lines = %q", lines)
	}
}

func TestSyncMessagesIncludesPresentationFallback(t *testing.T) {
	msgs := SyncMessages([]map[string]any{
		presentationEvent("file", "probe.html",
			"[probe.html](sandbox://workspace/proactivity/browser-worker-probe/probe.html)\n", "m9"),
		presentationEvent("browser_task", "Task completed", "Task completed",
			"browser-task-tombstone:browser-task:x"),
	})
	if len(msgs) != 1 || len(msgs[0].PresentationLines) != 2 {
		t.Fatalf("msgs = %+v", msgs)
	}
}
