package mcp

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestShutdownAllGracefulWithJobsAndAutostartOn(t *testing.T) {
	probes := 0
	var killed []string
	rep := shutdownAllWithDeps(ShutdownOptions{
		TerminalName: "muse",
		Timeout:      2 * time.Second,
	}, shutdownDeps{
		probe: func(_, _ string) DaemonProbe {
			probes++
			if probes == 1 {
				return DaemonProbe{Reachable: true}
			}
			return DaemonProbe{Reachable: false}
		},
		listRunning: func() []string { return []string{"job-1", "job-2"} },
		readJobStatus: func(id string) string {
			if id == "job-1" {
				return "interrupted"
			}
			return "done"
		},
		requestStop: func(_, _ string) bool { return true },
		hasHC:       func() bool { return true },
		runHC: func(args ...string) (string, error) {
			killed = append(killed, strings.Join(args, " "))
			return "ok", nil
		},
		autostartState: func() (bool, error) { return true, nil },
		sleep:          func(time.Duration) {},
	})

	if !rep.OK || !rep.DaemonWasRunning || !rep.DaemonStopped {
		t.Fatalf("unexpected daemon state: %+v", rep)
	}
	if len(rep.JobsInterrupted) != 1 || rep.JobsInterrupted[0] != "job-1" {
		t.Fatalf("JobsInterrupted = %v, want [job-1]", rep.JobsInterrupted)
	}
	if len(rep.JobsFinished) != 1 || rep.JobsFinished[0] != "job-2" {
		t.Fatalf("JobsFinished = %v, want [job-2]", rep.JobsFinished)
	}
	if !rep.TerminalStopped || !rep.MCPHCKilled || len(killed) != 2 {
		t.Fatalf("hc kills = %v rep = %+v", killed, rep)
	}
	if !rep.AutostartKnown || !rep.AutostartEnabled || !strings.Contains(rep.AutostartNote, "autostart") {
		t.Fatalf("expected autostart reminder, got %+v", rep)
	}
	formatted := formatShutdownReport(rep)
	if !strings.Contains(formatted, "job-1") || !strings.Contains(formatted, "autostart") {
		t.Fatalf("formatted report missing details: %s", formatted)
	}
}

func TestShutdownAllTimeoutAndLegacyAndNoHC(t *testing.T) {
	// Legacy daemon returns OK=false and clear error.
	repLegacy := shutdownAllWithDeps(ShutdownOptions{Timeout: time.Second}, shutdownDeps{
		probe:          func(_, _ string) DaemonProbe { return DaemonProbe{Reachable: true, Legacy: true} },
		hasHC:          func() bool { return false },
		autostartState: func() (bool, error) { return false, nil },
		sleep:          func(time.Duration) {},
	})
	if repLegacy.OK || !repLegacy.DaemonWasRunning || repLegacy.DaemonStopped {
		t.Fatalf("expected legacy daemon failure: %+v", repLegacy)
	}
	if repLegacy.AutostartEnabled {
		t.Fatal("expected autostart disabled")
	}

	// Missing hc does not crash and marks TerminalNote.
	repNoHC := shutdownAllWithDeps(ShutdownOptions{Timeout: time.Second}, shutdownDeps{
		probe:       func(_, _ string) DaemonProbe { return DaemonProbe{Reachable: false} },
		listRunning: func() []string { return nil },
		hasHC:       func() bool { return false },
		runHC:       func(...string) (string, error) { return "", errors.New("should not run") },
		sleep:       func(time.Duration) {},
	})
	if !repNoHC.OK || repNoHC.DaemonWasRunning || repNoHC.TerminalStopped {
		t.Fatalf("unexpected no-hc report: %+v", repNoHC)
	}
}
