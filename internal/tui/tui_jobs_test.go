package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"muse/internal/mcp"
)

func writeJobStore(t *testing.T, home string, jobs []mcp.PersistedJob) {
	t.Helper()
	dir := filepath.Join(home, "jobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(mcp.PersistedJobStore{Version: mcp.JobStoreVersion, Jobs: jobs})
	if err := os.WriteFile(filepath.Join(dir, mcp.JobStoreFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadTUIJobsSortsRunningFirst(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	writeJobStore(t, home, []mcp.PersistedJob{
		{JobID: "job-aaaa", Label: "old done", Status: "done", StartedAt: now.Add(-time.Hour).Format(time.RFC3339)},
		{JobID: "job-bbbb", Label: "running", Status: "running", StartedAt: now.Add(-time.Minute).Format(time.RFC3339)},
		{JobID: "job-cccc", Label: "new done", Status: "done", StartedAt: now.Add(-time.Second).Format(time.RFC3339)},
	})
	jobs := readTUIJobs(home)
	if len(jobs) != 3 || jobs[0].ID != "job-bbbb" || jobs[1].ID != "job-cccc" {
		t.Fatalf("order = %+v", jobs)
	}
	if s := runningJobsSummary(jobs, now); !strings.Contains(s, "running") || !strings.Contains(s, "/jobs") {
		t.Fatalf("summary = %q", s)
	}
}

func TestRunningJobsSummaryIdle(t *testing.T) {
	if s := runningJobsSummary([]tuiJob{{ID: "job-aaaa", Status: "done"}}, time.Now()); s != "" {
		t.Fatalf("summary = %q, want empty", s)
	}
}

func TestReadJobLogTailLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.log")
	var b strings.Builder
	for i := 0; i < 600; i++ {
		b.WriteString("line\n")
	}
	b.WriteString("last line\r\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := readJobLogTailLines(path, 256*1024, 500)
	if len(lines) != 501 || lines[len(lines)-2] != "last line" {
		t.Fatalf("lines = %d tail %q", len(lines), lines[len(lines)-2:])
	}
	if got := readJobLogTailLines(path+".missing", 1024, 10); len(got) != 1 {
		t.Fatalf("missing log lines = %v", got)
	}
}

func TestJobLogPanelLinesUnknown(t *testing.T) {
	if _, ok := jobLogPanelLines(nil, "job-xxxx", time.Now()); ok {
		t.Fatal("unknown job reported found")
	}
}
