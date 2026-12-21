package session

import (
	"strings"
	"testing"
)

// Shape verified live 2026-12-21 (probe-history, main):
// payload.metadata.attachments[] = {bytes_len, caption, filename,
// height, kind, mime_type, path, sha256, transcription, width}.
func userEventWithAttachments(text string, atts []any) map[string]any {
	return map[string]any{
		"event_name": "message.user",
		"seq":        float64(11),
		"payload": map[string]any{
			"message_id":   "u1",
			"display_text": text,
			"content":      text,
			"metadata":     map[string]any{"attachments": atts},
		},
	}
}

func TestParseHistoryAttachments(t *testing.T) {
	e := userEventWithAttachments("看這張", []any{
		map[string]any{
			"bytes_len": float64(2048), "caption": "截圖說明",
			"filename": "shot.png", "height": float64(600),
			"kind": "image", "mime_type": "image/png",
			"path": "sandbox://workspace/shot.png", "sha256": "abc",
			"transcription": "", "width": float64(800),
		},
		map[string]any{
			"bytes_len": float64(512), "filename": "voice.m4a",
			"kind": "audio", "mime_type": "audio/mp4",
			"transcription": "明天早上八點半看盤前簡報",
		},
	})
	atts := ParseHistoryAttachments(e)
	if len(atts) != 2 || atts[0].Filename != "shot.png" || atts[0].Bytes != 2048 ||
		atts[0].Width != 800 || atts[1].Transcription == "" {
		t.Fatalf("attachments = %+v", atts)
	}
	lines := AttachmentLines(atts)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"[附件] shot.png (image/png, 2.0KB, 800x600)", "截圖說明", "[附件] voice.m4a", "逐字稿：明天早上八點半看盤前簡報"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("attachment lines missing %q: %q", want, joined)
		}
	}
}

func TestSyncMessagesKeepsAttachmentOnlyMessage(t *testing.T) {
	msgs := SyncMessages([]map[string]any{
		userEventWithAttachments("", []any{
			map[string]any{"filename": "a.pdf", "mime_type": "application/pdf", "bytes_len": float64(1024)},
		}),
		userEventWithAttachments("", nil),
	})
	if len(msgs) != 1 || len(msgs[0].Attachments) != 1 {
		t.Fatalf("msgs = %+v", msgs)
	}
}
