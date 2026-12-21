package session

// Herdr (hc) presence detection for TUI header, welcome block, and
// live agent activity summary. Runs out-of-band via `hc ls` with a
// short timeout so the UI loop never blocks.

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/protocol"
)

type HCAgent struct {
	Name    string
	Address string
	Status  string // idle/working/blocked/done or state fallback
}

// AgentsSummary renders "t87:working · muse:live" compactly.
func AgentsSummary(agents []HCAgent) string {
	if len(agents) == 0 {
		return ""
	}
	parts := make([]string, 0, len(agents))
	for _, a := range agents {
		s := a.Name
		if a.Status != "" {
			s += ":" + a.Status
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " · ")
}

type HCStatus struct {
	Checked   bool
	Available bool
	Found     bool // a muse terminal exists
	Name      string
	Address   string
	State     string
	Status    string
	Err       string
	Agents    []HCAgent // all terminals, for activity display
}

func (h HCStatus) Text(detailed bool) string {
	switch {
	case !h.Checked:
		return i18n.T("hc: 偵測中…")
	case !h.Available:
		if detailed {
			return i18n.T("hc: 未安裝或不在 PATH（Herdr 整合不可用）")
		}
		return i18n.T("hc: 未安裝")
	case h.Err != "":
		if detailed {
			return i18n.T("hc: 偵測失敗（") + h.Err + i18n.T("）")
		}
		return i18n.T("hc: 偵測失敗")
	case h.Found:
		s := "hc: " + h.Name
		if h.Address != "" {
			s += "@" + h.Address
		}
		if h.State != "" {
			s += " " + h.State
		}
		if detailed {
			s += i18n.T("（其他 agent: hc send muse \"...\"）")
		}
		return s
	default:
		if detailed {
			return i18n.T("hc: 已安裝，未找到 muse terminal（hc run --bg --name muse <muse.exe 路徑> terminal）")
		}
		return i18n.T("hc: 無 muse terminal")
	}
}

// ParseHCList extracts the muse terminal from `hc ls` JSON.
func ParseHCList(out []byte) (HCStatus, error) {
	st := HCStatus{Checked: true, Available: true}
	var root any
	if err := json.Unmarshal(out, &root); err != nil {
		return st, err
	}
	var terms []any
	switch v := root.(type) {
	case map[string]any:
		terms, _ = v["terminals"].([]any)
	case []any:
		terms = v
	}
	// Collect every terminal first: the muse search below may
	// return early on a live muse terminal.
	for _, item := range terms {
		if mm, ok := item.(map[string]any); ok {
			name := protocol.StrField(mm, "name")
			if name == "" {
				name = protocol.StrField(mm, "address")
			}
			status := protocol.StrField(mm, "status")
			if status == "" {
				status = protocol.StrField(mm, "state")
			}
			if name != "" {
				st.Agents = append(st.Agents, HCAgent{
					Name:    name,
					Address: protocol.StrField(mm, "address"),
					Status:  status,
				})
			}
		}
	}
	var fallback *HCStatus
	for _, item := range terms {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := protocol.StrField(m, "name")
		agent := protocol.StrField(m, "agent")
		argv := ""
		if raw, ok := m["argv"].([]any); ok {
			parts := make([]string, 0, len(raw))
			for _, a := range raw {
				if s, ok := a.(string); ok {
					parts = append(parts, s)
				}
			}
			argv = strings.Join(parts, " ")
		}
		isMuse := name == "muse" ||
			(strings.Contains(strings.ToLower(agent+argv), "muse") &&
				strings.Contains(strings.ToLower(agent+argv), "terminal"))
		if !isMuse {
			continue
		}
		cand := HCStatus{
			Checked: true, Available: true, Found: true, Agents: st.Agents,
			Name: name, Address: protocol.StrField(m, "address"),
			State: protocol.StrField(m, "state"), Status: protocol.StrField(m, "status"),
		}
		if cand.Name == "" {
			cand.Name = "muse"
		}
		if cand.State == "live" {
			return cand, nil
		}
		if fallback == nil {
			c := cand
			fallback = &c
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	return st, nil
}

// DetectHCStatus runs `hc ls` with a short timeout. Never blocks
// the UI: call it from a background goroutine or tea.Cmd.
func DetectHCStatus() HCStatus {
	path, err := exec.LookPath("hc")
	if err != nil {
		return HCStatus{Checked: true, Available: false}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "ls")
	config.HideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return HCStatus{Checked: true, Available: true, Err: err.Error()}
	}
	st, err := ParseHCList(out)
	if err != nil {
		return HCStatus{Checked: true, Available: true, Err: i18n.T("hc ls 輸出無法解析")}
	}
	return st
}
