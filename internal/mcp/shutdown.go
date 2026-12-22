package mcp

// One-click full shutdown (`muse shutdown` / `muse stop` / TUI `/shutdown`):
//   1. Queries running background jobs before stopping the daemon.
//   2. Gracefully shuts down the file MCP daemon via POST /admin/shutdown
//      (which runs StopFileMCP -> DefaultJobManager.StopAll, marking running
//      jobs "interrupted" and terminating their OS process trees).
//   3. Stops the Herdr hc daemon entry (muse-mcp) and hc terminal (default: muse).
//   4. Leaves autostart untouched and reports its current state as a reminder.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cfg "muse/internal/config"
	"muse/internal/i18n"
)

type ShutdownOptions struct {
	TerminalName string
	Timeout      time.Duration
	JSON         bool
}

type ShutdownReport struct {
	OK               bool     `json:"ok"`
	DaemonWasRunning bool     `json:"daemon_was_running"`
	DaemonStopped    bool     `json:"daemon_stopped"`
	DaemonError      string   `json:"daemon_error,omitempty"`
	JobsRunningBefore []string `json:"jobs_running_before,omitempty"`
	JobsInterrupted  []string `json:"jobs_interrupted,omitempty"`
	JobsFinished     []string `json:"jobs_finished,omitempty"`
	JobsStillRunning []string `json:"jobs_still_running,omitempty"`
	TerminalName     string   `json:"terminal_name"`
	TerminalStopped  bool     `json:"terminal_stopped"`
	TerminalNote     string   `json:"terminal_note,omitempty"`
	MCPHCKilled      bool     `json:"mcp_hc_killed,omitempty"`
	AutostartKnown   bool     `json:"autostart_known"`
	AutostartEnabled bool     `json:"autostart_enabled"`
	AutostartNote    string   `json:"autostart_note,omitempty"`
}

type shutdownDeps struct {
	probe          func(baseURL, token string) DaemonProbe
	listRunning    func() []string
	readJobStatus  func(id string) string
	requestStop    func(baseURL, token string) bool
	runHC          HCRunner
	hasHC          func() bool
	autostartState func() (bool, error)
	sleep          func(time.Duration)
}

func defaultShutdownDeps() shutdownDeps {
	return shutdownDeps{
		probe: ProbeFileMCPDetail,
		listRunning: func() []string {
			var ids []string
			// Prefer live admin API when available.
			var resp struct {
				OK   bool          `json:"ok"`
				Jobs []JobSnapshot `json:"jobs"`
			}
			if err := adminDoJSON(http.MethodGet, "/admin/jobs?status=running", nil, &resp, 2*time.Second); err == nil && resp.OK {
				for _, j := range resp.Jobs {
					ids = append(ids, j.JobID)
				}
				return ids
			}
			// Fallback to persisted jobs.json.
			return readRunningJobIDsFromDisk(filepath.Join(cfg.MuseHomeDir(), "jobs", JobStoreFileName))
		},
		readJobStatus: func(id string) string {
			return readJobStatusFromDisk(filepath.Join(cfg.MuseHomeDir(), "jobs", JobStoreFileName), id)
		},
		requestStop:    RequestDaemonShutdown,
		runHC:          RunHC,
		hasHC:          func() bool { _, err := exec.LookPath("hc"); return err == nil },
		autostartState: autostartEnabled,
		sleep:          time.Sleep,
	}
}

func readRunningJobIDsFromDisk(storePath string) []string {
	data, err := os.ReadFile(storePath)
	if err != nil {
		return nil
	}
	var store PersistedJobStore
	if json.Unmarshal(data, &store) != nil {
		return nil
	}
	var ids []string
	for _, j := range store.Jobs {
		if j.Status == "running" {
			ids = append(ids, j.JobID)
		}
	}
	return ids
}

func readJobStatusFromDisk(storePath, id string) string {
	data, err := os.ReadFile(storePath)
	if err != nil {
		return ""
	}
	var store PersistedJobStore
	if json.Unmarshal(data, &store) != nil {
		return ""
	}
	for _, j := range store.Jobs {
		if j.JobID == id {
			return j.Status
		}
	}
	return ""
}

// ShutdownAll gracefully stops the file MCP daemon (and its managed job
// process trees), kills the Herdr hc muse-mcp/terminal entries, and reports
// job disposal and current autostart state without modifying autostart.
func ShutdownAll(opts ShutdownOptions) ShutdownReport {
	return shutdownAllWithDeps(opts, defaultShutdownDeps())
}

func shutdownAllWithDeps(opts ShutdownOptions, deps shutdownDeps) ShutdownReport {
	termName := strings.TrimSpace(opts.TerminalName)
	if termName == "" {
		termName = "muse"
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	rep := ShutdownReport{
		OK:           true,
		TerminalName: termName,
	}

	// 1. Inspect running jobs and gracefully stop file MCP daemon.
	if deps.listRunning != nil {
		rep.JobsRunningBefore = deps.listRunning()
	}
	pr := deps.probe("", "")
	if pr.Reachable {
		rep.DaemonWasRunning = true
		if pr.Legacy {
			rep.DaemonStopped = false
			rep.OK = false
			rep.DaemonError = "legacy daemon without separated admin endpoint; stop it manually"
		} else {
			_ = deps.requestStop("", "")
			deadline := time.Now().Add(timeout)
			for time.Now().Before(deadline) {
				if !deps.probe("", "").Reachable {
					rep.DaemonStopped = true
					break
				}
				deps.sleep(150 * time.Millisecond)
			}
			if !rep.DaemonStopped {
				rep.OK = false
				rep.DaemonError = fmt.Sprintf("daemon did not stop within %s", timeout)
			}
		}
	}

	// Classify disposal of jobs that were running prior to shutdown.
	for _, id := range rep.JobsRunningBefore {
		st := ""
		if deps.readJobStatus != nil {
			st = deps.readJobStatus(id)
		}
		switch st {
		case "running":
			rep.JobsStillRunning = append(rep.JobsStillRunning, id)
		case "interrupted", "killed":
			rep.JobsInterrupted = append(rep.JobsInterrupted, id)
		case "done", "failed", "timeout":
			rep.JobsFinished = append(rep.JobsFinished, id)
		default:
			if rep.DaemonStopped || !rep.DaemonWasRunning {
				rep.JobsInterrupted = append(rep.JobsInterrupted, id)
			} else {
				rep.JobsStillRunning = append(rep.JobsStillRunning, id)
			}
		}
	}

	// 2. Stop Herdr hc daemon entry and terminal (best-effort).
	if deps.hasHC != nil && deps.hasHC() && deps.runHC != nil {
		if _, err := deps.runHC("kill", MCPDaemonHCName); err == nil {
			rep.MCPHCKilled = true
		}
		if out, err := deps.runHC("kill", termName); err == nil {
			rep.TerminalStopped = true
		} else {
			rep.TerminalNote = strings.TrimSpace(out)
			if rep.TerminalNote == "" {
				rep.TerminalNote = err.Error()
			}
		}
	} else {
		rep.TerminalNote = "hc not installed or not on PATH"
	}

	// 3. Report autostart state without modifying it.
	if deps.autostartState != nil {
		if on, err := deps.autostartState(); err == nil {
			rep.AutostartKnown = true
			rep.AutostartEnabled = on
			if on {
				rep.AutostartNote = i18n.T("提醒：開機自啟（autostart）仍為開啟狀態，設定未變更；下次登入會自動啟動 file MCP daemon（如需關閉請執行 muse autostart off）。")
			} else {
				rep.AutostartNote = i18n.T("開機自啟（autostart）目前為關閉狀態，設定未變更。")
			}
		}
	}

	return rep
}

func formatShutdownReport(rep ShutdownReport) string {
	var b strings.Builder
	switch {
	case rep.DaemonWasRunning && rep.DaemonStopped:
		b.WriteString(i18n.T("file MCP daemon: 已優雅停止\n"))
	case rep.DaemonWasRunning && !rep.DaemonStopped:
		b.WriteString(fmt.Sprintf(i18n.T("file MCP daemon: 停止失敗（%s）\n"), rep.DaemonError))
	default:
		b.WriteString(i18n.T("file MCP daemon: 未在執行\n"))
	}

	if len(rep.JobsRunningBefore) == 0 {
		b.WriteString(i18n.T("背景任務: 無執行中任務\n"))
	} else {
		b.WriteString(fmt.Sprintf(i18n.T("背景任務: 關閉前 %d 筆 · 已中斷/停止 %d 筆 · 已自然結束 %d 筆 · 仍執行中 %d 筆\n"),
			len(rep.JobsRunningBefore), len(rep.JobsInterrupted), len(rep.JobsFinished), len(rep.JobsStillRunning)))
		if len(rep.JobsInterrupted) > 0 {
			b.WriteString("  interrupted: " + strings.Join(rep.JobsInterrupted, ", ") + "\n")
		}
		if len(rep.JobsStillRunning) > 0 {
			b.WriteString("  still_running: " + strings.Join(rep.JobsStillRunning, ", ") + "\n")
		}
	}

	if rep.TerminalStopped {
		b.WriteString(fmt.Sprintf(i18n.T("hc terminal (%s): 已停止\n"), rep.TerminalName))
	} else if rep.TerminalNote != "" {
		b.WriteString(fmt.Sprintf(i18n.T("hc terminal (%s): 未停止（%s）\n"), rep.TerminalName, rep.TerminalNote))
	}
	if rep.MCPHCKilled {
		b.WriteString(fmt.Sprintf(i18n.T("hc daemon (%s): 已停止\n"), MCPDaemonHCName))
	}
	if rep.AutostartNote != "" {
		b.WriteString(rep.AutostartNote + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// CmdShutdown handles `muse shutdown` and `muse stop`.
func CmdShutdown(args []string) int {
	opts := ShutdownOptions{
		TerminalName: "muse",
		Timeout:      8 * time.Second,
	}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--name" && i+1 < len(args):
			opts.TerminalName = args[i+1]
			i++
		case args[i] == "--timeout" && i+1 < len(args):
			secs, err := strconv.Atoi(args[i+1])
			if err != nil || secs <= 0 {
				fmt.Fprintln(os.Stderr, "error: --timeout needs positive seconds")
				return 2
			}
			opts.Timeout = time.Duration(secs) * time.Second
			i++
		case args[i] == "--json":
			opts.JSON = true
		case args[i] == "-h" || args[i] == "--help":
			fmt.Println("usage: muse shutdown|stop [--name <terminal>] [--timeout seconds] [--json]")
			return 0
		default:
			fmt.Fprintln(os.Stderr, "usage: muse shutdown|stop [--name <terminal>] [--timeout seconds] [--json]")
			return 2
		}
	}
	rep := ShutdownAll(opts)
	auditUpdate(fmt.Sprintf("shutdown ok=%v daemon_stopped=%v jobs_before=%d jobs_interrupted=%d term_stopped=%v",
		rep.OK, rep.DaemonStopped, len(rep.JobsRunningBefore), len(rep.JobsInterrupted), rep.TerminalStopped))
	if opts.JSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		fmt.Println(formatShutdownReport(rep))
	}
	if !rep.OK {
		return 1
	}
	return 0
}
