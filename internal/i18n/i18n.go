package i18n

// Internationalization (i18n) catalog for Muse TUI and CLI.
// Default locale is "zh-TW" (backward compatible); users can switch
// live via `/settings lang en` or `/settings lang zh-TW` (persisted in muse-config.json)
// or override via MUSE_LANG.

import (
	"fmt"
	"os"
	"strings"
	"sync"
)

type Locale struct {
	Code string
	Desc string
	Msg  map[string]string
}

var LangOrder = []string{"zh-TW", "en"}

var (
	langMu          sync.RWMutex
	currentLangCode = "zh-TW"
)

func init() {
	if env := strings.TrimSpace(os.Getenv("MUSE_LANG")); env != "" {
		if norm, ok := NormalizeLangCode(env); ok {
			currentLangCode = norm
		}
	}
}

func NormalizeLangCode(code string) (string, bool) {
	c := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(code, "_", "-")))
	switch c {
	case "zh-tw", "zh", "zh-hant", "tw":
		return "zh-TW", true
	case "en", "en-us", "en-gb":
		return "en", true
	default:
		return "", false
	}
}

func CurrentLang() string {
	langMu.RLock()
	defer langMu.RUnlock()
	return currentLangCode
}

func ApplyLang(code string) bool {
	norm, ok := NormalizeLangCode(code)
	if !ok {
		return false
	}
	langMu.Lock()
	currentLangCode = norm
	langMu.Unlock()
	return true
}

// InitFromConfig applies a persisted language code unless the explicit
// MUSE_LANG environment override is set.
func InitFromConfig(lang string) {
	if strings.TrimSpace(os.Getenv("MUSE_LANG")) != "" {
		return // explicit env override wins
	}
	if lang = strings.TrimSpace(lang); lang != "" {
		ApplyLang(lang)
	}
}

func UsageText() string {
	return Tf("lang.usage", strings.Join(LangOrder, "|"))
}

// T returns the localized string for key in the active locale,
// falling back to zh-TW and then key itself if missing.
func T(key string) string {
	code := CurrentLang()
	if code == "en" {
		if v, ok := EnBySource[key]; ok {
			return v
		}
	}
	if loc, ok := Locales[code]; ok {
		if v, ok := loc.Msg[key]; ok {
			return v
		}
	}
	if v, ok := Locales["zh-TW"].Msg[key]; ok {
		return v
	}
	return key
}

// Desc translates a menu label/description that may carry the
// zh "（目前）" current-marker suffix appended at construction.
func Desc(s string) string {
	if strings.HasSuffix(s, "（目前）") {
		return T(strings.TrimSuffix(s, "（目前）")) + T("（目前）")
	}
	return T(s)
}

func Tf(key string, args ...any) string {
	return fmt.Sprintf(T(key), args...)
}

// Category localizes internal slash command category keys.
func Category(cat string) string {
	if cat == "" {
		return ""
	}
	k := "cat." + cat
	if v := T(k); v != k {
		return v
	}
	return cat
}

var Locales = map[string]Locale{
	"zh-TW": {
		Code: "zh-TW",
		Desc: "繁體中文",
		Msg: map[string]string{
			// Turn roles
			"role.you":        "You",
			"role.muse":       "Muse",
			"role.streaming":  "回覆中",
			"role.agent":      "Agent",
			"role.proactive":  "背景通知",
			"role.system":     "系統事件",
			"role.source.web": "Web",
			"role.source.app": "App",

			// Header & Welcome Hero
			"header.project":          "專案: ",
			"header.session":          "Session: ",
			"header.connecting":       "連接中…",
			"welcome.subtitle":        "PERSONAL CLOUD AGENT  ·  Herdr Native  ·  MCP Ready",
			"welcome.subtitle.short":  "personal cloud agent",
			"welcome.project":         "專案     ",
			"welcome.session":         "Session  ",
			"welcome.mcp":             "MCP      ",
			"welcome.herdr":           "Herdr    ",
			"welcome.collab":          "協作     ",
			"welcome.collab.text":     `hc send muse "..."（顯示為 Agent 角色）`,
			"welcome.rules":           "規範     ",
			"welcome.terminal":        "終端     ",
			"welcome.sess.connecting": "連接中…（預設 %s）",
			"welcome.sess.bound":      "%s（agent 實例；與 hc 共用）",

			// Key hints
			"hint.slash":     "指令",
			"hint.files":     "檔案",
			"hint.shell":     "本機",
			"hint.sidebar":   "側欄",
			"hint.shortcuts": "快捷鍵",
			"hint.help":      "說明",
			"hint.interrupt": "中斷",
			"hint.exec":      "執行",
			"hint.exitShell": "離開 !",
			"hint.queue":     "排入佇列",
			"hint.expand":    "展開貼上",
			"hint.retract":   "收回佇列",
			"hint.stash":     "暫存草稿",
			"hint.restore":   "還原草稿",

			// Composer modes
			"mode.shell":      " ! 本機指令模式 ",
			"mode.approval":   " ⚠ 待核准（F2） ",
			"mode.busy":       " ✦ Muse 回覆中 ",
			"mode.attach":     " 📎 附件 %d ",
			"mode.multiline":  " ✎ 多行 %d 行 ",
			"status.ready":    "就緒",
			"status.thinking": "思考中",
			"status.stream":   "串流回覆中",
			"status.approval": "等待核准",
			"status.connect":  "連接 session 中",
			"status.queue":    "佇列 %d",
			"status.locked":   "模型鎖定",
			"status.newbelow": "↓ 新訊息（End 或點此回到底部）",
			"status.shell":    "本機指令模式（!）· Esc 離開",

			// Peer agent statuses
			"agent.working": "執行中",
			"agent.blocked": "待處理",
			"agent.error":   "錯誤",

			// Floating slash menu
			"menu.title.slash":   "✦ 指令選單",
			"menu.title.file":    "✦ 專案檔案",
			"menu.title.options": "✦ 選項",
			"menu.count":         "%s · %d 項",
			"menu.empty.cmd":     "沒有符合的指令",
			"menu.empty.file":    "沒有符合的檔案",
			"menu.loading.file":  "載入專案檔案清單…",

			// Categories
			"cat.chat":    "對話",
			"cat.project": "專案",
			"cat.tools":   "工具",
			"cat.ui":      "外觀",
			"cat.system":  "系統",
			"cat.skill":   "Skill",
			"cat.custom":  "自訂",

			// Sidebar
			"sidebar.workspace":   "工作區",
			"sidebar.connection":  "連線狀態",
			"sidebar.pending":     "待處理",
			"sidebar.jobs":        "背景任務",
			"sidebar.edits":       "近期修改",
			"sidebar.collab":      "協作: ",
			"sidebar.no_jobs":     "無背景任務",
			"sidebar.more_jobs":   "… 還有 %d 個任務",
			"sidebar.no_edits":    "尚無近期檔案變更",
			"sidebar.approvals":   "⚠ 待核准 %d（F2）",
			"sidebar.queue":       "↳ 佇列 %d 則",
			"sidebar.attachments": "📎 附件 %d 個",
			"sidebar.too_narrow":  "終端寬度需 >= %d 欄才可展開側欄（目前 %d）",
			"sidebar.opened":      "側欄已展開（Ctrl+B 收合）",
			"sidebar.closed":      "側欄已收合",
			"sidebar.mcp.running_daemon":  "MCP :8765 (daemon)",
			"sidebar.mcp.running":         "MCP :8765 (執行中)",
			"sidebar.mcp.running_noserve": "MCP :8765 (無 Serve)",
			"sidebar.mcp.busy":            "MCP :8765 (已被占用)",
			"sidebar.mcp.stopped":         "MCP 未啟動",
			"sidebar.mcp.idle":            "MCP 尚未啟動",

			// Keybindings guide & warnings
			"kb.draft_stash":        "暫存 / 交換 / 還原目前草稿（送出後空白自動還原）",
			"kb.approval_bg_scroll": "審批卡開啟時捲動背景對話（不切換待審筆數）",
			"kb.warn_ignored":       "keybindings.yml 含 %d 項無效或衝突設定，已保留預設鍵位",

			// Lang command
			"lang.usage":   "用法: /settings lang %s",
			"lang.applied": "語言: %s（已套用）",
			"lang.current": "（目前）",
		},
	},
	"en": {
		Code: "en",
		Desc: "English",
		Msg: map[string]string{
			// Turn roles
			"role.you":        "You",
			"role.muse":       "Muse",
			"role.streaming":  "streaming",
			"role.agent":      "Agent",
			"role.proactive":  "Notification",
			"role.system":     "System Event",
			"role.source.web": "Web",
			"role.source.app": "App",

			// Header & Welcome Hero
			"header.project":          "Project: ",
			"header.session":          "Session: ",
			"header.connecting":       "connecting…",
			"welcome.subtitle":        "PERSONAL CLOUD AGENT  ·  Herdr Native  ·  MCP Ready",
			"welcome.subtitle.short":  "personal cloud agent",
			"welcome.project":         "Project  ",
			"welcome.session":         "Session  ",
			"welcome.mcp":             "MCP      ",
			"welcome.herdr":           "Herdr    ",
			"welcome.collab":          "Collab   ",
			"welcome.collab.text":     `hc send muse "..." (shown as Agent turn)`,
			"welcome.rules":           "Rules    ",
			"welcome.terminal":        "Terminal ",
			"welcome.sess.connecting": "connecting… (default %s)",
			"welcome.sess.bound":      "%s (agent instance; shared with hc)",

			// Key hints
			"hint.slash":     "cmds",
			"hint.files":     "files",
			"hint.shell":     "shell",
			"hint.sidebar":   "sidebar",
			"hint.shortcuts": "keys",
			"hint.help":      "help",
			"hint.interrupt": "stop",
			"hint.exec":      "run",
			"hint.exitShell": "exit !",
			"hint.queue":     "queue",
			"hint.expand":    "expand",
			"hint.retract":   "retract",
			"hint.stash":     "stash",
			"hint.restore":   "restore",

			// Composer modes
			"mode.shell":      " ! Local Shell Mode ",
			"mode.approval":   " ⚠ Approval Needed (F2) ",
			"mode.busy":       " ✦ Muse Replying ",
			"mode.attach":     " 📎 %d Attached ",
			"mode.multiline":  " ✎ Multiline (%d) ",
			"status.ready":    "Ready",
			"status.thinking": "Thinking",
			"status.stream":   "Streaming",
			"status.approval": "Awaiting approval",
			"status.connect":  "Connecting session",
			"status.queue":    "Queue %d",
			"status.locked":   "Model locked",
			"status.newbelow": "↓ New messages (End or click)",
			"status.shell":    "Local shell (!) · Esc to exit",

			// Peer agent statuses
			"agent.working": "working",
			"agent.blocked": "blocked",
			"agent.error":   "error",

			// Floating slash menu
			"menu.title.slash":   "✦ Commands",
			"menu.title.file":    "✦ Project Files",
			"menu.title.options": "✦ Options",
			"menu.count":         "%s · %d",
			"menu.empty.cmd":     "No matching commands",
			"menu.empty.file":    "No matching files",
			"menu.loading.file":  "Loading project files…",

			// Categories
			"cat.chat":    "Chat",
			"cat.project": "Project",
			"cat.tools":   "Tools",
			"cat.ui":      "UI",
			"cat.system":  "System",
			"cat.skill":   "Skill",
			"cat.custom":  "Custom",

			// Sidebar
			"sidebar.workspace":   "WORKSPACE",
			"sidebar.connection":  "CONNECTION",
			"sidebar.pending":     "PENDING",
			"sidebar.jobs":        "JOBS",
			"sidebar.edits":       "RECENT EDITS",
			"sidebar.collab":      "Peers: ",
			"sidebar.no_jobs":     "No background jobs",
			"sidebar.more_jobs":   "… %d more jobs",
			"sidebar.no_edits":    "No recent file edits",
			"sidebar.approvals":   "⚠ %d approvals (F2)",
			"sidebar.queue":       "↳ %d queued",
			"sidebar.attachments": "📎 %d attached",
			"sidebar.too_narrow":  "Terminal width >= %d required for sidebar (current %d)",
			"sidebar.opened":      "Sidebar opened (Ctrl+B to hide)",
			"sidebar.closed":      "Sidebar hidden",
			"sidebar.mcp.running_daemon":  "MCP :8765 (daemon)",
			"sidebar.mcp.running":         "MCP :8765 (running)",
			"sidebar.mcp.running_noserve": "MCP :8765 (no Serve)",
			"sidebar.mcp.busy":            "MCP :8765 (in use)",
			"sidebar.mcp.stopped":         "MCP not started",
			"sidebar.mcp.idle":            "MCP idle",

			// Keybindings guide & warnings
			"kb.draft_stash":        "Stash / swap / restore draft (auto-restores after send)",
			"kb.approval_bg_scroll": "Scroll background chat while approval modal is open",
			"kb.warn_ignored":       "keybindings.yml ignored %d invalid/conflicting entry(ies); kept defaults",

			// Lang command
			"lang.usage":   "Usage: /settings lang %s",
			"lang.applied": "Language: %s (applied)",
			"lang.current": " (current)",
		},
	},
}
