package session

import (
	"strings"
	"testing"
)

// Every internal marker, in every shape it has leaked before,
// must come out of the central pipeline as readable summary text.
func TestSanitizeDisplayMarkers(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string // substring that must survive
	}{
		{"widget token", "部署嗎？\n\n[[hatch_widget:widget-abc]]", "部署嗎？"},
		{"widget token inline", "看 [[hatch_widget:widget-abc]] 這裡", UnmatchedWidgetSummary},
		{"widget malformed tail", "部署嗎？\n[[hatch_widget:widget-abc", "部署嗎？"},
		{"widget multiple", "[[hatch_widget:a]] 和 [[hatch_widget:b]]", UnmatchedWidgetSummary},
		{"choices shown", "選一個\n[Choices shown with this message: \"甲\", \"乙\".]", "[選項：甲 / 乙]"},
		{"choices malformed", "[Choices shown with this message: ]", "[選項]"},
		{"muse markers", "<<<MUSE-RECEIVED #3>>>\nhello\n<<<MUSE-REPLY-BEGIN>>>\nworld\n<<<MUSE-REPLY-END>>>\n<<<MUSE-READY>>>", "hello"},
		{"approval event line", "[MUSE-APPROVAL-EVENT] id=apr-1 state=approved_once decision=approve_once tool=muse.exec\n後續", "後續"},
		{"approval event inline", "前 [MUSE-APPROVAL-EVENT] id=apr-1 state=denied", "前 " + InternalMarkerSummary},
		{"project prefix", "[project: C:\\proj]\n問題", "問題"},
		{"via hc prefix", "[via hc]\n問題", "問題"},
		{"hc wrapper", "<hc from=\"t87\">部署驗證回報</hc>", "部署驗證回報"},
		{"hc target line", "[hc-target] foreground=agy state=done\n結果", "結果"},
		{"agents block", "以下是本機的常駐指令，請遵守。\n<agents-md path=\"x\">\nsecret rule\n</agents-md>\n問題", "問題"},
	}
	for _, c := range cases {
		got := SanitizeDisplayText(c.in)
		if ContainsInternalMarker(got) {
			t.Errorf("%s: marker leaked: %q", c.name, got)
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want substring %q", c.name, got, c.want)
		}
		if strings.Contains(got, "secret rule") {
			t.Errorf("%s: agents block content leaked: %q", c.name, got)
		}
		// Idempotent: cleaning cleaned text changes nothing.
		if again := SanitizeDisplayText(got); again != got {
			t.Errorf("%s: not idempotent: %q -> %q", c.name, got, again)
		}
	}
}

// A token with payload data becomes its real summary; a card
// widget summarizes by fallback text.
func TestSanitizeWithWidgetPayload(t *testing.T) {
	widgets := []DisplayWidget{
		{ID: "widget-1", Kind: "option", Options: []string{"部署", "先不要"}},
		{ID: "widget-2", Kind: "card", Fallback: "卡片標題\n細節"},
	}
	got, _ := SanitizeDisplay("要部署嗎？\n[[hatch_widget:widget-1]]", widgets)
	if got != "要部署嗎？" {
		t.Fatalf("option token should leave text for summary/menu, got %q", got)
	}
	if s := WidgetSummary(widgets[0]); s != "[選項：部署 / 先不要]" {
		t.Fatalf("option summary = %q", s)
	}
	widgets[0].Selected = "部署"
	if s := WidgetSummary(widgets[0]); !strings.Contains(s, "已選：部署") {
		t.Fatalf("selected summary = %q", s)
	}
	got, _ = SanitizeDisplay("看卡片 [[hatch_widget:widget-2]]", widgets)
	if !strings.Contains(got, "[卡片：卡片標題") || ContainsInternalMarker(got) {
		t.Fatalf("card summary = %q", got)
	}
}

// Streaming partials must never flash half a marker, whatever
// chunk boundary the token arrives across.
func TestSanitizeStreamingPartialMarkers(t *testing.T) {
	full := "部署嗎？\n\n[[hatch_widget:widget-abc]]\n好"
	for i := 0; i <= len(full); i++ {
		got := SanitizeStreamingText(full[:i])
		if ContainsInternalMarker(got) || strings.Contains(got, "hatch_widget") ||
			strings.Contains(got, "[[") {
			t.Fatalf("prefix %d leaked: %q", i, got)
		}
	}
	for _, partial := range []string{
		"回覆 [[", "回覆 [[hatch_wid", "回覆 [Choices shown with this mes",
		"回覆 <<<MUSE-REC", "回覆 [MUSE-APPROVAL-EV", "回覆 <agents-md", "回覆 [proj", "回覆 [via",
		"以下是本機的常",
	} {
		got := SanitizeStreamingText(partial)
		if ContainsInternalMarker(got) || strings.Contains(got, "[[") ||
			strings.Contains(got, "<<<") || strings.Contains(got, "<agents") {
			t.Fatalf("partial %q leaked: %q", partial, got)
		}
	}
	// Normal text ending in brackets is not eaten whole.
	if got := SanitizeStreamingText("陣列是 [1, 2]"); got != "陣列是 [1, 2]" {
		t.Fatalf("normal brackets mangled: %q", got)
	}
}

// Payload parsing matches the verified live gateway shape.
func TestParseEventWidgets(t *testing.T) {
	e := map[string]any{"payload": map[string]any{
		"widgets": []any{map[string]any{
			"kind": "option", "widget_id": "widget-x",
			"data":          map[string]any{"options": []any{"甲", "乙"}, "button_style": "dotted_lines"},
			"fallback_text": "- 甲\n- 乙",
			"state":         map[string]any{"version": float64(1), "data": map[string]any{"selectedText": "乙"}},
		}},
	}}
	ws := ParseEventWidgets(e)
	if len(ws) != 1 || ws[0].ID != "widget-x" || len(ws[0].Options) != 2 || ws[0].Selected != "乙" {
		t.Fatalf("widgets = %+v", ws)
	}
	if OptionWidget(ws) == nil {
		t.Fatal("option widget not recognized")
	}
	if OptionWidget([]DisplayWidget{{Kind: "card"}}) != nil {
		t.Fatal("card must not become an option prompt")
	}
}
