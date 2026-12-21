package main

// Herdr (hc) presence detection for TUI header, welcome block, and
// live agent activity summary. Runs out-of-band via `hc ls` with a
// short timeout so the UI loop never blocks.

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

type hcStatus struct {
	Checked   bool
	Available bool
	Found     bool // a muse terminal exists
	Name      string
	Address   string
	State     string
	Status    string
	Err       string
	Agents    []hcAgent // all terminals, for activity display
}

func (h hcStatus) text(detailed bool) string {
	switch {
	case !h.Checked:
		return tr("hc: 偵測中…")
	case !h.Available:
		if detailed {
			return tr("hc: 未安裝或不在 PATH（Herdr 整合不可用）")
		}
		return tr("hc: 未安裝")
	case h.Err != "":
		if detailed {
			return tr("hc: 偵測失敗（") + h.Err + tr("）")
		}
		return tr("hc: 偵測失敗")
	case h.Found:
		s := "hc: " + h.Name
		if h.Address != "" {
			s += "@" + h.Address
		}
		if h.State != "" {
			s += " " + h.State
		}
		if detailed {
			s += tr("（其他 agent: hc send muse \"...\"）")
		}
		return s
	default:
		if detailed {
			return tr("hc: 已安裝，未找到 muse terminal（hc run --bg --name muse <muse.exe 路徑> terminal）")
		}
		return tr("hc: 無 muse terminal")
	}
}

// parseHCList extracts the muse terminal from `hc ls` JSON.
func parseHCList(out []byte) (hcStatus, error) {
	st := hcStatus{Checked: true, Available: true}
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
			name := strField(mm, "name")
			if name == "" {
				name = strField(mm, "address")
			}
			status := strField(mm, "status")
			if status == "" {
				status = strField(mm, "state")
			}
			if name != "" {
				st.Agents = append(st.Agents, hcAgent{
					Name:    name,
					Address: strField(mm, "address"),
					Status:  status,
				})
			}
		}
	}
	var fallback *hcStatus
	for _, item := range terms {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := strField(m, "name")
		agent := strField(m, "agent")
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
		cand := hcStatus{
			Checked: true, Available: true, Found: true, Agents: st.Agents,
			Name: name, Address: strField(m, "address"),
			State: strField(m, "state"), Status: strField(m, "status"),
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

// detectHCStatus runs `hc ls` with a short timeout. Never blocks
// the UI: call it from a tea.Cmd.
func detectHCStatus() hcStatus {
	path, err := exec.LookPath("hc")
	if err != nil {
		return hcStatus{Checked: true, Available: false}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "ls")
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return hcStatus{Checked: true, Available: true, Err: err.Error()}
	}
	st, err := parseHCList(out)
	if err != nil {
		return hcStatus{Checked: true, Available: true, Err: tr("hc ls 輸出無法解析")}
	}
	return st
}
