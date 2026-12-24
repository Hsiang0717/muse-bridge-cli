package tui

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"muse/internal/config"
)

const keybindingsFileName = "keybindings.yml"

// keybindingSpec defines a rebindable global action with safe default keys.
type keybindingSpec struct {
	ID          string
	DefaultKeys []string
}

var keybindingRegistry = []keybindingSpec{
	{ID: "expand_paste", DefaultKeys: []string{"ctrl+o"}},
	{ID: "draft_stash", DefaultKeys: []string{"ctrl+s"}},
	{ID: "history_search", DefaultKeys: []string{"ctrl+r"}},
	{ID: "external_editor", DefaultKeys: []string{"ctrl+g"}},
	{ID: "command_palette", DefaultKeys: []string{"ctrl+p"}},
	{ID: "sidebar_toggle", DefaultKeys: []string{"ctrl+b"}},
	{ID: "newline", DefaultKeys: []string{"ctrl+j", "alt+enter", "shift+enter"}},
	{ID: "help_shortcuts", DefaultKeys: []string{"f1"}},
	{ID: "approval_cloud", DefaultKeys: []string{"f2"}},
	{ID: "approval_local", DefaultKeys: []string{"f3"}},
	{ID: "jobs_manager", DefaultKeys: []string{"f4"}},
}

// keybindingsConfig maps normalized Bubble Tea key strings to action IDs and
// back, supporting optional overrides from ~/.muse/keybindings.yml.
type keybindingsConfig struct {
	byAction map[string][]string
	byKey    map[string]string
}

func defaultKeybindings() keybindingsConfig {
	cfg := keybindingsConfig{
		byAction: make(map[string][]string, len(keybindingRegistry)),
		byKey:    make(map[string]string, len(keybindingRegistry)+2),
	}
	for _, spec := range keybindingRegistry {
		keys := append([]string(nil), spec.DefaultKeys...)
		cfg.byAction[spec.ID] = keys
		for _, k := range keys {
			cfg.byKey[k] = spec.ID
		}
	}
	return cfg
}

func (m tuiModel) effectiveKeybindings() keybindingsConfig {
	if m.keybindings.byKey == nil || m.keybindings.byAction == nil {
		return defaultKeybindings()
	}
	return m.keybindings
}

func (kb keybindingsConfig) actionFor(key string) string {
	if kb.byKey == nil {
		return ""
	}
	return kb.byKey[strings.ToLower(strings.TrimSpace(key))]
}

func (kb keybindingsConfig) matches(actionID, key string) bool {
	return kb.actionFor(key) == actionID
}

func (kb keybindingsConfig) keysFor(actionID string) []string {
	if kb.byAction != nil {
		if ks, ok := kb.byAction[actionID]; ok && len(ks) > 0 {
			return ks
		}
	}
	for _, spec := range keybindingRegistry {
		if spec.ID == actionID {
			return spec.DefaultKeys
		}
	}
	return nil
}

func (kb keybindingsConfig) display(actionID string) string {
	keys := kb.keysFor(actionID)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, formatKeyLabel(k))
	}
	return strings.Join(parts, " / ")
}

func formatKeyLabel(k string) string {
	k = strings.TrimSpace(k)
	if k == "" {
		return ""
	}
	segs := strings.Split(strings.ToLower(k), "+")
	for i, s := range segs {
		switch s {
		case "ctrl":
			segs[i] = "Ctrl"
		case "alt":
			segs[i] = "Alt"
		case "shift":
			segs[i] = "Shift"
		case "enter":
			segs[i] = "Enter"
		case "pgup":
			segs[i] = "PgUp"
		case "pgdown":
			segs[i] = "PgDn"
		default:
			if strings.HasPrefix(s, "f") && len(s) >= 2 && len(s) <= 3 {
				allDigits := true
				for _, r := range s[1:] {
					if !unicode.IsDigit(r) {
						allDigits = false
						break
					}
				}
				if allDigits {
					segs[i] = "F" + s[1:]
					continue
				}
			}
			rs := []rune(s)
			if len(rs) > 0 {
				rs[0] = unicode.ToUpper(rs[0])
				segs[i] = string(rs)
			}
		}
	}
	return strings.Join(segs, "+")
}

// loadKeybindingsFromHome loads optional <home>/keybindings.yml. Missing file
// silently yields defaults; invalid/conflicting entries are ignored with warnings.
func loadKeybindingsFromHome(home string) (keybindingsConfig, []string) {
	if strings.TrimSpace(home) == "" {
		return defaultKeybindings(), nil
	}
	data, err := os.ReadFile(filepath.Join(home, keybindingsFileName))
	if err != nil {
		return defaultKeybindings(), nil
	}
	return parseKeybindingsYAML(string(data))
}

func loadDefaultKeybindings() (keybindingsConfig, []string) {
	return loadKeybindingsFromHome(config.MuseHomeDir())
}

func parseKeybindingsYAML(src string) (keybindingsConfig, []string) {
	cfg := defaultKeybindings()
	known := make(map[string]bool, len(keybindingRegistry))
	for _, spec := range keybindingRegistry {
		known[spec.ID] = true
	}

	overrides := make(map[string][]string)
	var warnings []string

	for _, rawLine := range strings.Split(src, "\n") {
		line := stripYAMLComment(rawLine)
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			warnings = append(warnings, line)
			continue
		}
		action := strings.ToLower(strings.TrimSpace(line[:colon]))
		val := strings.TrimSpace(line[colon+1:])
		if !known[action] {
			warnings = append(warnings, action)
			continue
		}
		parsed := parseKeyList(val)
		var valid []string
		for _, k := range parsed {
			if !isValidGlobalBindingKey(k) {
				warnings = append(warnings, action+"="+k)
				continue
			}
			valid = append(valid, k)
		}
		if len(valid) == 0 {
			warnings = append(warnings, action)
			continue
		}
		overrides[action] = valid
	}

	if len(overrides) == 0 {
		return cfg, warnings
	}

	// Build candidate map so action swaps (e.g. ctrl+b <-> ctrl+s) succeed cleanly.
	candidate := make(map[string][]string, len(keybindingRegistry))
	for _, spec := range keybindingRegistry {
		if ks, ok := overrides[spec.ID]; ok {
			candidate[spec.ID] = ks
		} else {
			candidate[spec.ID] = append([]string(nil), spec.DefaultKeys...)
		}
	}

	owner := make(map[string]string, len(keybindingRegistry)+2)
	for _, spec := range keybindingRegistry {
		for _, k := range candidate[spec.ID] {
			if prev, taken := owner[k]; taken && prev != spec.ID {
				// Reject conflicting override(s); fall back to defaults cleanly.
				warnings = append(warnings, spec.ID+":"+k)
				return defaultKeybindings(), warnings
			}
			owner[k] = spec.ID
		}
	}

	cfg.byAction = candidate
	cfg.byKey = owner
	return cfg, warnings
}

func stripYAMLComment(line string) string {
	var inSingle, inDouble bool
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return line[:i]
			}
		}
	}
	return line
}

func parseKeyList(val string) []string {
	val = strings.TrimSpace(val)
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		val = val[1 : len(val)-1]
	}
	rawParts := strings.Split(val, ",")
	seen := make(map[string]bool, len(rawParts))
	out := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		k := strings.TrimSpace(p)
		k = strings.Trim(k, `"'`)
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

func isValidGlobalBindingKey(k string) bool {
	if k == "" {
		return false
	}
	switch k {
	case "enter", "esc", "escape", "ctrl+c", "tab", "shift+tab",
		"backspace", "delete", "up", "down", "left", "right",
		"home", "end", "pgup", "pgdown", "space", " ":
		return false
	}
	// Reject bare single-rune keys so overrides never swallow normal typing.
	if len([]rune(k)) == 1 {
		return false
	}
	return true
}
