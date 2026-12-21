package protocol

// Real gateway approvals (sentinel service). Pending requests
// arrive as approvals.* subscribe events (tui_events.go); the
// picker shows the server-defined decision_options and decides
// via egress.approval.decide.
// Semantics: Esc closes the picker without deciding (F2 reopens),
// options and scopes come from the server, expired requests vanish,
// a changed request (message_revision) must be re-reviewed.

import (
	"fmt"
	"strings"
	"time"

	"muse/internal/i18n"
)

type ApprovalOption struct {
	Kind  string // decision value to send
	Label string // button label
	Scope string // always_scope, when present
}

type Approval struct {
	ID       string
	Title    string
	Detail   string
	Options  []ApprovalOption
	Revision any // message_revision, echoed as expected_message_revision
	Expires  int64
}

// ParseApprovals extracts pending, unexpired approvals from an
// egress.approvals response. Newest row wins per id.
func ParseApprovals(d map[string]any, nowMs int64) []Approval {
	rows, _ := d["pending_approvals"].([]any)
	if rows == nil {
		rows, _ = d["pending"].([]any)
	}
	byID := map[string]Approval{}
	var order []string
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if status, _ := row["status"].(string); status != "" && status != "pending" {
			continue
		}
		id, _ := row["approval_id"].(string)
		if id == "" {
			continue
		}
		var expires int64
		if v, ok := row["request_expires_at_ms"].(float64); ok {
			expires = int64(v)
		}
		if expires > 0 && expires < nowMs {
			continue
		}
		a := Approval{ID: id, Expires: expires, Revision: row["message_revision"]}
		display, _ := row["display"].(map[string]any)
		for _, k := range []string{"action_description", "action_label", "display_name"} {
			if t, ok := display[k].(string); ok && t != "" {
				a.Title = t
				break
			}
		}
		if a.Title == "" {
			a.Title = i18n.T("核准請求")
		}
		var details []string
		for _, k := range []string{"short_explanation", "purpose_summary", "scope_summary"} {
			if t, ok := display[k].(string); ok && t != "" {
				details = append(details, t)
			}
		}
		if q, ok := display["permission_question"].(map[string]any); ok {
			if t, ok := q["text"].(string); ok && t != "" {
				details = append(details, t)
			}
		}
		a.Detail = strings.Join(details, "\n")
		if opts, ok := row["decision_options"].([]any); ok {
			for _, rawOpt := range opts {
				switch opt := rawOpt.(type) {
				case string:
					a.Options = append(a.Options, ApprovalOption{Kind: opt, Label: opt})
				case map[string]any:
					o := ApprovalOption{}
					o.Kind, _ = opt["kind"].(string)
					o.Label, _ = opt["label_text"].(string)
					if label, ok := opt["label"].(map[string]any); ok {
						if o.Kind == "" {
							o.Kind, _ = label["kind"].(string)
						}
						o.Scope, _ = label["scope"].(string)
					}
					if o.Label == "" {
						o.Label = o.Kind
					}
					if o.Kind != "" {
						a.Options = append(a.Options, o)
					}
				}
			}
		}
		if _, seen := byID[id]; !seen {
			order = append(order, id)
		}
		byID[id] = a
	}
	out := make([]Approval, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

func (g *Gateway) FetchApprovals() ([]Approval, error) {
	d, err := g.CallJSON("egress.approvals", nil, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return ParseApprovals(d, time.Now().UnixMilli()), nil
}

func (g *Gateway) DecideApproval(a Approval, opt ApprovalOption) error {
	body := map[string]any{
		"approval_id":          a.ID,
		"decision":             opt.Kind,
		"notification_channel": "ui",
	}
	if a.Revision != nil {
		body["expected_message_revision"] = a.Revision
	}
	if opt.Scope != "" {
		body["always_scope"] = opt.Scope
		body["allow_always_scope"] = opt.Scope
	}
	_, err := g.CallJSONPath("egress.approval.decide",
		map[string]any{"approval_id": a.ID}, body, 15*time.Second)
	if err != nil {
		return fmt.Errorf("decide: %w", err)
	}
	return nil
}
