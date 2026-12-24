package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"muse/internal/mcp"
)

func TestJobManagerInteractions(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "job-run1.log")
	if err := os.WriteFile(logPath, []byte("boot ok\nerror: boom\nready\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 100, 24, true
	m.layout()
	m.jobs = []tuiJob{
		{ID: "job-run1", Label: "build", JobName: "go-build", Status: "running", Project: dir, StartedAt: now.Add(-10 * time.Second), LogPath: logPath, PID: 1234},
		{ID: "job-done1", Label: "test", Status: "done", Project: dir, StartedAt: now.Add(-time.Minute), FinishedAt: now.Add(-30 * time.Second)},
	}

	m.openJobManager()
	if !m.jobMgr.open {
		t.Fatal("expected job manager to open")
	}
	if v := m.jobManagerView(); !strings.Contains(v, "[go-build]") || !strings.Contains(v, "boot ok") {
		t.Fatalf("split view missing job or log: %s", v)
	}

	// Toggle details view (i)
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "i"})
	if v := m.jobManagerView(); !strings.Contains(v, "job_id:") || !strings.Contains(v, "job_name:") {
		t.Fatalf("details view missing metadata: %s", v)
	}
	// Switch back to log & zoom (l, z)
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "l"})
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "z"})
	if !m.jobMgr.zoomed || !strings.Contains(m.jobManagerView(), "[ZOOM]") {
		t.Fatal("expected zoomed log view")
	}

	// Search log (/)
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "/"})
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "boom"})
	m.handleJobManagerKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(m.jobMgr.searchMatches) != 1 {
		t.Fatalf("searchMatches = %v, want 1", m.jobMgr.searchMatches)
	}

	// Force-stop confirm (x -> n cancels)
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "x"})
	if m.jobMgr.confirmKillID != "job-run1" {
		t.Fatalf("confirmKillID = %q, want job-run1", m.jobMgr.confirmKillID)
	}
	if !strings.Contains(m.jobManagerView(), "job-run1") {
		t.Fatal("expected confirm prompt to mention job-run1")
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "n"})
	if m.jobMgr.confirmKillID != "" {
		t.Fatal("expected confirm to cancel on n")
	}

	// Force-stop confirm (x -> y returns async kill command)
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "x"})
	_, cmd := m.handleJobManagerKey(tea.KeyPressMsg{Text: "y"})
	if cmd == nil {
		t.Fatal("expected kill cmd on confirm y")
	}

	// Layered Esc: clear search -> unzoom -> close
	m.handleJobManagerKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.jobMgr.searchQuery != "" {
		t.Fatal("first Esc should clear search")
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.jobMgr.zoomed {
		t.Fatal("second Esc should unzoom")
	}
	// Left arrow moves back to list pane cleanly.
	m.handleJobManagerKey(tea.KeyPressMsg{Code: tea.KeyLeft})
	if m.jobMgr.focus != jobPaneList {
		t.Fatal("Left arrow should focus list")
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.jobMgr.open {
		t.Fatal("Esc in split view should close job manager")
	}

	// Opening via /jobs <id> closes directly on a single Esc.
	if !m.openJobManagerForID("job-run1") {
		t.Fatal("expected openJobManagerForID to succeed")
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.jobMgr.open {
		t.Fatal("single Esc should close /jobs <id> view")
	}

	// Verify exact column alignment across CJK double-width labels and sidebar width.
	m.width, m.height = 130, 24
	m.sidebarOpen = true
	m.layout()
	m.jobs = []tuiJob{
		{ID: "job-run1", Label: "超長中文測試任務名稱一二三四五六七八九十", Status: "running", Project: dir, StartedAt: now.Add(-10 * time.Second), LogPath: logPath},
		{ID: "job-done1", Label: "short", Status: "done", Project: dir, StartedAt: now.Add(-time.Minute), FinishedAt: now.Add(-30 * time.Second)},
	}
	m.openJobManager()
	splitView := m.jobManagerView()
	chatW := m.chatAreaWidth()
	lines := strings.Split(splitView, "\n")
	sepCols := map[int]bool{}
	for idx, raw := range lines {
		if w := lipgloss.Width(raw); w > chatW {
			t.Fatalf("line %d width %d exceeds chatAreaWidth %d: %q", idx, w, chatW, ansi.Strip(raw))
		}
		plain := ansi.Strip(raw)
		if col := strings.IndexRune(plain, '│'); col >= 0 {
			// Measure display column before '│'
			sepCols[lipgloss.Width(plain[:col])] = true
		}
	}
	if len(sepCols) != 1 {
		t.Fatalf("vertical separator misaligned across rows; columns=%v\n%s", sepCols, ansi.Strip(splitView))
	}

	// Narrow stacked view renders cleanly within width.
	m.sidebarOpen = false
	m.width = 60
	m.layout()
	m.openJobManager()
	if m.jobMgr.filter != jobFilterBG {
		t.Fatalf("default filter = %q, want %q", m.jobMgr.filter, jobFilterBG)
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "f"}) // bg -> all
	if m.jobMgr.filter != jobFilterAll {
		t.Fatalf("filter after 1st f = %q, want %q", m.jobMgr.filter, jobFilterAll)
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "f"}) // all -> running
	if m.jobMgr.filter != jobFilterRunning {
		t.Fatalf("filter after 2nd f = %q, want %q", m.jobMgr.filter, jobFilterRunning)
	}
	if got := len(m.filteredJobs()); got != 1 {
		t.Fatalf("running filter len = %d, want 1", got)
	}
	for idx, raw := range strings.Split(m.jobManagerView(), "\n") {
		if w := lipgloss.Width(raw); w > m.chatAreaWidth() {
			t.Fatalf("narrow line %d width %d > %d: %q", idx, w, m.chatAreaWidth(), ansi.Strip(raw))
		}
	}
}

func TestJobManagerBGFilterDetailsRedactionAndClear(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	secret := "ghp_1234567890abcdefghijklmnop"

	writeJobStore(t, home, []mcp.PersistedJob{
		{
			JobID: "job-0001", Mode: mcp.JobModeSync, Status: "done", Label: "ls",
			Command: "ls " + secret, Reason: "inspect " + secret, Scope: "workspace", Risk: "low", Expected: "list files",
			Cwd: home, NotifyStatus: "disabled", StartedAt: now.Add(-1 * time.Minute).Format(time.RFC3339),
			FinishedAt: now.Add(-50 * time.Second).Format(time.RFC3339),
		},
		{
			JobID: "job-0002", Mode: mcp.JobModeSync, Status: "failed", Label: "lint",
			Command: "go vet", Reason: "check", Scope: "repo", Risk: "low", Expected: "pass",
			Cwd: home, NotifyStatus: "failed", NotifyError: "offline " + secret,
			StartedAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			FinishedAt: now.Add(-110 * time.Second).Format(time.RFC3339),
		},
		{
			JobID: "job-0003", Mode: mcp.JobModeAutoDetached, Status: "done", Label: "build",
			StartedAt: now.Add(-3 * time.Minute).Format(time.RFC3339),
			FinishedAt: now.Add(-170 * time.Second).Format(time.RFC3339),
		},
		{
			JobID: "job-0004", Mode: mcp.JobModeBackground, Status: "running", Label: "serve",
			StartedAt: now.Add(-10 * time.Second).Format(time.RFC3339),
		},
		{
			JobID: "job-0005", Mode: "", Status: "done", Label: "legacy",
			StartedAt: now.Add(-4 * time.Minute).Format(time.RFC3339),
			FinishedAt: now.Add(-230 * time.Second).Format(time.RFC3339),
		},
	})

	jobs := readTUIJobs(home)
	if len(jobs) != 5 {
		t.Fatalf("readTUIJobs len = %d, want 5", len(jobs))
	}
	var syncJob tuiJob
	for _, j := range jobs {
		if j.ID == "job-0001" {
			syncJob = j
		}
	}
	if syncJob.Mode != mcp.JobModeSync || syncJob.Command == "" || syncJob.Reason == "" || syncJob.Scope != "workspace" || syncJob.Risk != "low" || syncJob.Expected != "list files" {
		t.Fatalf("readTUIJobs missing metadata: %+v", syncJob)
	}

	m := initialTUIModel(nil)
	m.width, m.height, m.ready = 110, 30, true
	m.layout()
	m.jobs = jobs
	m.openJobManager()

	// Default bg filter hides successful sync (job-0001), keeps running/bg/auto_detached/legacy/failed-sync.
	if m.jobMgr.filter != jobFilterBG {
		t.Fatalf("default filter = %q, want %q", m.jobMgr.filter, jobFilterBG)
	}
	gotIDs := map[string]bool{}
	for _, j := range m.filteredJobs() {
		gotIDs[j.ID] = true
	}
	if gotIDs["job-0001"] {
		t.Fatal("default bg filter must hide successful sync job-0001")
	}
	for _, want := range []string{"job-0002", "job-0003", "job-0004", "job-0005"} {
		if !gotIDs[want] {
			t.Fatalf("default bg filter missing %s (got=%v)", want, gotIDs)
		}
	}

	// Details pane shows metadata fields and redacts secrets.
	details := strings.Join(m.jobDetailsLines(syncJob, now), "\n")
	for _, want := range []string{"mode:", "command:", "cwd:", "reason:", "scope:", "risk:", "expected:", "notify_status:"} {
		if !strings.Contains(details, want) {
			t.Fatalf("details missing %q:\n%s", want, details)
		}
	}
	if strings.Contains(details, secret) {
		t.Fatalf("details leaked secret:\n%s", details)
	}

	// Confirm clear via c -> n cancels; c -> y returns clear cmd.
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "c"})
	if m.jobMgr.confirmClearFilter != jobFilterBG {
		t.Fatalf("confirmClearFilter = %q, want %q", m.jobMgr.confirmClearFilter, jobFilterBG)
	}
	if !strings.Contains(m.jobManagerView(), "y/Enter") {
		t.Fatal("expected clear confirmation prompt")
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "n"})
	if m.jobMgr.confirmClearFilter != "" {
		t.Fatal("n should cancel clear confirmation")
	}
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "c"})
	_, cmd := m.handleJobManagerKey(tea.KeyPressMsg{Text: "y"})
	if cmd == nil {
		t.Fatal("y should return async clear cmd")
	}

	// Running filter refuses clearing.
	m.jobMgr.filter = jobFilterRunning
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "c"})
	if m.jobMgr.confirmClearFilter != "" || m.jobMgr.statusMsg == "" {
		t.Fatalf("expected running filter clear refusal, got confirm=%q status=%q", m.jobMgr.confirmClearFilter, m.jobMgr.statusMsg)
	}
}

func TestSlashShutdownSetsFlagAndQuits(t *testing.T) {
	m := initialTUIModel(nil)
	cmd := m.slash("/shutdown")
	if cmd == nil {
		t.Fatal("/shutdown must return tea.Quit cmd")
	}
	if !m.shutdownRequested {
		t.Fatal("expected m.shutdownRequested = true")
	}
}

func TestJobManagerMouseHitTestingWideAndNarrow(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "job.log")
	logContent := strings.Repeat("log line\n", 30)
	if err := os.WriteFile(logPath, []byte(logContent), 0o600); err != nil {
		t.Fatal(err)
	}
	m := initialTUIModel(nil)
	m.ready = true
	now := time.Now()
	m.jobs = []tuiJob{
		{ID: "job-1", Label: "first", Status: "running", StartedAt: now, LogPath: logPath},
		{ID: "job-2", Label: "second", Status: "done", StartedAt: now, LogPath: logPath},
		{ID: "job-3", Label: "third", Status: "done", StartedAt: now, LogPath: logPath},
	}
	m.jobMgr.open = true
	m.jobMgr.selectedID = "job-1"
	m.jobMgr.listIdx = 0
	m.reloadSelectedJobLog()

	// Wide mode: listStart is bodyTop()+3 (title, hint, divider).
	m.width, m.height = 100, 20
	m.layout()
	bodyStart := m.bodyTop() + 2
	listStart := bodyStart + 1
	bodyH := max(max(m.view.Height(), 4)-3, 1)
	// Click on divider row should NOT change selection.
	m.handleJobManagerMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: bodyStart})
	if m.jobMgr.listIdx != 0 {
		t.Fatalf("click on wide divider changed listIdx to %d", m.jobMgr.listIdx)
	}
	// Click on row 1 selects job-2.
	m.handleJobManagerMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: listStart + 1})
	if m.jobMgr.listIdx != 1 || m.jobMgr.focus != jobPaneList {
		t.Fatalf("click on wide row 1 got idx=%d focus=%v", m.jobMgr.listIdx, m.jobMgr.focus)
	}
	// Click below bodyH stays ignored.
	m.handleJobManagerMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: listStart + bodyH + 2})
	if m.jobMgr.listIdx != 1 {
		t.Fatalf("click below wide bodyH changed listIdx to %d", m.jobMgr.listIdx)
	}

	// Narrow mode: verify click on list rows, log divider/pane focus, and wheel boundary.
	m.width, m.height = 70, 20
	m.layout()
	bodyH = max(max(m.view.Height(), 4)-3, 1)
	listH := max(bodyH*2/5, 2)
	bodyStart = m.bodyTop() + 2
	listStart = bodyStart + 1

	m.jobMgr.listIdx = 0
	m.jobMgr.selectedID = "job-1"
	m.jobMgr.focus = jobPaneList
	m.handleJobManagerMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: listStart + 1})
	if m.jobMgr.listIdx != 1 || m.jobMgr.focus != jobPaneList {
		t.Fatalf("click on narrow row 1 got idx=%d focus=%v", m.jobMgr.listIdx, m.jobMgr.focus)
	}
	// Click on narrow log divider focuses log pane instead of changing list selection.
	m.handleJobManagerMouse(tea.MouseClickMsg{Button: tea.MouseLeft, X: 2, Y: listStart + listH})
	if m.jobMgr.focus != jobPaneLog || m.jobMgr.listIdx != 1 {
		t.Fatalf("click on narrow log divider got idx=%d focus=%v", m.jobMgr.listIdx, m.jobMgr.focus)
	}
	// Wheel right above log divider scrolls list (follow remains true); wheel on log divider scrolls log.
	m.jobMgr.follow = true
	m.handleJobManagerMouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 2, Y: listStart + listH - 1})
	if m.jobMgr.listIdx != 2 || !m.jobMgr.follow {
		t.Fatalf("wheel on narrow list boundary got idx=%d follow=%v logOffset=%d", m.jobMgr.listIdx, m.jobMgr.follow, m.jobMgr.logOffset)
	}
	m.jobMgr.follow = true
	m.jobMgr.logOffset = 0
	m.handleJobManagerMouse(tea.MouseWheelMsg{Button: tea.MouseWheelDown, X: 2, Y: listStart + listH})
	if m.jobMgr.follow || m.jobMgr.logOffset == 0 {
		t.Fatalf("wheel on narrow log boundary should scroll log, got follow=%v logOffset=%d", m.jobMgr.follow, m.jobMgr.logOffset)
	}
}
