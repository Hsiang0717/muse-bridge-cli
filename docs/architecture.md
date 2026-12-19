# muse 架構與工程基礎指南

本文件記錄 `muse/`（單一 Go 執行檔 `muse.exe`）的模組分層、核心不變量與驗證工作流。
為維持與雲端 Muse 的 `git bundle` 非同步協作相容（見 `docs/async-collaboration.md`），原始碼維持單一 `package main`，並以**高內聚檔案邊界 + 嵌入式子狀態 + 明確測試隔離助手**管理複雜度。

---

## 1. 模組分層總覽

### CLI 與執行入口
| 檔案 | 職責 |
|---|---|
| `main.go` | CLI 子命令路由（`wizard`、`serve`、`login`、`status`、`send`、`terminal`、`update`、`skills`）、cookie/登入入口與 `buildVersion` 版本戳 |
| `sender.go` | `gatewaySender`：長連線管理、單次重連、過期 session（404）自癒、`AGENTS.md` 首次注入與歷史讀取 |
| `terminal.go` | Herdr `hc` 終端模式（`runTerminal`、`cmdTerminal`）：`<<<MUSE-RECEIVED #N>>>` 即時回執、`<<<MUSE-REPLY-BEGIN/END>>>` 封裝與 OSC 7501 狀態 |
| `update.go` / `restart.go` | Windows 安全換版（先驗後換、備份 `_archive/`、失敗自動回滾）、TUI `/restart` 草稿與 session 狀態保存 |

### Gateway、認證與 Session 領域
| 檔案 | 職責 |
|---|---|
| `auth.go` / `login.go` | Chrome 指紋 HTTP client、cookie 讀寫、瀏覽器登入流程 |
| `api_endpoints.go` | 官方逆向 Web/Gateway 端點常數、路由總表（`routes`，含 `chat.cancel`、`fs.write`）、`chat.subscribe` 事件解析單一真相層 |
| `attachments.go` | 圖片／附件上傳（`image` / `file` inline 與大檔分塊 `fs.write` + `file_ref`）、MIME 偵測、敏感檔阻擋與 `@` 自動上傳判斷 |
| `ws.go` / `noise.go` / `proto.go` / `gateway.go` | WebSocket、Noise XX 加密通道、frame 序列化與多工串流 RPC |
| `chat.go` / `approvals.go` / `probe.go` | 聊天串流 delta 解析、歷史輪詢、核准請求解析與決定 |
| `sessions.go` / `session_recovery.go` | Session 模型（agent 實例，TUI 與 `hc` 共用專案預設實例）、歷史事件轉 `syncMessage`、404 失效重建與舊→新 ID 映射 |
| `config.go` | `muse-config.json` 讀寫、多進程磁碟優先合併（`mergeDiskConfigLocked`）、專案註冊與 legacy `herdr_session_id` 遷移 |
| `agents.go` / `skills.go` | `AGENTS.md` 常駐指令掃描/指紋追蹤、Agent Skills (`SKILL.md`) 掃描與展開 |
| `hc_sent.go` / `herdr_status.go` | `muse-hc-sent.jsonl` 來源指紋記錄、OSC 7501 狀態轉發與 `hc` 前景程式探測 |

### File MCP Server 與安全沙箱
| 檔案 | 職責 |
|---|---|
| `serve.go` | `127.0.0.1:8765` HTTP JSON-RPC 與本地 admin API（`/mcp`、`/admin/root`、`/admin/status`、`/admin/jobs`、`/admin/shutdown`）、`requireBearerAuth` 認證與 audit 日誌 |
| `mcp_tools.go` | MCP 工具定義（`toolDefs`）與工具處理器（`muse.read`/`edit`/`write`/`exec`、`muse.job_*`、`muse.batch`、`herdr.hc`），含 `read` 大檔上限/`sha256` 與 `edit` `if_match`/原子寫入 |
| `mcp_exec.go` | 路徑沙箱（`resolveInRoot`、`evalSymlinksOrAncestor`）與受控命令執行器（`argv`、`.bat/.cmd` 防呆、`shell:pwsh` UTF-16LE/長腳本處理、`stdin`/`cwd`、stdout/stderr 分離與結構化 JSON 結果） |
| `mcp_proc_windows.go` / `mcp_proc_unix.go` | 跨平台行程樹控制（Windows Job Object `KILL_ON_JOB_CLOSE` + `taskkill /T /F` fallback；Unix PGID） |
| `mcp_jobs.go` | 原生內建於 `muse serve` 的本機長任務 Harness（零 `hc` 依賴）：repo 外受控 log、事件阻塞監控、`timeout`/`idle_timeout` watchdog、終態 `SendFireAndForgetIn` 喚醒與斷線短暫重試 |
| `mcp_jobs_store.go` | Job Harness `MUSE_HOME/jobs/jobs.json` 持久化、重啟後 `running` → `interrupted` 狀態對齊、未送達通知續傳/過期與孤兒 log 清理 |
| `mcp_security.go` | 機密檔案硬防線（`isSensitivePath` / `checkSensitiveFileAccess`，共用至 `diff.go` 與 `muse.read`/`edit`/`write`）與 log/通知敏感字串遮罩（`redactSensitiveOutput`） |
| `mcp_batch.go` | `muse.batch` 單次往返多操作執行器（預設順序；可選 `parallel: true` 僅限純唯讀工具，維持結果順序、總輸出上限與逐筆 audit） |
| `project_isolation.go` | 工具層 `project` 參數白名單解析與 git worktree 雙向驗證 |
| `daemon.go` / `daemon_windows.go` / `daemon_unix.go` | 背景 file MCP daemon 探活、啟動、優雅關閉與平台進程分離 |
| `diff.go` | 本地 `muse.edit`/`muse.write` 變更 diff 記錄（`muse-diff.log`）與 TUI 摺疊/展開格式化 |

### TUI 子系統（Bubble Tea）
| 檔案 | 職責 |
|---|---|
| `tui.go` | TUI 啟動（`runTUI`）、`initialTUIModel`、layout 計算、訊息渲染與精簡 `update()` 事件路由表 |
| `tui_state.go` | Bubble Tea 訊息型別與 7 個嵌入式子狀態結構（含單點重置方法） |
| `tui_keys.go` | 9 層焦點優先權鍵盤分派鏈（見下節） |
| `tui_slash.go` | `/` 指令派發（`/help`、`/project`、`/session`、`/diff`、`/skills`、`/agents` 等）與自訂指令/Skill 呼叫 |
| `tui_view.go` | `View()` 全畫面組裝、核准框、補完選單、多行草稿預覽與底部狀態列 |
| `tui_completion.go` | 內建指令註冊表（`slashCommands`）、模糊評分、專案檔案索引與補完套用 |
| `tui_hc.go` | 背景 `hc ls` 狀態探測與 JSON 解析 |
| `tui_ux.go` | 歡迎卡、雙行標題列、placeholder 輪播、ANSI 寬度截斷/換行、`fitFrame` 與快捷鍵清單 |
| `tui_menu.go` / `tui_panel.go` / `tui_options.go` | 第二層參數子選單、可捲動覆蓋面板、App 互動選項按鈕列 |
| `tui_events.go` / `tui_dedupe.go` | 事件訂閱（`chat.subscribe`）、自適應 reconcile 與多層去重 |
| `tui_scroll.go` / `tui_select.go` / `tui_sanitize.go` | 滑鼠捲動/卷軸、文字反白選取與剪貼簿/OSC 52、中央顯示淨化管線 |
| `tui_activity.go` / `tui_features.go` / `tui_shellmode.go` / `tui_theme.go` | 即時活動 spinner、多行/歷史搜尋/匯出、`!` 本機指令模式、多主題調色盤 |

---

## 2. TUI 狀態所有權與鍵盤焦點優先權

### 嵌入式子狀態（`tui_state.go`）
`tuiModel` 透過匿名嵌入將狀態劃分為 7 個明確職責區塊：
- `tuiScrollState`：捲動跟隨、wrapped 行座標與文字選取（`resetScrollToBottom()`）
- `tuiComposeState`：歷史紀錄、多行草稿、busy 佇列、Ctrl+R 搜尋、shell mode
- `tuiSyncState`：session 綁定、去重狀態、事件訂閱與退避計時（`resetSessionSync(now)`）
- `tuiApprovalState`：核准 picker 狀態（`approvalActive()`）
- `tuiOptionState`：互動選項按鈕與已回答/忽略集合（`resetOptions()`）
- `tuiActivityState`：spinner、audit feed 與本地 diff 緩衝（`recordDiffEntry(d)`）
- `tuiOverlayState`：補完選單、覆蓋面板、快捷鍵說明、檔案清單、skills 快取與 `hc` 狀態

切換或初始化 session 時統一呼叫 `m.clearSelection()`、`m.resetOptions()`、`m.resetSessionSync(now)`，避免漏清跨 session 殘留狀態。

### 鍵盤焦點優先權鏈（`tui_keys.go`）
所有 `tea.KeyMsg` 嚴格依下列順序流經分派鏈，高優先權 modal 攔截後不向下洩漏：

1. `handleApprovalKey`（核准 picker modal，最高優先）
2. `handlePanelKey`（覆蓋面板，見 `tui_panel.go`）
3. `handleShortcutsKey`（`?` 快捷鍵說明）
4. `handleHistSearchKey`（`Ctrl+R` 反向歷史搜尋）
5. `handleOptionPromptKey`（未回答的互動選項列，僅在空草稿且無選單時接管導航/確認）
6. `handleGlobalComposeShortcut`（`Ctrl+R`、`Ctrl+G`、未開選單時的 `Ctrl+P`、`Ctrl+J`/`Alt+Enter`）
7. `handleCompletionKey`（`/`、`@` 與參數子選單）
8. `handleComposerKey`（`Ctrl+C`、`F2`、`!`、`?`、捲動鍵、`Esc`、`↑/↓`、`Enter`）
9. 預設交給 `m.input.Update(msg)` 並同步 shell mode 與補完狀態

---

## 3. 核心安全與一致性不變量

- **路徑與 Symlink 沙箱**（`mcp_exec.go`）：所有檔案讀寫編輯皆先經 `resolveProjectRoot` 驗證專案白名單，再經 `resolveInRoot` + `evalSymlinksOrAncestor` 阻止 `..` 穿越與不存在路徑的祖先 symlink 逃逸。
- **Git Worktree 雙向驗證**（`project_isolation.go`）：外部目錄必須同時滿足 `.git` 指向白名單專案 `.git/worktrees/<name>` 且其 `gitdir` 反向指向該目錄，防止偽造 `.git` 檔越權。
- **Bearer Token 執行緒安全**（`serve.go`）：`serveToken` 一律經 `getServeToken`/`setServeToken`（由 `serveRootMu` 保護）存取，所有 `/mcp` 與 `/admin/*` 端點共用常數時間比較 `requireBearerAuth`。
- **多進程設定合併**（`config.go`）：寫回 `muse-config.json` 前經 `mergeDiskConfigLocked` 合併磁碟變更，其中 `AgentsInjected` 以磁碟紀錄為共享真相，避免背景/前景進程互蓋注入紀錄。
- **測試隔離**（`test_helpers_test.go`）：測試禁止直接裸改 `cfgVal`/`serveToken`；請使用 `withTempConfig`（自動將 `configPathOverride` 隔離至 `t.TempDir()`）、`withServeToken`、`withServeRoot`、`withFileMCPState`。

---

## 4. 驗證與開發入口

在 `muse/` 目錄下提供統一的 `Taskfile.yml`（自動使用原生 `go`，無原生 `go` 時在 Windows 透過 `scripts/verify.ps1` 呼叫 Docker `golang:1.26` 執行 `scripts/verify.sh`）：

```powershell
# 內圈快速檢查（go vet + fail-fast short tests）
task verify:fast

# 單一測試範圍檢查（PowerShell 需加引號保留 --）
task verify:scope '--' TestFocusPriority

# 提交前完整驗證（Linux + Windows vet、-race 測試、Windows 交叉建置檢查）
task verify:full

# 真實執行檔冒煙檢查（version ldflags、--help、skills list）
task verify:smoke
```
