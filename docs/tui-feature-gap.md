# TUI 功能差距分析（參考成熟開源 code agent CLI）

> **更新備註（Batch A / B1 / B2 / C）**：本檔已同步至目前實作狀態。現行 TUI 已將 `/theme`、`/lang`、`/bell`、`/sidebar`、`/diff expand|collapse` 整合進 `/settings`，`/copy` 併入 `/export copy`，`/skill` 併入 `/skills`，`/playbook` 併入 `/help playbook`，並移除 `/attach`（改用 `@`）與 `/history`（改用 `Ctrl+R`）。

參考對象：Pi Coding Agent、Oh-My-Pi、OpenCode（anomalyco/opencode）、Codex（openai/codex）、
Gemini CLI（google-gemini/gemini-cli）、Crush（charmbracelet/crush，Bubble Tea 同棧）、Aider。

我們的定位不同：背後是雲端個人 Muse（gateway 協定），不是本機模型。
所以「換模型、成本、context 用量、LSP」這類本機 agent 功能多半不適用，
重點補的是**操作手感**：輸入、佇列、草稿暫存、審批、中斷、選取、匯出、提示。

## 對照表

| 功能 | OpenCode | Codex | Gemini CLI | Crush | Aider | muse.exe |
|---|---|---|---|---|---|---|
| 串流回覆 + Markdown | ✓ | ✓ | ✓ | ✓ | ✓ | ✓（glamour renderer 依 style/width 快取） |
| `/` 指令選單 + 模糊篩選 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Ctrl+P 指令面板 | ✓ | — | — | ✓ | — | ✓ |
| `@` 檔案選單/附加 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `!` shell 直通 | ✓ | — | ✓ | — | ✓ | ✓ |
| 多行輸入（Shift+Enter/Ctrl+J） | ✓ | ✓ | ✓ | ✓ | ✓ | ✓（Ctrl+J / Alt+Enter / Shift+Enter） |
| 輸入歷史 ↑↓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Ctrl+R 歷史搜尋 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| busy 時佇列訊息 | ✓ steer | ✓ queue | — | ✓ | — | ✓ Live Queue Dock（最多顯示 3 列 + Esc 收回） |
| 草稿暫存 / 交換 | — | — | — | — | — | ✓ `Ctrl+S` 暫存/交換/還原（送出後空白自動還原） |
| Esc 中斷 | ✓ | ✓ | ✓ | ✓ | ✓ | ✓（中斷顯示，背景完成經同步出現） |
| 外部編輯器 Ctrl+G/$EDITOR | ✓ | ✓ | ✓ /editor | ✓ | ✓ | ✓ |
| 匯出對話 /export | ✓ | — | ✓ share | ✓ | ✓ | ✓ |
| /export copy 複製上一則回覆 | — | ✓ | ✓ | — | ✓ | ✓（已併入 `/export copy`） |
| 滑鼠滾輪 + 卷軸 | ✓ | ✓ | ✓ | ✓ | — | ✓（Quiet Scrollbar：未超出視窗時隱藏實心軌） |
| 滑鼠選字 + 複製 | 終端機 | 終端機 | 終端機 | ✓ | 終端機 | ✓（拖曳選取、放開複製、Ctrl+C） |
| 主題切換 | ✓ 多主題 | ✓ | ✓ /theme | ✓ | — | ✓ `/settings theme` |
| 完成通知/鈴聲 | ✓ | ✓ | — | ✓ | ✓ bell | ✓ `/settings bell` |
| 多筆通知 Toast 佇列 | ✓ | — | — | ✓ | — | ✓ 最新優先佇列（上限 5 筆、去重、顯示 `(+N)`、過期遞補） |
| 情境式 Footer 提示 | ✓ | ✓ | ✓ | ✓ | — | ✓ 依 shell/busy/paste/queue/stash 切換 |
| Session 列出/切換/續聊 | ✓ | ✓ resume | ✓ resume | ✓ | — | ✓ `/session`（專案綁定） |
| Session fork | ✓ | ✓ | ✓ chat save | — | — | 待做（gateway 有 session.start，fork 語意待驗） |
| 核准 picker | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ 固定於底部不捲走（F2/F3），背景對話可捲動（滾輪 / `Shift+↑↓`） |
| Git 分支 / dirty 狀態 | ✓ | ✓ | ✓ | — | ✓ | ✓ 非同步 `git status --porcelain=v2`（header + sidebar） |
| Diff 檢視器 | ✓ | ✓ | — | ✓ | ✓ | ✓ `/diff [expand\|collapse]` |
| Undo/redo 編輯（checkpoint） | ✓ snapshot | — | ✓ restore | — | ✓ git | 不適用（編輯在雲端 Muse 手上；本機 file MCP 無 checkpoint） |
| 換模型/agent | ✓ | ✓ | ✓ | ✓ | ✓ | 不適用（個人 Muse 無本機模型選擇） |
| Token/context/成本顯示 | ✓ | ✓ | ✓ /stats | ✓ sidebar | ✓ | 不適用（gateway 未暴露用量；有暴露再接） |
| Vim 模式 | — | ✓ | ✓ /vim | — | ✓ | 待做（低優先） |
| 自訂 keybindings | ✓ | ✓ | ✓ | ✓ | — | ✓ `~/.muse/keybindings.yml`（安全驗證 + 動態 `? / F1` 指南） |
| 自訂 slash 指令（檔案定義） | ✓ | ✓ | ✓ toml | ✓ skills | — | ✓ `.muse/commands/*.md` + Agent Skills |
| Agent Skills（SKILL.md） | ✓ .claude/skills | ✓ .codex/skills | ✓ | ✓ | — | ✓（`.muse` / `.claude` / `.agents` 相容） |
| 圖片貼上 | ✓ | ✓ | ✓ | ✓ | — | 待做（剪貼簿圖片 → 上傳路徑待驗） |
| Bracketed paste | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ 大段貼上摺疊為 paste chip（`Ctrl+O` 展開） |
| 側欄（工作區 / 任務 / diff） | ✓ | — | — | ✓ | — | ✓ Editorial Studio 側欄（`Ctrl+B` / `/settings sidebar`，含 git 與精簡 MCP 狀態） |
| 背景任務面板（`/jobs`） | — | — | — | — | — | ✓ 即時狀態與 log tail（`F4`） |
| 圖片顯示（half-block art） | — | — | — | — | — | ✓ 回覆圖片終端機渲染 |
| 多國語介面（`zh-TW` / `en`） | — | — | — | — | — | ✓ `/settings lang`（`tui_i18n_guard_test.go` 守衛） |
| 整合終端 pane | ✓ | — | — | ✓ | — | 不適用（Herdr 已是終端多工器） |
| 計畫模式 plan | ✓ | ✓ | ✓ | ✓ | — | 不適用（Muse 本身行為，非 TUI 開關） |
| 語音輸入 | — | — | — | — | ✓ | 不適用（桌面 TUI 無麥克風管線） |

## 近期實作摘要（Batch A / B1 / B2 / C）

- **Batch A（P0 修正與效能）**：`/jobs` 浮層游標/貼上防護、滑鼠偏移修正、status bar ANSI 巢狀修復、sidebar 寬度感知浮層、F3 本機授權狀態對齊、glamour renderer 快取。
- **Batch B1（佇列與暫存）**：Live Queue Dock（移除對話區永久排隊訊息）、`Ctrl+S` 草稿暫存/交換/自動還原、情境式 Footer 提示。
- **Batch B2（審批與工作區感知）**：F2/F3 審批卡固定於底部且限高保留選項/footer、背景對話可捲動（滾輪 / `Shift+↑↓`）、非同步本機 `git` 分支/dirty badge、Quiet Scrollbar、側欄精簡 MCP 顯示。
- **Batch C（進階 UX 與文件）**：多筆 Toast 最新優先佇列（新訊息立即顯示、未讀舊訊息暫存上限 5 筆並顯示 `(+N)`、去重且過期後自動遞補）、可選 `~/.muse/keybindings.yml`（安全驗證、防衝突、支援鍵位交換）與動態 `? / F1` 快捷鍵指南、同步本文件。

> **截圖備註**：`docs/assets/tui-preview.png` 與 `docs/assets/tui-preview-zh.png` 仍為舊版實機終端截圖，需在真實 Windows 終端執行新版 `muse.exe` 後再行重拍更新。

## 後續可選（依價值排序）

1. 在真實 Windows 終端實測後重拍 `docs/assets/tui-preview*.png`。
2. Session fork（需先確認 gateway `session.start` 的 fork 語意）。
3. 圖片貼上（剪貼簿圖片 → 上傳路徑待驗）、Vim 模式（低優先）。

## 不適用原因

- 換模型/成本/context：背後是個人 Muse 雲端服務，gateway 協定未暴露
  模型選擇與用量；硬做只會是假數字。
- Undo/checkpoint：檔案編輯由雲端 Muse 經 file MCP 執行，TUI 本機
  沒有編輯前快照；要做需在 file MCP 層加 checkpoint，另案評估。
- 整合終端：使用者已用 Herdr 做終端多工，TUI 內嵌終端重複。
