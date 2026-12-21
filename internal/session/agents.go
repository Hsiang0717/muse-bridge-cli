package session

// AGENTS.md standing instructions, compatible with Codex and
// Claude Code conventions (see docs/agents-md.md for the spec
// table and the decisions where the two tools differ).
//
// Discovery, in injection order (later = closer = wins on conflict):
//
//	~/.codex/AGENTS.md          (Codex global, compat)
//	~/.claude/CLAUDE.md         (Claude Code global, compat)
//	~/.agents/AGENTS.md         (.agents universal global)
//	~/.muse/AGENTS.md          (muse global; AGENTS.override.md wins)
//	<project>/.agents/AGENTS.md (.agents project base)
//	<project>/AGENTS.md         (AGENTS.override.md wins same dir)
//	<project>/CLAUDE.md or .claude/CLAUDE.md, then CLAUDE.local.md
//	<project>/<subdir>/...      nested files along @mentioned paths,
//	                            root-to-leaf so closer dirs come last
//
// CLAUDE.md @path imports are expanded inline, up to 4 hops, with
// cycle protection. Combined content is capped at 32 KiB (Codex's
// project_doc_max_bytes default); truncation is marked in-band.
//
// Injection: the block is prepended to the first message sent in a
// session (TUI, hc terminal, and CLI send share the path), tracked
// by content fingerprint in muse-config.json so it is not repeated
// every message. Editing a file changes the fingerprint and the
// next message re-injects. /agents shows what is loaded;
// /agents reload forces re-injection on the next message.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"muse/internal/config"
	"muse/internal/i18n"
)

// AgentsCapBytes is the combined cap for all instruction files.
const AgentsCapBytes = 32 * 1024

// agentsImportMaxHops bounds CLAUDE.md @path import recursion.
const agentsImportMaxHops = 4

type AgentsFile struct {
	Path      string // absolute path
	Source    string // 全域 / 專案 / 巢狀 label
	Content   string // after @import expansion, before cap
	Size      int    // bytes contributed after cap
	Truncated bool
}

// agentsCandidates lists instruction files for one directory in
// injection order. AGENTS.override.md replaces AGENTS.md in the
// same directory (Codex). CLAUDE.md and .claude/CLAUDE.md are
// alternatives (first existing wins); CLAUDE.local.md follows.
func agentsCandidates(dir, source string) []struct{ Path, Source string } {
	var out []struct{ Path, Source string }
	add := func(p string) {
		out = append(out, struct{ Path, Source string }{p, source})
	}
	// .agents/ universal base for this scope; root files below
	// are the active layer and win on conflict.
	add(filepath.Join(dir, ".agents", "AGENTS.md"))
	if fileExists(filepath.Join(dir, "AGENTS.override.md")) {
		add(filepath.Join(dir, "AGENTS.override.md"))
	} else {
		add(filepath.Join(dir, "AGENTS.md"))
	}
	if fileExists(filepath.Join(dir, "CLAUDE.md")) {
		add(filepath.Join(dir, "CLAUDE.md"))
	} else {
		add(filepath.Join(dir, ".claude", "CLAUDE.md"))
	}
	add(filepath.Join(dir, "CLAUDE.local.md"))
	add(filepath.Join(dir, "MUSE.md"))
	return out
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// DiscoverAgentsFiles loads instruction files for a project.
// mentionPaths are @mentioned file paths (relative to project or
// absolute); nested instruction files in directories between the
// project root and each mentioned file are included root-to-leaf.
func DiscoverAgentsFiles(project, home string, mentionPaths []string) []AgentsFile {
	var cands []struct{ Path, Source string }
	if home != "" {
		// Global compat files first, muse's own last (wins).
		cands = append(cands,
			struct{ Path, Source string }{filepath.Join(home, ".codex", "AGENTS.md"), i18n.T("全域（Codex 相容）")},
			struct{ Path, Source string }{filepath.Join(home, ".claude", "CLAUDE.md"), i18n.T("全域（Claude 相容）")},
			struct{ Path, Source string }{filepath.Join(home, ".agents", "AGENTS.md"), i18n.T("全域（.agents）")},
		)
		if fileExists(filepath.Join(home, ".muse", "AGENTS.override.md")) {
			cands = append(cands, struct{ Path, Source string }{
				filepath.Join(home, ".muse", "AGENTS.override.md"), i18n.T("全域")})
		} else {
			cands = append(cands, struct{ Path, Source string }{
				filepath.Join(home, ".muse", "AGENTS.md"), i18n.T("全域")})
		}
		cands = append(cands, struct{ Path, Source string }{
			filepath.Join(home, ".muse", "MUSE.md"), i18n.T("全域（Muse）")})
	}
	if project != "" {
		cands = append(cands, agentsCandidates(project, i18n.T("專案"))...)
		for _, dir := range nestedAgentsDirs(project, mentionPaths) {
			cands = append(cands, agentsCandidates(dir, i18n.T("巢狀"))...)
		}
	}
	seen := map[string]bool{}
	var files []AgentsFile
	remaining := AgentsCapBytes
	for _, c := range cands {
		abs, err := filepath.Abs(c.Path)
		if err != nil || seen[abs] {
			continue
		}
		seen[abs] = true
		b, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		content := expandAgentsImports(string(b), filepath.Dir(abs), 0, map[string]bool{abs: true})
		content = strings.TrimSpace(content)
		if content == "" {
			continue
		}
		f := AgentsFile{Path: abs, Source: c.Source, Content: content}
		if len(content) > remaining {
			f.Content = config.TruncateUTF8(content, max(remaining, 0))
			f.Truncated = true
		}
		f.Size = len(f.Content)
		remaining -= f.Size
		files = append(files, f)
		if remaining <= 0 {
			break
		}
	}
	return files
}

// nestedAgentsDirs returns directories strictly below project on
// the way to each mentioned file, shallowest first, deduplicated.
func nestedAgentsDirs(project string, mentionPaths []string) []string {
	projAbs, err := filepath.Abs(project)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var dirs []string
	for _, mp := range mentionPaths {
		p := mp
		if !filepath.IsAbs(p) {
			p = filepath.Join(projAbs, p)
		}
		p = filepath.Clean(p)
		rel, err := filepath.Rel(projAbs, p)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		parts := strings.Split(filepath.Dir(rel), string(filepath.Separator))
		cur := projAbs
		for _, part := range parts {
			if part == "." || part == "" {
				continue
			}
			cur = filepath.Join(cur, part)
			if !seen[cur] {
				seen[cur] = true
				dirs = append(dirs, cur)
			}
		}
	}
	return dirs
}

var agentsImportRe = regexp.MustCompile(`(?m)^[ \t]*@([^\s]+)[ \t]*$`)

// expandAgentsImports replaces standalone @path lines with the
// imported file's content (Claude Code style), relative to the
// importing file, up to agentsImportMaxHops, cycle-safe. Missing
// imports are left as-is.
func expandAgentsImports(content, dir string, hop int, seen map[string]bool) string {
	if hop >= agentsImportMaxHops {
		return content
	}
	return agentsImportRe.ReplaceAllStringFunc(content, func(line string) string {
		m := agentsImportRe.FindStringSubmatch(line)
		if m == nil {
			return line
		}
		p := m[1]
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		} else if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		abs, err := filepath.Abs(p)
		if err != nil || seen[abs] {
			return line
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return line
		}
		seen[abs] = true
		inner := expandAgentsImports(string(b), filepath.Dir(abs), hop+1, seen)
		return fmt.Sprintf("<agents-import path=%q>\n%s\n</agents-import>",
			abs, strings.TrimSpace(inner))
	})
}

// AgentsFingerprint identifies the exact instruction set.
func AgentsFingerprint(files []AgentsFile) string {
	if len(files) == 0 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(sessionIdentityVersion))
	h.Write([]byte{0})
	for _, f := range files {
		h.Write([]byte(f.Path))
		h.Write([]byte{0})
		h.Write([]byte(f.Content))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// AgentsBlock renders the delimited injection block.
func AgentsBlock(files []AgentsFile) string {
	var b strings.Builder
	b.WriteString("以下是本機的常駐指令（AGENTS.md / CLAUDE.md），請在這個 session 遵守；後面的檔案較接近專案，衝突時以後者為準。\n")
	for _, f := range files {
		fmt.Fprintf(&b, "<agents-md path=%q>\n%s\n", f.Path, f.Content)
		if f.Truncated {
			b.WriteString("（內容超過 32KiB 上限，已截斷）\n")
		}
		b.WriteString("</agents-md>\n")
	}
	return b.String()
}

// agentsIntroPrefix starts the injection block's intro line.
const agentsIntroPrefix = "以下是本機的常駐指令"

// StripAgentsBlockInfo removes injected instruction blocks from a
// history message wherever they appear (leading, after legacy
// [project:] markers, or mid-text in gateway display_text), plus
// the zh intro line, and reports how many <agents-md> files were
// removed so the UI can show a one-line indicator instead of the
// whole block. An unclosed block (truncated display_text) is cut
// to the end of the text.
func StripAgentsBlockInfo(text string) (string, int) {
	count := 0
	rest := StripSessionIdentityBlocks(text)
	for {
		start := strings.Index(rest, "<agents-md ")
		if start < 0 {
			break
		}
		end := strings.Index(rest[start:], "</agents-md>")
		count++
		if end < 0 {
			rest = rest[:start]
			break
		}
		rest = rest[:start] + rest[start+end+len("</agents-md>"):]
	}
	// Drop the intro line wherever it stands.
	lines := strings.Split(rest, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), agentsIntroPrefix) {
			continue
		}
		kept = append(kept, line)
	}
	rest = strings.Join(kept, "\n")
	// Collapse blank runs left behind by removed blocks.
	for strings.Contains(rest, "\n\n\n") {
		rest = strings.ReplaceAll(rest, "\n\n\n", "\n\n")
	}
	return strings.Trim(rest, " \t\r\n"), count
}

// StripAgentsBlock removes injected instruction blocks from a
// history message so the TUI does not render them.
func StripAgentsBlock(text string) string {
	clean, _ := StripAgentsBlockInfo(text)
	return clean
}

// AgentsLoadedIndicator is the one-line stand-in shown in the TUI
// and exports where an injected block was stripped.
func AgentsLoadedIndicator(count int) string {
	return fmt.Sprintf("[AGENTS.md 已載入: %d 檔]", count)
}

// --- per-session injection state (muse-config.json) ---

func agentsSessionKey(sessionID string) string {
	if sessionID == "" {
		return "main"
	}
	return sessionID
}

func AgentsInjectedFingerprint(sessionID string) string {
	// Read the disk config fresh: LoadConfig caches for the process
	// lifetime, so a TUI and an hc terminal running side by side
	// would each inject once into the same session if this only
	// consulted the cache. The disk record is the shared truth.
	if b, err := os.ReadFile(config.ConfigPath()); err == nil {
		var disk config.Config
		if json.Unmarshal(b, &disk) == nil {
			if fp, ok := disk.AgentsInjected[agentsSessionKey(sessionID)]; ok {
				return fp
			}
		}
	}
	c := config.LoadConfig()
	return c.AgentsInjected[agentsSessionKey(sessionID)]
}

func MarkAgentsInjected(sessionID, fingerprint string) {
	// Store "" as an explicit tombstone on clear (/agents reload):
	// deleting the key would let a stale process resurrect the
	// disk value. The override is applied after the disk merge
	// inside the save, so this intentional change wins while
	// every other session's disk record is preserved as-is.
	config.SaveAgentsInjected(map[string]string{
		agentsSessionKey(sessionID): fingerprint,
	})
}

// ClearAgentsInjected forces re-injection on the next message in
// the session (/agents reload).
func ClearAgentsInjected(sessionID string) { MarkAgentsInjected(sessionID, "") }

// MentionPathsIn extracts @path mentions from a message.
func MentionPathsIn(text string) []string {
	var out []string
	rest := text
	for {
		i := strings.Index(rest, "@\"")
		if i < 0 {
			break
		}
		rest = rest[i+2:]
		j := strings.Index(rest, "\"")
		if j < 0 {
			break
		}
		if p := rest[:j]; p != "" {
			out = append(out, p)
		}
		rest = rest[j+1:]
	}
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, "@") && len(field) > 1 && !strings.HasPrefix(field, "@\"") {
			out = append(out, strings.Trim(field[1:], "，。、；："))
		}
	}
	return out
}

// AgentsInjection returns the block to prepend for this session's
// next message, or "" when already injected / nothing loaded.
// The returned fingerprint records successful injection via
// MarkAgentsInjected; call it only after the send succeeds so a
// failed send retries.
func AgentsInjection(sessionID, project, home, text string) (block, fingerprint string) {
	files := DiscoverAgentsFiles(project, home, MentionPathsIn(text))
	fp := AgentsFingerprint(files)
	if fp == "" || fp == AgentsInjectedFingerprint(sessionID) {
		return "", ""
	}
	return AgentsBlock(files) + SessionIdentityBlock(sessionID), fp
}

// AgentsStatusLines describes loaded files for /agents and welcome.
func AgentsStatusLines(project, home string) []string {
	files := DiscoverAgentsFiles(project, home, nil)
	if len(files) == 0 {
		return []string{i18n.T("AGENTS.md：未載入（專案根目錄放 AGENTS.md，或 ~/.muse/AGENTS.md 全域）")}
	}
	total := 0
	lines := []string{fmt.Sprintf(i18n.T("AGENTS.md 常駐指令（%d 個檔案）:"), len(files))}
	for _, f := range files {
		total += f.Size
		note := ""
		if f.Truncated {
			note = i18n.T("（已截斷）")
		}
		lines = append(lines, fmt.Sprintf("  %s · %s · %d bytes%s", f.Source, f.Path, f.Size, note))
	}
	lines = append(lines, fmt.Sprintf(i18n.T("  合計 %d / %d bytes；session 首次訊息注入，/agents reload 重新注入"),
		total, AgentsCapBytes))
	return lines
}

// AgentsWelcomeText is the one-line welcome indicator, "" if none.
func AgentsWelcomeText(project, home string) string {
	files := DiscoverAgentsFiles(project, home, nil)
	if len(files) == 0 {
		return ""
	}
	total := 0
	names := make([]string, len(files))
	for i, f := range files {
		total += f.Size
		names[i] = filepath.Base(f.Path)
	}
	return fmt.Sprintf(i18n.T("AGENTS.md 已載入: %s（%d bytes，/agents 查看）"),
		strings.Join(names, " + "), total)
}
