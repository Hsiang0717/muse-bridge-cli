package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestAllThemesApplyAndRenderCleanly(t *testing.T) {
	t.Cleanup(func() { applyTheme("dark") })

	if applyTheme("nonexistent-theme") {
		t.Fatal("applyTheme accepted unknown theme")
	}

	for _, name := range tuiThemeOrder {
		if !applyTheme(name) {
			t.Fatalf("applyTheme(%q) failed", name)
		}
		if currentThemeName != name {
			t.Fatalf("currentThemeName = %q, want %q", currentThemeName, name)
		}
		for _, sz := range [][2]int{{30, 10}, {60, 20}, {80, 24}, {120, 40}} {
			m := layoutModel(t, sz[0], sz[1])
			assertLayout(t, "theme-"+name, m, sz[0], sz[1])
		}
	}
}

func TestThemeSubmenuListsAllThemes(t *testing.T) {
	t.Cleanup(func() { applyTheme("dark") })
	applyTheme("catppuccin")

	st := detectArgMenu("/settings theme ", 16, nil, nil, menuContext{})
	if !st.Open {
		t.Fatal("/settings theme submenu did not open")
	}
	if len(st.Items) != len(tuiThemeOrder) {
		t.Fatalf("got %d themes, want %d", len(st.Items), len(tuiThemeOrder))
	}
	foundCurrent := false
	for i, it := range st.Items {
		if it.Label == "catppuccin" && strings.Contains(it.Desc, "（目前）") && st.Idx == i {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		t.Fatalf("current theme catppuccin not preselected/marked: idx=%d items=%+v", st.Idx, st.Items)
	}
}

func TestThemePrimitivesRespectWidth(t *testing.T) {
	widths := []int{20, 30, 45, 80, 120}
	for _, w := range widths {
		for _, mode := range []string{"idle", "busy", "shell", "approval"} {
			div := renderComposerDivider(w, mode)
			if lw := lipgloss.Width(div); lw > w {
				t.Errorf("divider(%d, %s) width %d > %d", w, mode, lw, w)
			}
		}
		for _, sel := range []bool{false, true} {
			row := renderAlignedMenuRow("/project", "切換目前專案路徑與工作區設定", 14, sel, sel, w)
			if lw := lipgloss.Width(row); lw > w {
				t.Errorf("menuRow(w=%d, sel=%v) width %d > %d: %q", w, sel, lw, w, stripANSI(row))
			}
			opt := renderOptionRow(0, "允許執行這個非常長非常長的選項文字內容", sel, w)
			if lw := lipgloss.Width(opt); lw > w {
				t.Errorf("optionRow(w=%d, sel=%v) width %d > %d: %q", w, sel, lw, w, stripANSI(opt))
			}
		}
		left := "  " + renderStatusDot(true) + " " + statusStyle.Render("就緒 · t87:working")
		right := renderKeyHint("?", "快捷鍵") + " · " + renderKeyHint("/", "指令")
		foot := renderFooterBar(left, right, w)
		if lw := lipgloss.Width(foot); lw > w {
			t.Errorf("footer(w=%d) width %d > %d: %q", w, lw, w, stripANSI(foot))
		}
	}
}
