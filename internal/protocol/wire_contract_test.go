package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func loadHistoryFixture(t *testing.T) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/history_messages.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var events []map[string]any
	if err := json.Unmarshal(raw, &events); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	return events
}

func TestHistoryMessagesContractFixture(t *testing.T) {
	events := loadHistoryFixture(t)
	if len(events) != 11 {
		t.Fatalf("fixture events = %d, want 11", len(events))
	}

	records := DecodeHistoryEvents(events)
	if len(records) != 11 {
		t.Fatalf("decoded records = %d, want 11", len(records))
	}

	// Verify ascending seq order and exact typed decoding for each fixture case.
	byID := map[string]HistoryRecord{}
	for i, r := range records {
		if i > 0 && r.Seq < records[i-1].Seq {
			t.Fatalf("records not sorted by seq at index %d: %d < %d", i, r.Seq, records[i-1].Seq)
		}
		byID[r.ID] = r
	}

	// 1. hatch-web client_app_id beats source:"runtime".
	web := byID["u-web-1"]
	if web.Kind != HistoryKindUser || web.Source != "hatch-web" || web.Text != "hello from web" {
		t.Fatalf("web record = %+v", web)
	}

	// 2. Numeric Android client_app_id preserved verbatim for UI badge mapping.
	android := byID["u-android-1"]
	if android.Kind != HistoryKindUser || android.Source != "4331325740476680" {
		t.Fatalf("android record = %+v", android)
	}

	// 3. Fallback to source:"runtime" when no client_app_id exists.
	rt := byID["u-runtime-1"]
	if rt.Kind != HistoryKindUser || rt.Source != "runtime" {
		t.Fatalf("runtime record = %+v", rt)
	}

	// 4. Proactive assistant push (self-referential reply_to_message_id).
	proactive := byID["a-proactive-1"]
	if proactive.Kind != HistoryKindAssistant || proactive.Source != ProactiveSourceHint || proactive.Status != "" {
		t.Fatalf("proactive record = %+v", proactive)
	}
	if !IsProactiveAssistantEvent(events[3]) {
		t.Fatalf("expected events[3] to be proactive")
	}
	if IsReplyEvent(events[3], 1000) {
		t.Fatalf("proactive push must not pass IsReplyEvent")
	}

	// 5. Reply with payload.widgets (option + card) and hatch_widget marker.
	reply := byID["a-reply-1"]
	if reply.Kind != HistoryKindAssistant || reply.Status != "completed" || len(reply.Widgets) != 2 {
		t.Fatalf("reply record = %+v", reply)
	}
	if !IsReplyEvent(events[4], 1000) {
		t.Fatalf("expected events[4] to pass IsReplyEvent")
	}
	if !ContainsUpstreamMarker(reply.Text) {
		t.Fatalf("expected hatch_widget marker in fixture text: %q", reply.Text)
	}
	if got := WidgetTokenRe.FindString(reply.Text); ParseWidgetTokenID(got) != "widget-opt-1" {
		t.Fatalf("widget token id = %q (match %q)", ParseWidgetTokenID(got), got)
	}
	opt := reply.Widgets[0]
	if opt.ID != "widget-opt-1" || opt.Kind != "option" || !reflect.DeepEqual(opt.Options, []string{"部署", "先不要"}) || opt.Selected != "部署" {
		t.Fatalf("option widget = %+v", opt)
	}
	card := reply.Widgets[1]
	if card.ID != "widget-card-1" || card.Kind != "card" || card.Fallback != "摘要卡片" {
		t.Fatalf("card widget = %+v", card)
	}

	// 6. User attachments (image + audio transcription).
	attRec := byID["u-att-1"]
	if len(attRec.Attachments) != 2 {
		t.Fatalf("attachments = %+v", attRec.Attachments)
	}
	if attRec.Attachments[0].Filename != "shot.png" || attRec.Attachments[0].Bytes != 2048 ||
		attRec.Attachments[0].Width != 800 || attRec.Attachments[0].Height != 600 ||
		attRec.Attachments[0].Caption != "截圖說明" {
		t.Fatalf("att[0] = %+v", attRec.Attachments[0])
	}
	if attRec.Attachments[1].Filename != "voice.m4a" || attRec.Attachments[1].Transcription != "明天早上八點半看盤前簡報" {
		t.Fatalf("att[1] = %+v", attRec.Attachments[1])
	}

	// 7. delta.presentation image.
	imgRec := byID["01a29317-7d1f-7c57-a83e-d27b7cd3e047"]
	if imgRec.Kind != HistoryKindPresentation || len(imgRec.Images) != 1 || imgRec.Card != nil {
		t.Fatalf("image presentation = %+v", imgRec)
	}
	img := imgRec.Images[0]
	if img.Label != "Small Magic 圖示" || img.MIME != "image/webp" || img.ByteLen != 6606 || img.Missing ||
		img.URLPath != "/media/raw/workspace/ts-spaces/small-magic/icon.webp" ||
		img.PublicationID != "f5af348d-aab2-5d81-ab93-6eb100e617e7" {
		t.Fatalf("image = %+v", img)
	}

	// 8. delta.presentation file.
	fileRec := byID["p-file-1"]
	if fileRec.Card == nil || fileRec.Card.Kind != PresentationKindFile ||
		fileRec.Card.Title != "AGENTS.md" ||
		fileRec.Card.Link != "sandbox://workspace/proactivity/agents-md-draft/AGENTS.md" {
		t.Fatalf("file presentation = %+v", fileRec.Card)
	}

	// 9. delta.presentation browser_task with detail.
	btRec := byID["browser-task:browser-task:y"]
	if btRec.Card == nil || btRec.Card.Kind != PresentationKindBrowserTask || btRec.Card.BrowserTask == nil {
		t.Fatalf("browser_task card = %+v", btRec.Card)
	}
	bt := btRec.Card.BrowserTask
	wantBT := BrowserTaskDetail{
		Title:            "盯台積電",
		DisplayStatus:    "已完成",
		Status:           "Completed",
		StepCount:        12,
		NodeName:         "worker-1",
		SiteDomain:       "github.com",
		SitePageTitle:    "examples/MUSE.md",
		SiteURL:          "https://github.com/example",
		TabURL:           "https://github.com/example",
		ScreenshotWidth:  1280,
		ScreenshotHeight: 720,
		ScreenshotBytes:  2048,
	}
	if *bt != wantBT {
		t.Fatalf("browser_task detail =\n%+v\nwant:\n%+v", *bt, wantBT)
	}

	// 10. delta.presentation tombstone ignored.
	tombRec := byID["browser-task-tombstone:browser-task:y"]
	if tombRec.Card != nil || len(tombRec.Images) != 0 {
		t.Fatalf("tombstone should decode empty: %+v", tombRec)
	}

	// 11. delta.presentation unknown kind preserved.
	unkRec := byID["p-unknown-1"]
	if unkRec.Card == nil || unkRec.Card.Kind != "shopping_card" || unkRec.Card.Title != "鞋子" ||
		unkRec.Card.Fallback != "鞋子 NT$1,000\nhttps://example.com/x" {
		t.Fatalf("unknown card = %+v", unkRec.Card)
	}
}

func TestWireMarkersAndChoicesHelpers(t *testing.T) {
	line := `[Choices shown with this message: "甲", "乙".]`
	if !ContainsUpstreamMarker(line) {
		t.Fatal("expected choices marker detection")
	}
	opts := ExtractChoicesShownOptions(line)
	if !reflect.DeepEqual(opts, []string{"甲", "乙"}) {
		t.Fatalf("choices = %+v", opts)
	}
	if ContainsUpstreamMarker("plain text") {
		t.Fatal("plain text flagged as marker")
	}
}
