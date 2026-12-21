package tui

// Session model: a session is an agent instance, not a channel. The
// project default instance is shared by TUI and hc terminal;
// /session new spawns sub-agent instances; switching the TUI view
// never rebinds the project default.

import (
	"strings"
	"testing"

	"muse/internal/config"
	"muse/internal/session"
)

// TUI init and hc terminal default resolve to the same session id.
func TestTerminalAndTUIShareProjectSession(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	s := mockRecoverySender()
	s.HistoryFn = func(sessionID string, limit int) ([]map[string]any, error) {
		return nil, nil
	}
	tuiSess, err := s.ResolveProjectSession()
	if err != nil {
		t.Fatal(err)
	}
	termSess, err := s.ResolveTerminalSession()
	if err != nil {
		t.Fatal(err)
	}
	if tuiSess.ID == "" || tuiSess.ID != termSess.ID {
		t.Fatalf("TUI %q vs terminal %q must share one session", tuiSess.ID, termSess.ID)
	}
	if id, _, ok := config.ProjectSession(dir); !ok || id != tuiSess.ID {
		t.Fatalf("project binding: %q %v", id, ok)
	}
	// Legacy alias follows the unified session.
	if id, _, ok := config.HerdrSession(); !ok || id != tuiSess.ID {
		t.Fatalf("legacy alias: %q %v", id, ok)
	}
}

// Migration: old split config (project + herdr ids) unifies on the
// project id; herdr-only config is adopted as the project default;
// the herdr fields remain as a legacy alias either way.
func TestUnifyLegacyHerdrSessionMigration(t *testing.T) {
	// Both set, different: project wins, alias kept.
	cfg := config.Config{
		Current:           "/p/proj",
		Projects:          []config.Project{{Name: "proj", Path: "/p/proj", SessionID: "proj-id", SessionTitle: "muse: proj"}},
		HerdrSessionID:    "herdr-id",
		HerdrSessionTitle: "herdr: proj",
	}
	config.UnifyLegacyHerdrSession(&cfg)
	if cfg.Projects[0].SessionID != "proj-id" {
		t.Fatalf("project session must win: %+v", cfg.Projects[0])
	}
	if cfg.HerdrSessionID != "herdr-id" {
		t.Fatal("legacy alias must be kept, not deleted")
	}
	// Herdr only, project entry without session: adopted.
	cfg = config.Config{
		Current:           "/p/proj",
		Projects:          []config.Project{{Name: "proj", Path: "/p/proj"}},
		HerdrSessionID:    "herdr-id",
		HerdrSessionTitle: "herdr: proj",
	}
	config.UnifyLegacyHerdrSession(&cfg)
	if cfg.Projects[0].SessionID != "herdr-id" {
		t.Fatalf("herdr session must be adopted: %+v", cfg.Projects[0])
	}
	// Herdr only, no project entry: entry created bound to it.
	cfg = config.Config{Current: "/p/proj", HerdrSessionID: "herdr-id", HerdrSessionTitle: "herdr: proj"}
	config.UnifyLegacyHerdrSession(&cfg)
	if len(cfg.Projects) != 1 || cfg.Projects[0].SessionID != "herdr-id" {
		t.Fatalf("project entry must be created: %+v", cfg.Projects)
	}
	// Idempotent + no-op without herdr id.
	config.UnifyLegacyHerdrSession(&cfg)
	if len(cfg.Projects) != 1 {
		t.Fatal("migration must be idempotent")
	}
	cfg = config.Config{Current: "/p/proj"}
	config.UnifyLegacyHerdrSession(&cfg)
	if len(cfg.Projects) != 0 {
		t.Fatal("no herdr id = no migration")
	}
}

// /session new creates a sub-agent instance and switches the view
// WITHOUT rebinding the project default; /session <name> likewise
// only switches the view; /session default returns to project agent.
func TestSessionNewSubAgentDoesNotRebindDefault(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	config.SetProjectSession(dir, config.SessionBinding{ID: "default-id", Title: "muse: proj", IsThread: true})

	s := mockRecoverySender()
	s.HistoryFn = func(sessionID string, limit int) ([]map[string]any, error) {
		return nil, nil
	}
	m := &tuiModel{sender: s, tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	cmd := m.sessionSlash([]string{"/session", "new", "reviewer"})
	if cmd == nil {
		t.Fatal("/session new must return a cmd")
	}
	msg := cmd().(sessionMsg)
	if msg.err != nil || msg.current.ID != "fresh-id" || msg.current.Title != "reviewer" {
		t.Fatalf("sub-agent created: %+v %v", msg.current, msg.err)
	}
	if id, _, _ := config.ProjectSession(dir); id != "default-id" {
		t.Fatalf("project default must not be rebound by /session new: %q", id)
	}
	// /session new without a name: usage, no creation.
	m2 := &tuiModel{sender: s, tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	if cmd := m2.sessionSlash([]string{"/session", "new"}); cmd != nil {
		t.Fatal("/session new without name must not create")
	}
	if len(m2.lines) != 0 || m2.expandedDraft() != "/session new " ||
		!strings.Contains(m2.notice, "輸入 sub-agent 名稱") {
		t.Fatalf("usage must be notice+input, not chat text: lines=%v input=%q notice=%q",
			m2.lines, m2.expandedDraft(), m2.notice)
	}
	// /session default resolves back to the project agent.
	cmd = m.sessionSlash([]string{"/session", "default"})
	msg = cmd().(sessionMsg)
	if msg.current.ID != "default-id" {
		t.Fatalf("/session default: %+v", msg.current)
	}
}

// hc-originated messages carry [via hc]; TUI sync strips machine
// markers and labels the origin （hc）.
func TestViaHCLabelRendering(t *testing.T) {
	clean, via := session.StripMessageMarkers("[project: C:\\proj]\n[via hc]\n請 review")
	if !via || clean != "請 review" {
		t.Fatalf("strip: %q %v", clean, via)
	}
	clean, via = session.StripMessageMarkers("[project: C:\\proj]\n自己打的")
	if via || clean != "自己打的" {
		t.Fatalf("tui message must not be labelled hc: %q %v", clean, via)
	}
	clean, via = session.StripMessageMarkers("一般訊息 [via hc] 不是前綴")
	if via || clean != "一般訊息 [via hc] 不是前綴" {
		t.Fatalf("marker only counts as prefix line: %q %v", clean, via)
	}

	m := &tuiModel{tuiSyncState: tuiSyncState{seen: map[string]bool{}}}
	m.renderSync([]session.SyncMessage{
		{Seq: 1, ID: "a", Role: "user", Text: "[project: C:\\proj]\n[via hc]\nagent 來的"},
		{Seq: 2, ID: "b", Role: "user", Text: "[project: C:\\proj]\n我打的"},
	})
	joined := stripANSI(strings.Join(m.lines, "\n"))
	if !strings.Contains(joined, "⇄ Agent") || !strings.Contains(joined, "hc") {
		t.Fatalf("hc agent turn role missing:\n%s", joined)
	}
	if strings.Contains(joined, "[via hc]") || strings.Contains(joined, "[project:") {
		t.Fatalf("machine markers must be stripped:\n%s", joined)
	}
	if !strings.Contains(joined, "agent 來的") || !strings.Contains(joined, "我打的") {
		t.Fatalf("message text missing:\n%s", joined)
	}
}
