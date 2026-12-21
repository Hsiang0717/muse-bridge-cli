package session

// Herdr (hc) native integration:
//   - OSC 7501 status reports so Herdr tracks muse as an agent
//     (idle/working/done/blocked/error) and `hc wait muse` works.
//   - HC_TERMINAL_ID injection for herdr.hc calls so messages Muse
//     sends to other agents carry the <hc from="tXX muse"> tag
//     instead of looking like user input.
//   - Foreground info attached to `hc send` results (warn, never
//     block): the caller sees what program actually received it.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/protocol"
)

// OSC7501Sequence builds the Herdr status report. kind is only used
// for blocked (e.g. "permission" while waiting for approval).
func OSC7501Sequence(state, kind string) string {
	s := "\x1b]7501;state=" + state + ":app=muse"
	if kind != "" {
		s += ":kind=" + kind
	}
	return s + "\x1b\\"
}

// StatusReporter writes OSC 7501 reports, deduping repeats.
type StatusReporter struct {
	mu   sync.Mutex
	w    io.Writer
	last string
}

func NewStatusReporter(w io.Writer) *StatusReporter {
	return &StatusReporter{w: w}
}

func (r *StatusReporter) Report(state, kind string) {
	seq := OSC7501Sequence(state, kind)
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq == r.last {
		return
	}
	r.last = seq
	fmt.Fprint(r.w, seq)
}

var stdoutStatus = &StatusReporter{w: os.Stdout}

// ReportHerdrStatus emits an OSC 7501 report on stdout when it is a
// real terminal (a Herdr pty). Piped output stays clean.
func ReportHerdrStatus(state, kind string) {
	if config.IsTerminal(os.Stdout) {
		stdoutStatus.Report(state, kind)
	}
}

// --- HC_TERMINAL_ID injection ---

var (
	hcTerminalIDMu    sync.Mutex
	hcTerminalIDCache string
	hcTerminalIDAt    time.Time
)

// MuseTerminalID resolves the muse hc terminal address: the
// HC_TERMINAL_ID env var when this process runs inside Herdr,
// otherwise `hc ls` lookup of the terminal named "muse" (cached).
func MuseTerminalID() string {
	if id := os.Getenv("HC_TERMINAL_ID"); id != "" {
		return id
	}
	hcTerminalIDMu.Lock()
	defer hcTerminalIDMu.Unlock()
	if hcTerminalIDCache != "" && time.Since(hcTerminalIDAt) < 30*time.Second {
		return hcTerminalIDCache
	}
	st := DetectHCStatus()
	if st.Found && st.Address != "" {
		hcTerminalIDCache = st.Address
		hcTerminalIDAt = time.Now()
		return st.Address
	}
	return ""
}

// HCEnv returns base env with HC_TERMINAL_ID set to id (replacing
// any existing entry). Empty id leaves base unchanged.
func HCEnv(base []string, id string) []string {
	if id == "" {
		return base
	}
	out := make([]string, 0, len(base)+1)
	for _, e := range base {
		if strings.HasPrefix(e, "HC_TERMINAL_ID=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "HC_TERMINAL_ID="+id)
}

// --- send foreground info (warn, never block) ---

// ParseHCSendTarget extracts the target terminal from hc send args,
// skipping boolean flags like --wait/--force. "" if not a send.
func ParseHCSendTarget(argv []string) string {
	if len(argv) == 0 || argv[0] != "send" {
		return ""
	}
	for _, a := range argv[1:] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

// FormatHCForeground renders one info line from `hc get` JSON:
// foreground program name, terminal state, agent status.
func FormatHCForeground(getJSON []byte) string {
	var m map[string]any
	if err := json.Unmarshal(getJSON, &m); err != nil {
		return i18n.T("[hc-target] foreground unknown (hc get 輸出無法解析)")
	}
	fg, _ := m["foreground"].(map[string]any)
	name := protocol.StrField(fg, "name")
	if name == "" {
		name = "unknown"
	}
	state := protocol.StrField(m, "state")
	status := ""
	if st, ok := m["status"].(map[string]any); ok {
		status = protocol.StrField(st, "state")
		if app := protocol.StrField(st, "app"); app != "" && status != "" {
			status = app + "/" + status
		}
	}
	if status == "" {
		status = "none"
	}
	return fmt.Sprintf("[hc-target] foreground=%s state=%s status=%s", name, state, status)
}

// HCTargetInfo runs `hc get <target>` and formats the foreground
// line. Any failure becomes a note; sending proceeds regardless.
func HCTargetInfo(target string, env []string) string {
	path, err := exec.LookPath("hc")
	if err != nil {
		return i18n.T("[hc-target] foreground unknown (hc 未安裝)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "get", target)
	config.HideCmdWindow(cmd)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return "[hc-target] foreground unknown (hc get " + target + i18n.T(" 失敗)")
	}
	return FormatHCForeground(out)
}
