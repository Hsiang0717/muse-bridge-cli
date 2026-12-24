package tui

// Layout regression tests: render the TUI at several terminal
// sizes with long CJK paths/content and assert every rendered
// line fits the terminal width and the total height equals the
// terminal height. Guards against 跑版 (overflow wrapping) from
// header/menu/overlay/markdown/multiline additions.

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"

	"muse/internal/config"
	"muse/internal/protocol"
	"muse/internal/session"
)

func layoutModel(t *testing.T, w, h int) tuiModel {
	t.Helper()
	long := "/very/long/path/to/專案資料夾/with/a/really/long/name/這是一個很長的專案路徑用來測試版面溢出問題/subdir"
	withTempConfig(t, long)
	m := initialTUIModel(nil)
	m.sess = session.Session{ID: "abc123", Title: "muse: 這是一個非常長的 session 名稱用來測試溢出 Herdr 專案"}
	m.sessReady = true
	m.hc = session.HCStatus{Checked: true, Available: true, Found: true, Name: "muse", Address: "t8m", State: "live"}
	m.lines = welcomeLines(m.sess, true, m.hc)
	m2, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m2.(tuiModel)
}

func assertLayout(t *testing.T, label string, m tuiModel, w, h int) {
	t.Helper()
	lines := strings.Split(m.View().Content, "\n")
	if len(lines) != h {
		t.Errorf("[%s %dx%d] height %d, want %d", label, w, h, len(lines), h)
	}
	for i, l := range lines {
		if lw := lipgloss.Width(l); lw > w {
			t.Errorf("[%s %dx%d] line %d width %d > %d: %q",
				label, w, h, i, lw, w, stripANSI(l))
		}
	}
}

func TestTUILayoutFitsTerminal(t *testing.T) {
	sizes := [][2]int{{80, 24}, {100, 30}, {120, 40}, {200, 50}, {60, 20}, {40, 15}, {30, 10}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]

		m := layoutModel(t, w, h)
		assertLayout(t, "welcome", m, w, h)

		m.lines = append(m.lines,
			userStyle.Render("You"),
			strings.Repeat("這是一段很長的中文內容用來測試換行與寬度計算是否正確。", 6),
			museStyle.Render("Muse"),
			m.renderMarkdown("## 標題\n\n"+
				strings.Repeat("這是 Markdown 回覆內容，應該依 viewport 寬度換行而不是固定八十欄。", 4)+
				"\n\n```go\nfunc veryLongFunctionName(argumentOne string, argumentTwo int) (string, error) { return fmt.Sprintf(\"%s-%d\", argumentOne, argumentTwo), nil }\n```"),
			toolStyle.Render("  ⚙ muse.exec  go test ./...  → ok 這是工具行帶中文說明很長很長很長很長"),
			"",
		)
		m.refresh()
		assertLayout(t, "content", m, w, h)
		// Wrapped content lines must fit the viewport (selection
		// coordinates depend on it).
		for i, l := range m.contentLines {
			if lw := lipgloss.Width(l); lw > m.view.Width() {
				t.Errorf("[content %dx%d] contentLine %d width %d > viewport %d",
					w, h, i, lw, m.view.Width())
			}
		}

		assertLayout(t, "slash-menu", typeText(m, "/"), w, h)

		m3 := layoutModel(t, w, h)
		m3.files = []projectFile{
			{Path: "src/very/long/path/這是一個很長的檔案名稱用來測試選單溢出問題的檔案.go"},
			{Path: "docs/another/really/long/file/name/for/testing/menu/overflow/behavior.md"},
			{Path: "README.md"},
		}
		m3.filesRoot = config.CurrentProject()
		assertLayout(t, "file-menu", typeText(m3, "@"), w, h)

		m4 := layoutModel(t, w, h)
		m4.showShortcuts = true
		m4.layout()
		m4.refresh()
		assertLayout(t, "shortcuts", m4, w, h)
		// Overlay scrolls to the end instead of cutting lines off.
		for i := 0; i < len(shortcutLines()); i++ {
			mm, _ := m4.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			m4 = mm.(tuiModel)
		}
		assertLayout(t, "shortcuts-scrolled", m4, w, h)
		if h >= 15 && !strings.Contains(m4.View().Content, "關閉") {
			t.Errorf("[shortcuts %dx%d] close hint unreachable:\n%s", w, h, m4.View().Content)
		}

		m5 := layoutModel(t, w, h)
		var dlines []string
		for i := 0; i < 10; i++ {
			dlines = append(dlines, fmt.Sprintf("第 %d 行草稿內容很長很長很長很長很長很長很長很長", i))
		}
		dlines = append(dlines, strings.Repeat("輸入中的長文字", 10))
		m5.composer.SetValue(strings.Join(dlines, "\n"))
		m5.layout()
		m5.refresh()
		assertLayout(t, "multiline", m5, w, h)
		if !strings.Contains(m5.View().Content, "▲ +") {
			t.Errorf("[multiline %dx%d] draft lines not shown:\n%s", w, h, m5.View().Content)
		}

		m6 := layoutModel(t, w, h)
		m6.busy = true
		m6.queue = []string{"排隊訊息一", "排隊訊息二"}
		m6.newBelow = true
		m6.notice = "已複製 123 字元"
		m6.noticeTicks = 6
		m6.stream = strings.Repeat("串流中的回覆文字", 20)
		m6.tools = []string{"muse.read 某個很長的檔案路徑/這裡/那裡/檔案名稱.go"}
		m6.refresh()
		assertLayout(t, "busy", m6, w, h)

		m7 := layoutModel(t, w, h)
		m7.pending = []protocol.Approval{{
			ID:     "1",
			Title:  "允許執行這個很長很長的操作嗎？這是核准請求標題帶很多中文說明文字",
			Detail: strings.Repeat("細節說明文字", 30),
			Options: []protocol.ApprovalOption{
				{Label: "允許這一次"},
				{Label: "允許並記住這個選擇之後都自動允許"},
				{Label: "拒絕"},
				{Label: "拒絕並且之後都不要再問我這種問題了"},
			},
		}}
		m7.pickerOpen = true
		m7.pickerDetail = true
		m7.layout()
		m7.refresh()
		assertLayout(t, "approval", m7, w, h)

		m8 := layoutModel(t, w, h)
		m8.histSearch = true
		m8.histQuery = "很長的搜尋關鍵字"
		m8.history = []string{strings.Repeat("歷史訊息內容", 15)}
		m8.histMatch = 0
		assertLayout(t, "histsearch", m8, w, h)
	}

	// Resize sequence re-renders cleanly at every step.
	m9 := layoutModel(t, 200, 50)
	m9.lines = append(m9.lines, strings.Repeat("內容", 100))
	for _, sz := range sizes {
		mm, _ := m9.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		m9 = mm.(tuiModel)
		assertLayout(t, "resize", m9, sz[0], sz[1])
	}
}

func TestTruncateAndShorten(t *testing.T) {
	if got := truncateLine("這是一個很長的中文句子用來測試", 10); lipgloss.Width(got) > 10 ||
		!strings.HasSuffix(got, "…") {
		t.Errorf("truncateLine = %q width %d", got, lipgloss.Width(got))
	}
	p := `C:\Users\Administrator\Desktop\some\very\long\project\path\muse-agent`
	got := shortenPath(p, 30)
	if lipgloss.Width(got) > 30 || !strings.Contains(got, "…") ||
		!strings.HasSuffix(got, "muse-agent") {
		t.Errorf("shortenPath = %q", got)
	}
	for _, l := range wrapLine(strings.Repeat("中文", 30), 20) {
		if lipgloss.Width(l) > 20 {
			t.Errorf("wrapLine overflow: %q", l)
		}
	}
}

func TestRenderMarkdownCachesRendererByStyleAndWidth(t *testing.T) {
	origStyle := glamourStyle
	glamourCacheMu.Lock()
	glamourCache = map[glamourCacheKey]*glamour.TermRenderer{}
	glamourCacheMu.Unlock()
	t.Cleanup(func() {
		glamourStyle = origStyle
	})

	m := testModel(t)
	m.view.SetWidth(60)
	_ = m.renderMarkdown("# hello")
	k1 := glamourCacheKey{style: glamourStyle, width: 58}
	glamourCacheMu.Lock()
	r1 := glamourCache[k1]
	glamourCacheMu.Unlock()
	if r1 == nil {
		t.Fatalf("expected cached renderer for %+v", k1)
	}

	_ = m.renderMarkdown("## world")
	glamourCacheMu.Lock()
	r2 := glamourCache[k1]
	glamourCacheMu.Unlock()
	if r2 != r1 {
		t.Fatal("expected renderMarkdown to reuse cached renderer for same style and width")
	}

	m.view.SetWidth(40)
	_ = m.renderMarkdown("# narrower")
	k2 := glamourCacheKey{style: glamourStyle, width: 38}
	glamourCacheMu.Lock()
	r3 := glamourCache[k2]
	glamourCacheMu.Unlock()
	if r3 == nil || r3 == r1 {
		t.Fatalf("expected distinct cached renderer for width change %+v", k2)
	}

	glamourStyle = "light"
	if origStyle == "light" {
		glamourStyle = "dark"
	}
	_ = m.renderMarkdown("# themed")
	k3 := glamourCacheKey{style: glamourStyle, width: 38}
	glamourCacheMu.Lock()
	r4 := glamourCache[k3]
	glamourCacheMu.Unlock()
	if r4 == nil || r4 == r3 {
		t.Fatalf("expected distinct cached renderer for style change %+v", k3)
	}
}
