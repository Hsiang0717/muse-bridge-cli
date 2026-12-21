package main

// Config lives next to muse.exe (muse-config.json): node id, project
// list, and the current project. One exe in a fixed place serves
// every project; /project switches the working scope and the file
// MCP root follows immediately.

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
)

type project struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// Session bound to this project (side chat), so project work
	// does not pollute the main chat. Empty = not resolved yet.
	SessionID    string `json:"session_id,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

type config struct {
	NodeID   string    `json:"node_id"`
	VMID     string    `json:"vm_id,omitempty"`
	Projects []project `json:"projects,omitempty"`
	Current  string    `json:"current,omitempty"` // current project path
	// Legacy alias from the old split model (TUI session vs herdr
	// terminal session). A session is an agent instance, not a
	// channel: TUI and hc terminal share the project's default
	// session, and /session new creates sub-agent instances. The
	// herdr fields are kept (never deleted) as an alias of the
	// unified project session; see unifyLegacyHerdrSession.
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

func saveLangConfig(lang string) {
	_ = loadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfgVal == nil {
		return
	}
	cfgVal.Lang = lang
	saveConfigLocked()
}

// copyOnRelease reports whether releasing a mouse selection copies
// it automatically. Default true; set "copy_on_release": false in
// muse-config.json to copy only via Ctrl+C / Ctrl+Shift+C.
// messagePrefix reports whether outgoing messages carry the
// legacy [project: ...] / [via hc] prefix lines. Default false;
// set "message_prefix": true in muse-config.json to restore them.
func messagePrefix() bool { return loadConfig().MessagePrefix }

func copyOnRelease() bool {
	cfg := loadConfig()
	return cfg.CopyOnRelease == nil || *cfg.CopyOnRelease
}

var (
	cfgMu      sync.Mutex
	cfgVal     *config
	cfgModTime time.Time

	cfgPathMu          sync.RWMutex
	configPathOverride string
)

func configPath() string {
	cfgPathMu.RLock()
	override := configPathOverride
	cfgPathMu.RUnlock()
	if override != "" {
		return override
	}
	return filepath.Join(museHomeDir(), "muse-config.json")
}

func setConfigPathOverride(path string) (prev string) {
	cfgPathMu.Lock()
	prev = configPathOverride
	configPathOverride = path
	cfgPathMu.Unlock()
	return prev
}

func loadConfig() config {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if cfgVal != nil {
		return *cfgVal
	}
	cfg := config{}
	if b, err := os.ReadFile(configPath()); err == nil {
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
		cfg.Current = exeDir()
	}
	unifyLegacyHerdrSession(&cfg)
	cfgVal = &cfg
	if info, err := os.Stat(configPath()); err == nil {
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
	p := configPath()
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var disk config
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
	defer unifyLegacyHerdrSession(cfgVal)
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
	p := configPath()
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

// currentProject returns the active project path.
func currentProject() string { return loadConfig().Current }

// setProject adds (if new) and switches to a project by path or by
// known name. Returns the resolved absolute path. The file MCP root
// follows immediately when the server is running.
func setProject(pathOrName string) (string, error) {
	loadConfig() // ensure cfgVal initialized
	cfgMu.Lock()
	defer cfgMu.Unlock()
	// Known name?
	for _, p := range cfgVal.Projects {
		if strings.EqualFold(p.Name, pathOrName) {
			cfgVal.Current = p.Path
			saveConfigLocked()
			syncServeRoot(p.Path)
			return p.Path, nil
		}
	}
	abs, err := filepath.Abs(pathOrName)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf(tr("專案路徑不存在: %s"), abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf(tr("專案路徑不是資料夾: %s"), abs)
	}
	found := false
	for _, p := range cfgVal.Projects {
		if p.Path == abs {
			found = true
		}
	}
	if !found {
		cfgVal.Projects = append(cfgVal.Projects, project{Name: filepath.Base(abs), Path: abs})
	}
	cfgVal.Current = abs
	saveConfigLocked()
	syncServeRoot(abs)
	return abs, nil
}

func listProjects() ([]project, string) {
	cfg := loadConfig()
	return cfg.Projects, cfg.Current
}

// freshProjects merges any on-disk config updates written by other
// muse processes before returning the project whitelist and current
// project. Used by the long-running `muse serve` daemon.
func freshProjects() ([]project, string) {
	loadConfig()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	mergeDiskConfigLocked()
	out := make([]project, len(cfgVal.Projects))
	copy(out, cfgVal.Projects)
	return out, cfgVal.Current
}

// resolveOrRegisterProject resolves a project by registered name or
// directory path and adds it to cfg.Projects if new, WITHOUT changing
// cfg.Current or global serveRoot. Used by `muse terminal --project`.
func resolveOrRegisterProject(pathOrName string) (string, error) {
	loadConfig()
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
		return "", fmt.Errorf(tr("專案路徑不存在: %s"), abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf(tr("專案路徑不是資料夾: %s"), abs)
	}
	found := false
	for _, p := range cfgVal.Projects {
		if samePath(p.Path, abs) {
			found = true
			abs = p.Path
			break
		}
	}
	if !found {
		cfgVal.Projects = append(cfgVal.Projects, project{Name: filepath.Base(abs), Path: abs})
		saveConfigLocked()
	}
	return abs, nil
}

// projectSession returns the session bound to a project path.
func projectSession(path string) (id, title string, ok bool) {
	cfg := loadConfig()
	for _, p := range cfg.Projects {
		if samePath(p.Path, path) && p.SessionID != "" {
			return p.SessionID, p.SessionTitle, true
		}
	}
	return "", "", false
}

// freshProjectSession merges any on-disk config updates before looking up the
// session bound to path. Used by long-lived processes such as `muse serve`.
func freshProjectSession(path string) (id, title string, ok bool) {
	projects, _ := freshProjects()
	for _, p := range projects {
		if samePath(p.Path, path) && p.SessionID != "" {
			return p.SessionID, p.SessionTitle, true
		}
	}
	return "", "", false
}

// setProjectSession binds a session to a project and persists it.
func setProjectSession(path string, s session) {
	loadConfig()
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
		cfgVal.Projects = append(cfgVal.Projects, project{
			Name: filepath.Base(path), Path: path,
			SessionID: s.ID, SessionTitle: s.Title,
		})
	}
	saveConfigLocked()
}

func herdrSession() (id, title string, ok bool) {
	cfg := loadConfig()
	return cfg.HerdrSessionID, cfg.HerdrSessionTitle, cfg.HerdrSessionID != ""
}

// setHerdrSession records the legacy alias and, under the unified
// model, binds the same session as the current project's default.
func setHerdrSession(s session) {
	loadConfig()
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
func bindProjectSessionLocked(path string, s session) {
	for i := range cfgVal.Projects {
		if cfgVal.Projects[i].Path == path {
			cfgVal.Projects[i].SessionID = s.ID
			cfgVal.Projects[i].SessionTitle = s.Title
			return
		}
	}
	cfgVal.Projects = append(cfgVal.Projects, project{
		Name: filepath.Base(path), Path: path,
		SessionID: s.ID, SessionTitle: s.Title,
	})
}

// unifyLegacyHerdrSession migrates the old split model: if a herdr
// terminal session was stored separately, the current project adopts
// it as its default session when it has none of its own (project
// session wins when both exist). The herdr fields stay as a legacy
// alias; the server-side session is never deleted. Idempotent.
func unifyLegacyHerdrSession(cfg *config) {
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
	cfg.Projects = append(cfg.Projects, project{
		Name: filepath.Base(cfg.Current), Path: cfg.Current,
		SessionID: cfg.HerdrSessionID, SessionTitle: cfg.HerdrSessionTitle,
	})
}

// sessionConfigBinding finds every config slot (project sessions,
// herdr session) bound to id, returning a stored title and a persist
// func that rebinds those same slots to a replacement session.
func sessionConfigBinding(id string) (title string, persist func(session), found bool) {
	cfg := loadConfig()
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
	return title, func(s session) {
		for _, path := range paths {
			setProjectSession(path, s)
		}
		if herdr {
			setHerdrSession(s)
		}
	}, true
}

// clearSessionConfigBinding drops a stale session id from every
// config slot that references it (titles are kept for recreation).
func clearSessionConfigBinding(id string) {
	if id == "" {
		return
	}
	loadConfig()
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

// defaultProjectSessionTitle names a project's default agent
// instance, shared by the TUI and the hc terminal.
func defaultProjectSessionTitle(path string) string {
	return "muse: " + filepath.Base(path)
}
