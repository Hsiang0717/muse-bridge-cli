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
	if v := m.jobManagerView(); !strings.Contains(v, "job_id:") || !strings.Contains(v, "closed job") {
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
	m.handleJobManagerKey(tea.KeyPressMsg{Text: "f"}) // all -> running
	if got := len(m.filteredJobs()); got != 1 {
		t.Fatalf("running filter len = %d, want 1", got)
	}
	for idx, raw := range strings.Split(m.jobManagerView(), "\n") {
		if w := lipgloss.Width(raw); w > m.chatAreaWidth() {
			t.Fatalf("narrow line %d width %d > %d: %q", idx, w, m.chatAreaWidth(), ansi.Strip(raw))
		}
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
