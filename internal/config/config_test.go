package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSetProjectCallsOnProjectChangedUnlocked(t *testing.T) {
	tmp := t.TempDir()
	projA := filepath.Join(tmp, "alpha")
	projB := filepath.Join(tmp, "beta")
	if err := os.MkdirAll(projA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0o755); err != nil {
		t.Fatal(err)
	}

	prevPath := SetConfigPathOverride(filepath.Join(tmp, "muse-config.json"))
	t.Cleanup(func() { SetConfigPathOverride(prevPath) })

	restore := SwapStateForTest(&Config{NodeID: "test-node"}, time.Time{})
	t.Cleanup(restore)

	prevHook := OnProjectChanged
	t.Cleanup(func() { OnProjectChanged = prevHook })

	var seen []string
	var seenCurrent []string
	OnProjectChanged = func(path string) {
		// Re-entering LoadConfig/CurrentProject would deadlock if cfgMu were still held.
		done := make(chan string, 1)
		go func() {
			done <- CurrentProject()
		}()
		select {
		case cur := <-done:
			seenCurrent = append(seenCurrent, cur)
		case <-time.After(2 * time.Second):
			t.Errorf("OnProjectChanged deadlocked waiting on CurrentProject for %q", path)
		}
		seen = append(seen, path)
	}

	gotA, err := SetProject(projA)
	if err != nil {
		t.Fatalf("SetProject(path) failed: %v", err)
	}
	if gotA != projA {
		t.Fatalf("SetProject(path) = %q, want %q", gotA, projA)
	}

	if _, err := SetProject(projB); err != nil {
		t.Fatalf("SetProject(projB) failed: %v", err)
	}

	// Switch back by known project name (exercises the early-return branch too).
	gotByName, err := SetProject("alpha")
	if err != nil {
		t.Fatalf("SetProject(name) failed: %v", err)
	}
	if gotByName != projA {
		t.Fatalf("SetProject(name) = %q, want %q", gotByName, projA)
	}

	if len(seen) != 3 || seen[0] != projA || seen[1] != projB || seen[2] != projA {
		t.Fatalf("unexpected OnProjectChanged calls: %v", seen)
	}
	if len(seenCurrent) != 3 || seenCurrent[0] != projA || seenCurrent[1] != projB || seenCurrent[2] != projA {
		t.Fatalf("unexpected CurrentProject inside callback: %v", seenCurrent)
	}
}
