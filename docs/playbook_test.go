package docs

import (
	"strings"
	"testing"
)

func TestEmbeddedPlaybooksPresent(t *testing.T) {
	for _, want := range []string{"安裝、啟動、換版與關閉", "TUI 完整按鍵對照表", "核准閘門", "Closed Jobs", "常見問題排解"} {
		if !strings.Contains(PlaybookMD, want) {
			t.Errorf("playbook.md missing section %q", want)
		}
	}
	for _, want := range []string{"禁止代改控制檔與憑證", "notify_session", "muse.job_run", "muse playbook"} {
		if !strings.Contains(PlaybookAgentMD, want) {
			t.Errorf("playbook-agent.md missing key rule %q", want)
		}
	}
}
