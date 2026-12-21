package config

// Config lives in ~/.muse/muse-config.json (or $MUSE_HOME): node id, project
// list, and the current project. One exe in a fixed place serves
// every project; /project switches the working scope and the file
// MCP root follows immediately via OnProjectChanged.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"muse/internal/i18n"
)

// OnProjectChanged is invoked by SetProject when the active project switches
// (wired by the caller to sync the file MCP root).
var OnProjectChanged func(path string)

// SessionBinding is a lightweight session reference persisted in config so
// internal/config has zero dependency on the session package.
type SessionBinding struct {
	ID       string
	Title    string
	IsThread bool
}

type Project struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Session bound to this project (side chat), so project work
	// does not pollute the main chat. Empty = not resolved yet.
	SessionID    string `json:"session_id,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

type Config struct {
	NodeID   string    `json:"node_id"`
	VMID     string    `json:"vm_id,omitempty"`
	Projects []Project `json:"projects,omitempty"`
	Current  string    `json:"current,omitempty"` // current project path
	// Legacy alias from the old split model (TUI session vs herdr
	// terminal session). A session is an agent instance, not a
	// channel: TUI and hc terminal share the project's default
	// session, and /session new creates sub-agent instances. The
	// herdr fields are kept (never deleted) as an alias of the
	// unified project session; see UnifyLegacyHerdrSession.
	HerdrSessionID    string `json:"herdr_session_id,omitempty"`
	HerdrSessionTitle string `json:"herdr_session_title,omitempty"`
	// CopyOnRelease copies a mouse text selection when the button
	// is released (mainstream terminal behavior). Nil = true.
	CopyOnRelease *bool `json:"copy_on_release,omitempty"`
	// MessagePrefix restores the legacy "[project: <path>]" (and
	// "[via hc]") lines prepended to every outgoing message.
	// Default false: the session is already project-bound, so the
	// path was redundant clutter in every surface.
	MessagePrefix bool `json:"message_prefix,omitempty"`
	// AgentsInjected records, per session id ("main" for the main
	// chat), the fingerprint of the AGENTS.md instruction set
	// already injected into that session, so standing instructions
	// are sent once per session and re-sent when files change.
	AgentsInjected map[string]string `json:"agents_injected,omitempty"`
	// Lang persists the preferred TUI language ("zh-TW" or "en").
	Lang string `json:"lang,omitempty"`
}

func SaveLangConfig(lang string) {
	_ = LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfgVal == nil {
		return
	}
	cfgVal.Lang = lang
	saveConfigLocked()
}

// MessagePrefix reports whether outgoing messages carry the
// legacy [project: ...] / [via hc] prefix lines. Default false;
// set "message_prefix": true in muse-config.json to restore them.
func MessagePrefix() bool { return LoadConfig().MessagePrefix }

// CopyOnRelease reports whether releasing a mouse selection copies
// it automatically. Default true; set "copy_on_release": false in
// muse-config.json to copy only via Ctrl+C / Ctrl+Shift+C.
func CopyOnRelease() bool {
	cfg := LoadConfig()
	return cfg.CopyOnRelease == nil || *cfg.CopyOnRelease
}

var (
	cfgMu      sync.Mutex
	cfgVal     *Config
	cfgModTime time.Time

	cfgPathMu          sync.RWMutex
	configPathOverride string
)

func ConfigPath() string {
	cfgPathMu.RLock()
	override := configPathOverride
	cfgPathMu.RUnlock()
	if override != "" {
		return override
	}
	return filepath.Join(MuseHomeDir(), "muse-config.json")
}

func SetConfigPathOverride(path string) (prev string) {
	cfgPathMu.Lock()
	prev = configPathOverride
	configPathOverride = path
	cfgPathMu.Unlock()
	return prev
}

// SwapStateForTest replaces the in-memory config cache and modTime for tests,
// returning a restore function.
func SwapStateForTest(val *Config, modTime time.Time) (restore func()) {
	cfgMu.Lock()
	oldVal, oldMod := cfgVal, cfgModTime
	cfgVal, cfgModTime = val, modTime
	cfgMu.Unlock()
	return func() {
		cfgMu.Lock()
		cfgVal, cfgModTime = oldVal, oldMod
		cfgMu.Unlock()
	}
}

// MutateForTest runs fn with exclusive access to the in-memory config cache.
func MutateForTest(fn func(*Config)) {
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfgVal != nil {
		fn(cfgVal)
	}
}

// SaveForTest persists the current in-memory config cache via saveConfigLocked.
func SaveForTest() {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	saveConfigLocked()
}

// SaveAgentsInjected persists intentional AgentsInjected overrides after
// merging any concurrent disk updates.
func SaveAgentsInjected(override map[string]string) {
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	saveConfigLockedWithAgents(override)
}

func LoadConfig() Config {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfgVal != nil {
		return *cfgVal
	}
	cfg := Config{}
	if b, err := os.ReadFile(ConfigPath()); err == nil {
		json.Unmarshal(b, &cfg)
	}
	if cfg.NodeID == "" {
		if v := os.Getenv("MUSE_NODE_ID"); v != "" {
			cfg.NodeID = v
		} else {
			buf := make([]byte, 8)
			rand.Read(buf)
			cfg.NodeID = hex.EncodeToString(buf)
		}
	}
	if v := os.Getenv("MUSE_VM_ID"); v != "" {
		cfg.VMID = v
	}
	if cfg.Current == "" {
		cfg.Current = ExeDir()
	}
	UnifyLegacyHerdrSession(&cfg)
	cfgVal = &cfg
	if info, err := os.Stat(ConfigPath()); err == nil {
		cfgModTime = info.ModTime()
	}
	saveConfigLocked()
	return cfg
}

// mergeDiskConfigLocked merges changes written by another muse
// instance (e.g. TUI + Herdr running side by side) before saving.
func mergeDiskConfigLocked() {
	if cfgVal == nil {
		return
	}
	p := ConfigPath()
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var disk Config
	if err := json.Unmarshal(b, &disk); err != nil {
		return
	}
	// AgentsInjected: the disk record is the shared truth and
	// always wins, regardless of mtime. A long-running process
	// (TUI / hc terminal / daemon) may hold a stale fingerprint
	// or "" tombstone from before another process marked or
	// cleared the session; letting memory win on an unrelated
	// save clobbers the mark (next message re-injects the whole
	// AGENTS.md block) or resurrects a cleared one (/agents
	// reload lost). The only intentional override is the
	// mark/clear itself, applied after this merge by
	// saveConfigLockedWithAgents.
	if disk.AgentsInjected != nil {
		merged := make(map[string]string, len(disk.AgentsInjected))
		for k, v := range disk.AgentsInjected {
			merged[k] = v
		}
		cfgVal.AgentsInjected = merged
	}
	info, err := os.Stat(p)
	if err != nil || !info.ModTime().After(cfgModTime) {
		return
	}
	if cfgVal.HerdrSessionID == "" && disk.HerdrSessionID != "" {
		cfgVal.HerdrSessionID = disk.HerdrSessionID
		cfgVal.HerdrSessionTitle = disk.HerdrSessionTitle
	}
	if cfgVal.CopyOnRelease == nil && disk.CopyOnRelease != nil {
		cfgVal.CopyOnRelease = disk.CopyOnRelease
	}
	if disk.MessagePrefix {
		cfgVal.MessagePrefix = true
	}
	defer UnifyLegacyHerdrSession(cfgVal)
	known := map[string]int{}
	for i, pr := range cfgVal.Projects {
		known[pr.Path] = i
	}
	for _, dp := range disk.Projects {
		if idx, ok := known[dp.Path]; ok {
			if cfgVal.Projects[idx].SessionID == "" && dp.SessionID != "" {
				cfgVal.Projects[idx].SessionID = dp.SessionID
				cfgVal.Projects[idx].SessionTitle = dp.SessionTitle
			}
		} else {
			cfgVal.Projects = append(cfgVal.Projects, dp)
			known[dp.Path] = len(cfgVal.Projects) - 1
		}
	}
}

func saveConfigLocked() { saveConfigLockedWithAgents(nil) }

// saveConfigLockedWithAgents saves after merging the disk config,
// then applies agentsOverride: the one intentional AgentsInjected
// change (mark/clear) that must win over the disk record merged
// in. Plain saves pass nil and preserve the disk record as-is.
func saveConfigLockedWithAgents(agentsOverride map[string]string) {
	if cfgVal == nil {
		return
	}
	mergeDiskConfigLocked()
	if len(agentsOverride) > 0 {
		if cfgVal.AgentsInjected == nil {
			cfgVal.AgentsInjected = map[string]string{}
		}
		for k, v := range agentsOverride {
			cfgVal.AgentsInjected[k] = v
		}
	}
	b, err := json.MarshalIndent(cfgVal, "", "  ")
	if err != nil {
		return
	}
	data := append(b, '\n')
	p := ConfigPath()
	dir := filepath.Dir(p)
	_ = os.MkdirAll(dir, 0o700)
	if tmp, err := os.CreateTemp(dir, ".muse-config-*.tmp"); err == nil {
		tmpName := tmp.Name()
		_, werr := tmp.Write(data)
		cerr := tmp.Close()
		if werr == nil && cerr == nil {
			_ = os.Chmod(tmpName, 0o600)
			if rerr := os.Rename(tmpName, p); rerr == nil {
				if info, serr := os.Stat(p); serr == nil {
					cfgModTime = info.ModTime()
				}
				return
			}
		}
		_ = os.Remove(tmpName)
	}
	if os.WriteFile(p, data, 0o600) == nil {
		if info, serr := os.Stat(p); serr == nil {
			cfgModTime = info.ModTime()
		}
	}
}

// CurrentProject returns the active project path.
func CurrentProject() string { return LoadConfig().Current }

// SetProject adds (if new) and switches to a project by path or by
// known name. Returns the resolved absolute path. The file MCP root
// follows immediately when OnProjectChanged is wired.
func SetProject(pathOrName string) (string, error) {
	LoadConfig() // ensure cfgVal initialized
	cfgMu.Lock()
	// Known name?
	for _, p := range cfgVal.Projects {
		if strings.EqualFold(p.Name, pathOrName) {
			cfgVal.Current = p.Path
			saveConfigLocked()
			onChanged := OnProjectChanged
			selected := p.Path
			cfgMu.Unlock()
			if onChanged != nil {
				onChanged(selected)
			}
			return selected, nil
		}
	}
	abs, err := filepath.Abs(pathOrName)
	if err != nil {
		cfgMu.Unlock()
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		cfgMu.Unlock()
		return "", fmt.Errorf(i18n.T("專案路徑不存在: %s"), abs)
	}
	if !info.IsDir() {
		cfgMu.Unlock()
		return "", fmt.Errorf(i18n.T("專案路徑不是資料夾: %s"), abs)
	}
	found := false
	for _, p := range cfgVal.Projects {
		if p.Path == abs {
			found = true
		}
	}
	if !found {
		cfgVal.Projects = append(cfgVal.Projects, Project{Name: filepath.Base(abs), Path: abs})
	}
	cfgVal.Current = abs
	saveConfigLocked()
	onChanged := OnProjectChanged
	cfgMu.Unlock()
	if onChanged != nil {
		onChanged(abs)
	}
	return abs, nil
}

func ListProjects() ([]Project, string) {
	cfg := LoadConfig()
	return cfg.Projects, cfg.Current
}

// FreshProjects merges any on-disk config updates written by other
// muse processes before returning the project whitelist and current
// project. Used by the long-running `muse serve` daemon.
func FreshProjects() ([]Project, string) {
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	mergeDiskConfigLocked()
	out := make([]Project, len(cfgVal.Projects))
	copy(out, cfgVal.Projects)
	return out, cfgVal.Current
}

// ResolveOrRegisterProject resolves a project by registered name or
// directory path and adds it to cfg.Projects if new, WITHOUT changing
// cfg.Current or global serveRoot. Used by `muse terminal --project`.
func ResolveOrRegisterProject(pathOrName string) (string, error) {
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	mergeDiskConfigLocked()
	for _, p := range cfgVal.Projects {
		if strings.EqualFold(p.Name, pathOrName) {
			return p.Path, nil
		}
	}
	abs, err := filepath.Abs(pathOrName)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf(i18n.T("專案路徑不存在: %s"), abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf(i18n.T("專案路徑不是資料夾: %s"), abs)
	}
	found := false
	for _, p := range cfgVal.Projects {
		if SamePath(p.Path, abs) {
			found = true
			abs = p.Path
			break
		}
	}
	if !found {
		cfgVal.Projects = append(cfgVal.Projects, Project{Name: filepath.Base(abs), Path: abs})
		saveConfigLocked()
	}
	return abs, nil
}

// ProjectSession returns the session bound to a project path.
func ProjectSession(path string) (id, title string, ok bool) {
	cfg := LoadConfig()
	for _, p := range cfg.Projects {
		if SamePath(p.Path, path) && p.SessionID != "" {
			return p.SessionID, p.SessionTitle, true
		}
	}
	return "", "", false
}

// FreshProjectSession merges any on-disk config updates before looking up the
// session bound to path. Used by long-lived processes such as `muse serve`.
func FreshProjectSession(path string) (id, title string, ok bool) {
	projects, _ := FreshProjects()
	for _, p := range projects {
		if SamePath(p.Path, path) && p.SessionID != "" {
			return p.SessionID, p.SessionTitle, true
		}
	}
	return "", "", false
}

// SetProjectSession binds a session to a project and persists it.
func SetProjectSession(path string, s SessionBinding) {
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	found := false
	for i := range cfgVal.Projects {
		if cfgVal.Projects[i].Path == path {
			cfgVal.Projects[i].SessionID = s.ID
			cfgVal.Projects[i].SessionTitle = s.Title
			found = true
		}
	}
	if path == cfgVal.Current && s.ID != "" {
		// Keep the legacy herdr alias pointing at the unified
		// project session.
		cfgVal.HerdrSessionID = s.ID
		cfgVal.HerdrSessionTitle = s.Title
	}
	if !found {
		cfgVal.Projects = append(cfgVal.Projects, Project{
			Name: filepath.Base(path), Path: path,
			SessionID: s.ID, SessionTitle: s.Title,
		})
	}
	saveConfigLocked()
}

func HerdrSession() (id, title string, ok bool) {
	cfg := LoadConfig()
	return cfg.HerdrSessionID, cfg.HerdrSessionTitle, cfg.HerdrSessionID != ""
}

// SetHerdrSession records the legacy alias and, under the unified
// model, binds the same session as the current project's default.
func SetHerdrSession(s SessionBinding) {
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	cfgVal.HerdrSessionID = s.ID
	cfgVal.HerdrSessionTitle = s.Title
	if s.ID != "" {
		bindProjectSessionLocked(cfgVal.Current, s)
	}
	saveConfigLocked()
}

// bindProjectSessionLocked binds s to the project at path, creating
// the project entry if needed. Caller holds cfgMu.
func bindProjectSessionLocked(path string, s SessionBinding) {
	for i := range cfgVal.Projects {
		if cfgVal.Projects[i].Path == path {
			cfgVal.Projects[i].SessionID = s.ID
			cfgVal.Projects[i].SessionTitle = s.Title
			return
		}
	}
	cfgVal.Projects = append(cfgVal.Projects, Project{
		Name: filepath.Base(path), Path: path,
		SessionID: s.ID, SessionTitle: s.Title,
	})
}

// UnifyLegacyHerdrSession migrates the old split model: if a herdr
// terminal session was stored separately, the current project adopts
// it as its default session when it has none of its own (project
// session wins when both exist). The herdr fields stay as a legacy
// alias; the server-side session is never deleted. Idempotent.
func UnifyLegacyHerdrSession(cfg *Config) {
	if cfg.HerdrSessionID == "" || cfg.Current == "" {
		return
	}
	for i := range cfg.Projects {
		if cfg.Projects[i].Path == cfg.Current {
			if cfg.Projects[i].SessionID == "" {
				cfg.Projects[i].SessionID = cfg.HerdrSessionID
				cfg.Projects[i].SessionTitle = cfg.HerdrSessionTitle
			}
			return
		}
	}
	cfg.Projects = append(cfg.Projects, Project{
		Name: filepath.Base(cfg.Current), Path: cfg.Current,
		SessionID: cfg.HerdrSessionID, SessionTitle: cfg.HerdrSessionTitle,
	})
}

// SessionConfigBinding finds every config slot (project sessions,
// herdr session) bound to id, returning a stored title and a persist
// func that rebinds those same slots to a replacement session.
func SessionConfigBinding(id string) (title string, persist func(SessionBinding), found bool) {
	cfg := LoadConfig()
	var paths []string
	for _, p := range cfg.Projects {
		if p.SessionID == id && id != "" {
			paths = append(paths, p.Path)
			if title == "" {
				title = p.SessionTitle
			}
		}
	}
	herdr := id != "" && cfg.HerdrSessionID == id
	if herdr && title == "" {
		title = cfg.HerdrSessionTitle
	}
	if len(paths) == 0 && !herdr {
		return "", nil, false
	}
	return title, func(s SessionBinding) {
		for _, path := range paths {
			SetProjectSession(path, s)
		}
		if herdr {
			SetHerdrSession(s)
		}
	}, true
}

// ClearSessionConfigBinding drops a stale session id from every
// config slot that references it (titles are kept for recreation).
func ClearSessionConfigBinding(id string) {
	if id == "" {
		return
	}
	LoadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	for i := range cfgVal.Projects {
		if cfgVal.Projects[i].SessionID == id {
			cfgVal.Projects[i].SessionID = ""
		}
	}
	if cfgVal.HerdrSessionID == id {
		cfgVal.HerdrSessionID = ""
	}
	saveConfigLocked()
}

// DefaultProjectSessionTitle names a project's default agent
// instance, shared by the TUI and the hc terminal.
func DefaultProjectSessionTitle(path string) string {
	return "muse: " + filepath.Base(path)
}
