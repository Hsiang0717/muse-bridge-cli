package tui

import (
	"strings"
	"testing"

	"muse/internal/mcp"
)

func TestTUIUpdateBannerLayout(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {40, 15}, {200, 50}} {
		w, h := sz[0], sz[1]
		m := layoutModel(t, w, h)
		m.updateBanner = mcp.UpdateBannerText("aaa111", "bbb222")
		m.layout()
		m.refresh()
		assertLayout(t, "update-banner", m, w, h)
		if m.bodyTop() != 3 {
			t.Fatalf("bodyTop with banner = %d, want 3", m.bodyTop())
		}
		lines := strings.Split(m.View().Content, "\n")
		if !strings.Contains(stripANSI(lines[2]), "bbb222") {
			t.Fatalf("[%dx%d] banner row = %q", w, h, stripANSI(lines[2]))
		}
	}
}
