package tui

import (
	"encoding/base64"
	"image"
	"image/color"
	"strings"
	"testing"

	"muse/internal/session"
)

// Shape captured live 2026-12-20 via probe-history (seq 4991).
func imagePresentationEvent() map[string]any {
	return map[string]any{
		"event_name": "delta.presentation",
		"seq":        float64(4991),
		"payload": map[string]any{
			"kind":         "image",
			"id":           "widget-6a765fb3-e0a3-52a5-aa92-c5cb0427c6b4",
			"message_id":   "01a29317-7d1f-7c57-a83e-d27b7cd3e047",
			"display_text": "Small Magic 圖示",
			"image_path":   "workspace/ts-spaces/small-magic/icon.webp",
			"data": map[string]any{
				"fallback_text": "![Small Magic 圖示](sandbox://workspace/ts-spaces/small-magic/icon.webp)\n",
				"images": []any{map[string]any{
					"byte_len":       float64(6606),
					"label":          "Small Magic 圖示",
					"mime":           "image/webp",
					"missing":        false,
					"path":           "sandbox://workspace/ts-spaces/small-magic/icon.webp",
					"publication_id": "f5af348d-aab2-5d81-ab93-6eb100e617e7",
					"variants": map[string]any{
						"original": "https://vm.example/media/raw/workspace/ts-spaces/small-magic/icon.webp",
					},
				}},
			},
		},
	}
}

func TestParsePresentationImages(t *testing.T) {
	images := session.ParsePresentationImages(imagePresentationEvent())
	if len(images) != 1 {
		t.Fatalf("images = %d, want 1", len(images))
	}
	img := images[0]
	if img.Label != "Small Magic 圖示" || img.MIME != "image/webp" || img.ByteLen != 6606 || img.Missing {
		t.Fatalf("unexpected image: %+v", img)
	}
	if img.URLPath != "/media/raw/workspace/ts-spaces/small-magic/icon.webp" {
		t.Fatalf("URLPath = %q", img.URLPath)
	}
	// Non-image presentation kinds and plain messages yield nothing.
	e := imagePresentationEvent()
	e["payload"].(map[string]any)["kind"] = "card"
	if got := session.ParsePresentationImages(e); got != nil {
		t.Fatalf("card kind parsed as images: %+v", got)
	}
	if got := session.ParsePresentationImages(map[string]any{"event_name": "message.assistant"}); got != nil {
		t.Fatalf("message event parsed as images: %+v", got)
	}
}

func TestSyncMessagesIncludesImagePresentation(t *testing.T) {
	msgs := session.SyncMessages([]map[string]any{imagePresentationEvent()})
	if len(msgs) != 1 || msgs[0].Role != "assistant" || len(msgs[0].Images) != 1 || msgs[0].Text != "" {
		t.Fatalf("msgs = %+v", msgs)
	}
}

func TestRenderHalfBlocks(t *testing.T) {
	// 4x4: top half red, bottom half blue, right column transparent.
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			c := color.NRGBA{R: 255, A: 255}
			if y >= 2 {
				c = color.NRGBA{B: 255, A: 255}
			}
			if x == 3 {
				c = color.NRGBA{}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	lines := renderHalfBlocks(img, 44, 22)
	if len(lines) != 2 { // 4 cols wide, square -> 2 cell rows
		t.Fatalf("lines = %d, want 2: %q", len(lines), lines)
	}
	if !strings.Contains(lines[0], "38;2;255;0;0") || !strings.Contains(lines[0], "▀") {
		t.Fatalf("top row missing red half-block: %q", lines[0])
	}
	if !strings.Contains(lines[1], "38;2;0;0;255") {
		t.Fatalf("bottom row missing blue: %q", lines[1])
	}
	if !strings.HasSuffix(lines[0], "\x1b[0m") {
		t.Fatalf("line missing reset: %q", lines[0])
	}
}

func TestDecodeImageBytesWebP(t *testing.T) {
	// 4x4 lossless (VP8L) red WebP.
	raw, err := base64.StdEncoding.DecodeString("UklGRhwAAABXRUJQVlA4TA8AAAAvA8AAAAcQ/Y/+ByKi/wEA")
	if err != nil {
		t.Fatal(err)
	}
	img, err := decodeImageBytes(raw)
	if err != nil {
		t.Fatalf("decode webp: %v", err)
	}
	if img.Bounds().Dx() != 4 || img.Bounds().Dy() != 4 {
		t.Fatalf("bounds = %v", img.Bounds())
	}
}

func TestPrepareImageLinesWithStubFetch(t *testing.T) {
	raw, _ := base64.StdEncoding.DecodeString("UklGRhwAAABXRUJQVlA4TA8AAAAvA8AAAAcQ/Y/+ByKi/wEA")
	s := &session.GatewaySender{MediaFn: func(path string) ([]byte, error) {
		if path != "/media/raw/workspace/ts-spaces/small-magic/icon.webp" {
			t.Errorf("fetch path = %q", path)
		}
		return raw, nil
	}}
	msgs := session.SyncMessages([]map[string]any{imagePresentationEvent()})
	prepareImageLines(s, msgs)
	if len(msgs[0].ImageLines) < 2 {
		t.Fatalf("ImageLines = %q", msgs[0].ImageLines)
	}
	if !strings.Contains(msgs[0].ImageLines[0], "[圖片]") {
		t.Fatalf("caption missing: %q", msgs[0].ImageLines[0])
	}
	joined := strings.Join(msgs[0].ImageLines, "\n")
	if !strings.Contains(joined, "▀") {
		t.Fatalf("half-blocks missing: %q", joined)
	}
}
