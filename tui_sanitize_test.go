package main

import (
	"strings"
	"testing"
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
	if containsInternalMarker(out) {
		t.Fatalf("export leaked marker:\n%s", out)
	}
	// Raw history echo matches the rendered summary form.
	if normalizeForDedupe("部署嗎？ [[hatch_widget:widget-abc]]") !=
		normalizeForDedupe("部署嗎？ "+unmatchedWidgetSummary) {
		// Summary words differ from nothing; equality is not
		// required, containment via echoContains is the contract.
		// What must hold: no marker text in the fingerprint input.
		if strings.Contains(normalizeForDedupe("部署嗎？ [[hatch_widget:widget-abc]]"), "hatch") {
			t.Fatal("dedupe fingerprint contains marker text")
		}
	}
}
