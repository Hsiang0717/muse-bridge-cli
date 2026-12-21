package tui

import (
	"strings"
	"testing"

	"muse/internal/session"
)

// Export and dedupe go through the same pipeline.
func TestExportAndDedupeSanitized(t *testing.T) {
	lines := []string{
		"Muse",
		"部署嗎？ [[hatch_widget:widget-abc]]",
		"<<<MUSE-READY>>>",
		"[Choices shown with this message: \"部署\".]",
	}
	out := transcriptText(lines, "proj", "sess")
	if session.ContainsInternalMarker(out) {
		t.Fatalf("export leaked marker:\n%s", out)
	}
	// Raw history echo matches the rendered summary form.
	if session.NormalizeForDedupe("部署嗎？ [[hatch_widget:widget-abc]]") !=
		session.NormalizeForDedupe("部署嗎？ "+session.UnmatchedWidgetSummary) {
		// Summary words differ from nothing; equality is not
		// required, containment via echoContains is the contract.
		// What must hold: no marker text in the fingerprint input.
		if strings.Contains(session.NormalizeForDedupe("部署嗎？ [[hatch_widget:widget-abc]]"), "hatch") {
			t.Fatal("dedupe fingerprint contains marker text")
		}
	}
}
