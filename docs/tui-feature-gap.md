# TUI 功能差距分析（參考成熟開源 code agent CLI）

> **歷史快照備註（`refactor/simplify-commands`）**：本檔記錄早期對照評估；現行 TUI 已將 `/theme`、`/lang`、`/bell`、`/sidebar`、`/diff expand|collapse` 整合進 `/settings`，`/copy` 併入 `/export copy`，`/skill` 併入 `/skills`，`/playbook` 併入 `/help playbook`，並移除 `/attach`（改用 `@`）與 `/history`（改用 `Ctrl+R`）。

參考對象：OpenCode（anomalyco/opencode，原 sst）、Muse（openai/codex）、
Gemini CLI（google-gemini/gemini-cli）、Crush（charmbracelet/crush，Bubble Tea，
與我們同棧）、Aider。另對照 Muse Code 的 steer/queue 語意。

我們的定位不同：背後是雲端個人 Muse（gateway 協定），不是本機模型。
所以「換模型、成本、context 用量、LSP」這類本機 agent 功能多半不適用，
重點補的是**操作手感**：輸入、佇列、中斷、選取、匯出、提示。

## 對照表

| 功能 | OpenCode | Codex | Gemini CLI | Crush | Aider | muse.exe |
|---|---|---|---|---|---|---|
| 串流回覆 + Markdown | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `/` 指令選單 + 模糊篩選 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Ctrl+P 指令面板 | ✓ | — | — | ✓ | — | ✓ 本輪 |
| `@` 檔案選單/附加 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `!` shell 直通 | ✓ | — | ✓ | — | ✓ | ✓ 本輪 |
| 多行輸入（Shift+Enter/Ctrl+J） | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ 本輪（Ctrl+J/Alt+Enter） |
| 輸入歷史 ↑↓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Ctrl+R 歷史搜尋 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ 本輪 |
| busy 時佇列訊息 | ✓ steer | ✓ queue | — | ✓ | — | ✓ 本輪（佇列+Esc 收回） |
| Esc 中斷 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓（中斷顯示，背景完成經同步出現） |
| 外部編輯器 Ctrl+G/$EDITOR | ✓ | ✓ | ✓ /editor | ✓ | ✓ | ✓ 本輪 |
| 匯出對話 /export | ✓ | — | ✓ share | ✓ | ✓ | ✓ 本輪 |
| /export copy 複製上一則回覆 | — | ✓ | ✓ | — | ✓ | ✓（已併入 `/export copy`） |
| 滑鼠滾輪 + 卷軸 | ✓ | ✓ | ✓ | ✓ | — | ✓ |
| 滑鼠選字 + 複製 | 終端機 | 終端機 | 終端機 | ✓ | 終端機 | ✓（拖曳選取、放開複製、Ctrl+C） |
| 主題切換 | ✓ 多主題 | ✓ | ✓ /theme | ✓ | — | ✓ `/settings theme` |
| 完成通知/鈴聲 | ✓ | ✓ | — | ✓ | ✓ bell | ✓ `/settings bell` |
| Session 列出/切換/續聊 | ✓ | ✓ resume | ✓ resume | ✓ | — | ✓ /session（專案綁定） |
| Session fork | ✓ | ✓ | ✓ chat save | — | — | 待做（gateway 有 session.start，fork 語意待驗） |
| 核准 picker | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ 真實 gateway 語意 |
| Diff 檢視器 | ✓ | ✓ | — | ✓ | ✓ | ✓ `/diff [expand\|collapse]` |
| Undo/redo 編輯（checkpoint） | ✓ snapshot | — | ✓ restore | — | ✓ git | 不適用（編輯在雲端 Muse 手上；本機 file MCP 無 checkpoint） |
| 換模型/agent | ✓ | ✓ | ✓ | ✓ | ✓ | 不適用（個人 Muse 無本機模型選擇） |
| Token/context/成本顯示 | ✓ | ✓ | ✓ /stats | ✓ sidebar | ✓ | 不適用（gateway 未暴露用量；有暴露再接） |
| Vim 模式 | — | ✓ | ✓ /vim | — | ✓ | 待做（低優先） |
| 自訂 keybindings | ✓ | ✓ | ✓ | ✓ | — | 待做 |
| 自訂 slash 指令（檔案定義） | ✓ | ✓ | ✓ toml | ✓ skills | — | ✓ `.muse/commands/*.md` + Agent Skills |
| Agent Skills（SKILL.md） | ✓ .claude/skills | ✓ .codex/skills | ✓ | ✓ | — | ✓ 本輪（.muse/.claude/.agents 相容） |
| 圖片貼上 | ✓ | ✓ | ✓ | ✓ | — | 待做（剪貼簿圖片 → 上傳路徑待驗） |
| Bracketed paste | ✓ | ✓ | ✓ | ✓ | ✓ | 部分（終端機貼上進 textinput；大段貼上摺疊待做） |
| 側欄（工作區 / 任務 / diff） | ✓ | — | — | ✓ | — | ✓ Editorial Studio 側欄（`Ctrl+B` / `/settings sidebar`） |
| 背景任務面板（`/jobs`） | — | — | — | — | — | ✓ 即時狀態與 log tail |
| 圖片顯示（half-block art） | — | — | — | — | — | ✓ 回覆圖片終端機渲染 |
| 多國語介面（`zh-TW` / `en`） | — | — | — | — | — | ✓ `/settings lang`（`tui_i18n_guard_test.go` 守衛） |
| 整合終端 pane | ✓ | — | — | ✓ | — | 不適用（Herdr 已是終端多工器） |
| 計畫模式 plan | ✓ | ✓ | ✓ | ✓ | — | 不適用（Muse 本身行為，非 TUI 開關） |
| 語音輸入 | — | — | — | — | ✓ | 不適用（桌面 TUI 無麥克風管線） |

## 本輪實作（2026-12-18）

- 多行輸入：Ctrl+J / Alt+Enter 換行，Enter 送整段；狀態列顯示草稿行數。
  （Shift+Enter 在多數終端機與 Enter 無法區分，故用 Ctrl+J 為主。）
- Ctrl+R 反向歷史搜尋：打字篩選、Ctrl+R 更舊、Enter 選取、Esc 取消還原草稿。
- busy 佇列：回覆中 Enter 排入佇列，回覆完成自動送下一則；
  Esc（空輸入）收回最新一則回輸入框（Muse Code retract 語意）。
- Ctrl+G 外部編輯器：$VISUAL/$EDITOR，Windows 預設 notepad；存檔後載回草稿。
- Ctrl+P 指令面板（開 `/` 選單）。
- `!指令` shell 直通：在目前專案目錄執行，輸出顯示在對話區（截斷 8KB）。
- `/export [路徑]` 匯出對話 Markdown（去 ANSI，預設存專案目錄）。
- `/export [路徑|copy]` 匯出對話 Markdown 或複製上一則回覆；`/settings theme dark|light`；`/settings bell` 回覆完成鈴聲開關。

## Agent Skills（2026-12-18 本輪）

- 發現：`<專案>/.muse/skills/*/SKILL.md`、`~/.muse/skills/*/SKILL.md`，
  相容讀取 `.claude/skills` 與 `.agents/skills`（專案與使用者層皆可）；
  同名時專案優先、`.muse` 優先。
- 解析 frontmatter `name`/`description`（引號、折行、block scalar），
  無 frontmatter 時用資料夾名與內文第一行。
- TUI：`/skills` 列出（名稱/說明/來源路徑並重新掃描）、
  `/skills <名稱> [參數]` 呼叫；非衝突 skill 進 `/` 選單且可 `/<名稱>` 直接呼叫，
  與內建指令同名時只走 `/skills <名稱>`。呼叫把內文以 `<skill>` 區塊送出，
  `$ARGUMENTS`、`${CLAUDE_SKILL_DIR}` 代入；busy 時排佇列。
- CLI：`muse skills [list]`。範例：`examples/skills/code-review`、`commit-message`。
- 未做：skill 內附腳本的自動執行、allowed-tools 權限模型、模型自動選用
  （description 觸發）——背後是雲端 Muse，呼叫時整份內文送出是目前的誠實作法。
  Terminal（hc）協定不變。

## 後續可選（依價值排序）

1. 大段貼上摺疊（bracketed paste 偵測，顯示 `[貼上 N 行]`）。
2. Session fork；側欄顯示專案 git 變更檔案。
3. Vim 模式、自訂 keybindings、圖片貼上（剪貼簿圖片 → 上傳路徑待驗）。

> *註*：自訂 `.muse/commands/*.md`、`/diff` 檢視器、Editorial Studio 側欄（`Ctrl+B` / `/settings sidebar`）、`/jobs` 面板、half-block 圖片顯示與 `/settings lang` 多國語已於 `v0.1.0-beta.1` 完成實作，並於 `refactor/simplify-commands` 收斂指令入口。

## 不適用原因

- 換模型/成本/context：背後是個人 Muse 雲端服務，gateway 協定未暴露
  模型選擇與用量；硬做只會是假數字。
- Undo/checkpoint：檔案編輯由雲端 Muse 經 file MCP 執行，TUI 本機
  沒有編輯前快照；要做需在 file MCP 層加 checkpoint，另案評估。
- 整合終端：使用者已用 Herdr 做終端多工，TUI 內嵌終端重複。
