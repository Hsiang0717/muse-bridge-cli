package protocol

import (
	"strings"
	"testing"
)

func TestProbeShapeLinesRedactsAndTruncates(t *testing.T) {
	event := map[string]any{
		"event_name": "message.assistant",
		"seq":        float64(4991),
		"payload": map[string]any{
			"status":    "complete",
			"api_token": "should-not-appear",
			"media": []any{
				map[string]any{
					"kind": "image",
					"path": "workspace/ts-spaces/small-magic/icon.webp",
					"url":  "https://example.com/icon.webp?sig=should-not-appear",
				},
			},
		},
	}
	out := strings.Join(ProbeShapeLines("", event, 0), "\n")
	for _, want := range []string{
		"event_name: string(len=17)",
		"payload: object(3 keys)",
		"media: array(len=1)",
		"path: string",
		"icon.webp",
		"api_token: string(len=17) <redacted>",
		"https://example.com/icon.webp?<redacted>",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("shape missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "should-not-appear") {
		t.Fatalf("shape leaked a redacted value:\n%s", out)
	}
}

func TestProbeStringPreviewTruncatesLongText(t *testing.T) {
	got := ProbeStringPreview("display_text", strings.Repeat("字", 300))
	if !strings.HasSuffix(got, "…\"") || len([]rune(got)) > 165 {
		t.Fatalf("preview not truncated: %d runes", len([]rune(got)))
	}
}
