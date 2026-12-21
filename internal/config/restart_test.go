package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRestartStateSaveAndConsumeOnce(t *testing.T) {
	dir := t.TempDir()
	in := RestartState{
		Input:        "未送出的草稿",
		MultiLines:   []string{"第一行", "第二行"},
		Project:      `C:\proj\muse`,
		SessionID:    "sess-42",
		SessionTitle: "reviewer",
		HasSession:   true,
	}
	if err := SaveRestartState(dir, in); err != nil {
		t.Fatalf("SaveRestartState: %v", err)
	}

	got, ok := ConsumeRestartState(dir, 5*time.Minute)
	if !ok {
		t.Fatal("expected ConsumeRestartState to succeed")
	}
	if got.Input != in.Input || len(got.MultiLines) != 2 || got.MultiLines[0] != "第一行" ||
		got.SessionID != "sess-42" || got.SessionTitle != "reviewer" || !got.HasSession {
		t.Fatalf("unexpected restored state: %+v", got)
	}

	// Consume-once: second call must return false and file must be gone.
	if _, ok := ConsumeRestartState(dir, 5*time.Minute); ok {
		t.Fatal("second ConsumeRestartState should return false")
	}
	if _, err := os.Stat(filepath.Join(dir, RestartStateFileName)); !os.IsNotExist(err) {
		t.Fatal("restart state file should have been removed")
	}
}

func TestRestartStateExpiredIgnored(t *testing.T) {
	dir := t.TempDir()
	old := RestartState{
		Input:   "old draft",
		SavedAt: time.Now().Add(-10 * time.Minute).Unix(),
	}
	if err := SaveRestartState(dir, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := ConsumeRestartState(dir, 5*time.Minute); ok {
		t.Fatal("expired restart state should be ignored")
	}
}

func TestReexecMuseChildReturnsSentinel(t *testing.T) {
	t.Setenv(RestartChildEnv, "1")
	if got := ReexecMuse("/nonexistent/muse-binary", nil); got != RestartExitCode {
		t.Fatalf("got %d, want %d", got, RestartExitCode)
	}
}

func TestSetEnvVarReplacesCaseInsensitively(t *testing.T) {
	env := []string{"PATH=/bin", "muse_restart_child=0", "FOO=bar"}
	got := setEnvVar(env, RestartChildEnv, "1")
	count := 0
	for _, entry := range got {
		if strings.HasPrefix(strings.ToUpper(entry), RestartChildEnv+"=") {
			count++
			if entry != RestartChildEnv+"=1" {
				t.Fatalf("unexpected entry: %q", entry)
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected 1 %s entry, got %d (%v)", RestartChildEnv, count, got)
	}
}

func TestRestartSupervisorHelper(t *testing.T) {
	if os.Getenv("MUSE_TEST_SUPERVISOR_HELPER") != "1" {
		return
	}
	countFile := os.Getenv("MUSE_TEST_COUNT_FILE")
	ppidFile := os.Getenv("MUSE_TEST_PPID_FILE")
	mode := os.Getenv("MUSE_TEST_MODE")
	if os.Getenv(RestartChildEnv) != "1" {
		fmt.Fprintln(os.Stderr, "missing RestartChildEnv=1")
		os.Exit(9)
	}
	f, err := os.OpenFile(ppidFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(10)
	}
	fmt.Fprintf(f, "%d\n", os.Getppid())
	_ = f.Close()

	if mode == "fail" {
		os.Exit(42)
	}
	raw, _ := os.ReadFile(countFile)
	n, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	n++
	_ = os.WriteFile(countFile, []byte(strconv.Itoa(n)), 0o644)
	if n < 3 {
		// Simulate /restart from inside a supervised child.
		os.Exit(ReexecMuse(os.Args[0], nil))
	}
	os.Exit(0)
}

func TestRunRestartSupervisorFlatDepth(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	ppidFile := filepath.Join(dir, "ppids")
	t.Setenv("MUSE_TEST_SUPERVISOR_HELPER", "1")
	t.Setenv("MUSE_TEST_COUNT_FILE", countFile)
	t.Setenv("MUSE_TEST_PPID_FILE", ppidFile)
	t.Setenv("MUSE_TEST_MODE", "loop")

	code := runRestartSupervisor(os.Args[0], []string{"-test.run=^TestRestartSupervisorHelper$"})
	if code != 0 {
		t.Fatalf("supervisor exit code = %d, want 0", code)
	}
	rawCount, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(rawCount)); got != "3" {
		t.Fatalf("runs = %q, want 3", got)
	}
	rawPPIDs, err := os.ReadFile(ppidFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawPPIDs)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 ppid lines, got %d (%q)", len(lines), lines)
	}
	wantPPID := strconv.Itoa(os.Getpid())
	for i, line := range lines {
		if strings.TrimSpace(line) != wantPPID {
			t.Fatalf("run %d ppid = %q, want supervisor pid %q (chained!)", i+1, line, wantPPID)
		}
	}
}

func TestRunRestartSupervisorPropagatesError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MUSE_TEST_SUPERVISOR_HELPER", "1")
	t.Setenv("MUSE_TEST_COUNT_FILE", filepath.Join(dir, "count"))
	t.Setenv("MUSE_TEST_PPID_FILE", filepath.Join(dir, "ppids"))
	t.Setenv("MUSE_TEST_MODE", "fail")

	code := runRestartSupervisor(os.Args[0], []string{"-test.run=^TestRestartSupervisorHelper$"})
	if code != 42 {
		t.Fatalf("supervisor exit code = %d, want 42", code)
	}
}
