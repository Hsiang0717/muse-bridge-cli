# muse 架構與工程基礎指南（Beta Architecture）

本文件記錄 `muse/`（單一 Go 執行檔 `muse.exe`）的標準 `cmd/` + `internal/` 無循環依賴分層、核心不變量與驗證工作流。

依賴方向嚴格單向（Zero-Cycle DAG）：

```text
internal/i18n ➔ internal/config ➔ internal/protocol ➔ internal/session ➔ internal/mcp | internal/terminal | internal/tui ➔ cmd/muse
```

---

## 1. 套件與模組分層總覽

### CLI 入口（`cmd/muse`）
| 檔案 | 職責 |
|---|---|
| `cmd/muse/main.go` | 薄 CLI 入口、顯式 composition root（同步 `config.BuildVersion`、呼叫 `mcp.WireConfigHooks()` 與 `tui.WireSessionHooks()`）、子命令路由（`wizard`、`serve`、`login`、`status`、`send`、`terminal` 含 `terminal restart`、`update`、`shutdown`、`approvals`、`debug <subscribe\|history>`、`playbook`、`skills`、`autostart`；已移除 `restart-terminal`、`stop`、`probe-subscribe`、`probe-history` 頂層路由） |

### 基礎葉層（`internal/i18n`, `internal/config`）
| 套件 / 檔案 | 職責 |
|---|---|
| `internal/i18n/` | 全站多國語語系表（`zh-TW` / `en`）、`T()`/`Tf()`/`Category()` 與 AST 語系防漏守衛（零內部依賴） |
| `internal/config/paths.go` / `paths_*.go` / `atomic_*.go` / `perm_*.go` | `BuildVersion`、`MuseHomeDir`/`EnsureMuseHomeDir`、路徑正規化、junction 防護、原子寫入、跨平台 ACL helper、`ExeDir`、`SamePath`、`IsWithinRoot`、`IsTerminal`、`TruncateUTF8`、`HideCmdWindow` |
| `internal/config/config.go` | `muse-config.json` 讀寫、多進程磁碟優先合併（`mergeDiskConfigLocked`）、專案註冊與回呼 hooks（`OnProjectChanged`、`ServeRootFunc`、`ServeTokenFunc`） |
| `internal/config/security.go` | 機密檔案硬防線（`IsSensitivePath`/`CheckSensitiveFileAccess`）與敏感字串遮罩（`RedactSensitiveOutput`） |
| `internal/config/isolation.go` | 工具層 `project` 白名單解析與 git worktree 雙向驗證（`IsGitWorktreeOfAny`） |
| `internal/config/restart.go` / `restart_*.go` | TUI `/restart` 草稿與 session 狀態原子保存與扁平重啟（Unix `syscall.Exec`；Windows 單層 supervisor loop，`MUSE_RESTART_CHILD=1` / `RestartExitCode = 75`） |

### 上游協定層 / Anti-Corruption Layer（`internal/protocol`）
| 檔案 | 職責 |
|---|---|
| `internal/protocol/endpoints.go` | 官方逆向 Web/Gateway 端點常數、路由總表（`routes`）、`chat.subscribe` 事件解析與通用 JSON 欄位取值器 |
| `internal/protocol/wire_markers.go` | 上游內嵌標記常數與正則（`[[hatch_widget:...]]`、`[Choices shown...]`）與萃取/偵測 helper |
| `internal/protocol/wire_events.go` | `DeltaEvent`、`EventText`、`IsProactiveAssistantEvent`、`IsReplyEvent`、`PartialReplyText` 與型別化 RPC 入口（`FetchChatHistory`、`OpenChatStream`、`WriteFSChunk`） |
| `internal/protocol/wire_history.go` | 歷史事件強型別解碼（`DisplayWidget`、`HistoryAttachment`、`PresentationImage`、`BrowserTaskDetail`、`PresentationCard`、`HistoryRecord`、`DecodeHistoryEvents`、`ExtractEventSource`） |
| `internal/protocol/probe.go` / `probe_history.go` | 即時訂閱與歷史事件結構探針（由 `muse debug <subscribe\|history>` 呼叫，透過 `ProbeSessionResolver` 回呼與 `internal/session` 解耦） |
| `internal/protocol/testdata/` | 真實上游歷史事件契約 fixtures（`history_messages.json`，涵蓋 `hatch-web`、數字 Android `client_app_id`、自引用背景推播、`payload.widgets`、附件與各類 `delta.presentation`） |
| `internal/protocol/wire_contract_test.go` | 針對 `testdata/` fixtures 驗證強型別解碼與標記 helper 的契約測試 |
| `internal/protocol/acl_guard_test.go` | AST 邊界守衛測試：掃描 `cmd/`、`internal/session`、`internal/mcp`、`internal/terminal`、`internal/tui` 非測試 Go 檔，禁止出現任何未隔離的上游 wire 字面值 |
| `internal/protocol/auth.go` / `login.go` | Chrome TLS 指紋 HTTP client、cookie 讀寫、瀏覽器登入流程 |
| `internal/protocol/ws.go` / `noise.go` / `proto.go` / `gateway.go` | WebSocket、Noise XX 加密通道、frame 序列化與多工串流 RPC |
| `internal/protocol/approvals.go` | 核准請求解析與決定（`Approval`、`ParseApprovals`） |

### 業務領域層（`internal/session`）
| 檔案 | 職責 |
|---|---|
| `internal/session/sender.go` | `GatewaySender`：長連線管理、單次重連、過期 session（404）自癒、`AGENTS.md` 首次注入與歷史讀取 |
| `internal/session/sessions.go` / `session_recovery.go` / `chat.go` | Session 模型、消費 `protocol.DecodeHistoryEvents` 轉 `SyncMessage`、404 失效重建、串流 delta 收集與中斷 |
| `internal/session/attachments.go` / `presentation.go` | 圖片／附件上傳與下載、消費 `protocol.PresentationCard`／`BrowserTaskDetail` 做本地化與淨化渲染 |
| `internal/session/agents.go` / `skills.go` / `notify_identity.go` | `AGENTS.md` 常駐指令掃描/指紋、Agent Skills (`SKILL.md`) 與非預設 session 通知身份注入 |
| `internal/session/hc_sent.go` / `herdr.go` / `hc_status.go` | `muse-hc-sent.jsonl` 來源指紋、OSC 7501 狀態轉發、`<hc from="...">` 歸因與 `hc ls` 探測 |
| `internal/session/sanitize.go` | 中央顯示淨化管線（`SanitizeDisplay`、`SanitizeDisplayText`，消費 `internal/protocol/wire_markers.go`） |

### File MCP Server、長任務與 Daemon（`internal/mcp`）
| 檔案 | 職責 |
|---|---|
| `internal/mcp/serve.go` / `tools.go` / `exec.go` / `batch.go` | `127.0.0.1:8765` HTTP JSON-RPC、Bearer 認證、路徑沙箱、受控命令執行、合併後工具（`muse.job` / `muse.job_draft`）與批次工具（`parallel: true` 僅允許 `muse.read` 與 `muse.job` `list\|status\|read`） |
| `internal/mcp/jobs.go` / `jobs_store.go` / `closed_jobs.go` / `proc_*.go` | 本機長任務 Harness、`MUSE_HOME/jobs/jobs.json` 原子持久化、Closed Jobs 模式、job kill API、跨平台行程樹控制與終態喚醒 |
| `internal/mcp/approval_*.go` / `admin_transport*.go` / `admin_peercred_*.go` | Approval Gate 策略引擎（含 action-aware 風險分類與動態暴露閘控：`herdr.hc` 依 `PATH` 偵測 `hc`、`muse.job_templates`/`muse.job_run` 依 `closed_jobs.enabled` 或 `sealed`、`muse.exec`/`muse.job_start` 依 `deny_raw_exec`）、稽核紀錄、CAS 管理端點、peercred/ACL 分離 Admin IPC（`NewAdminMux()`）、`muse approvals` CLI（`trust` 更新基準 hash，不同於 TUI `/approvals unlock`）與核准後自動執行 |
| `internal/mcp/shutdown.go` | `muse shutdown`（無 `stop` 別名）與 `/shutdown` 優雅關閉協調 |
| `internal/mcp/daemon*.go` / `watchdog.go` / `autostart_*.go` / `update.go` | 背景 daemon 管理、breakaway 重啟、Windows 開機自啟與安全換版 |
| `internal/mcp/diff.go` | 本地 `muse.edit`/`muse.write` 變更 diff 記錄與純文字統計（零 UI 依賴） |

### 內嵌文件資源（`docs`）
| 檔案 | 職責 |
|---|---|
| `docs/embed.go` / `playbook.md` / `playbook-agent.md` | 透過 `go:embed` 將使用者與 Agent Playbook 編入執行檔（供 `muse playbook`、TUI `/help playbook` 與發行腳本使用） |

### 終端協定與互動介面（`internal/terminal`, `internal/tui`）
| 套件 / 檔案 | 職責 |
|---|---|
| `internal/terminal/terminal.go` | Herdr `hc` headless 終端模式（`<<<MUSE-RECEIVED>>>` / `<<<MUSE-REPLY-BEGIN/END>>>` 與 OSC 7501） |
| `internal/tui/` | Bubble Tea v2 互動 TUI：Editorial Studio 版面、漸層 ASCII Hero、寬螢幕側欄、多主題與 i18n、可編輯多行 Composer 與 paste chip（`tui_composer.go`）、本機核准 modal（`tui_local_approvals.go`）、`/approvals` 策略編輯器（`tui_approvals_editor.go`，Tab 4 為 `4: Closed Jobs` 共 7 項切換）、雙欄 `/jobs` 管理器（`tui_jobs_manager.go`）、16 個內建 slash 指令與兩層 `/settings` 子選單、統一 keymap、浮動 Slash 選單、13 層鍵盤分派鏈與滑鼠選字（透過 `tui.Run` 提供入口） |

---

## 2. TUI 狀態所有權與鍵盤焦點優先權

### 嵌入式子狀態（`internal/tui/tui_state.go`）
`tuiModel` 透過匿名嵌入將狀態劃分為 7 個明確職責區塊：
- `tuiScrollState`：捲動跟隨、wrapped 行座標與文字選取（`resetScrollToBottom()`）
- `tuiComposeState`：歷史紀錄、多行草稿、busy 佇列、Ctrl+R 搜尋、shell mode
- `tuiSyncState`：session 綁定、去重狀態、事件訂閱與退避計時（`resetSessionSync(now)`）
- `tuiApprovalState`：核准 picker 狀態（`approvalActive()`）
- `tuiOptionState`：互動選項按鈕與已回答/忽略集合（`resetOptions()`）
- `tuiActivityState`：spinner、audit feed 與本地 diff 緩衝（`recordDiffEntry(d)`）
- `tuiOverlayState`：補完選單、覆蓋面板、快捷鍵說明、檔案清單、skills 快取與 `hc` 狀態

切換或初始化 session 時統一呼叫 `m.clearSelection()`、`m.resetOptions()`、`m.resetSessionSync(now)`，避免漏清跨 session 殘留狀態。

### 鍵盤焦點優先權鏈（`internal/tui/tui_keys.go`）
所有 `tea.KeyPressMsg` 嚴格依下列順序流經分派鏈，高優先權 modal 攔截後不向下洩漏：

1. `handleApprovalKey`（遠端核准 picker modal，最高優先）
2. `handleLocalApprovalKey`（本機 Approval Gate modal，支援多筆切換，`F3` 開啟）
3. `handleApprovalEditorKey`（`/approvals` 策略與 Closed Jobs 編輯器）
4. `handleJobManagerKey`（雙欄 `/jobs` 管理器）
5. `handlePanelKey`（覆蓋面板，見 `internal/tui/tui_panel.go`）
6. `handleShortcutsKey`（`?` 快捷鍵說明）
7. `handleHistSearchKey`（`Ctrl+R` 反向歷史搜尋）
8. `handleOptionPromptKey`（未回答的互動選項列，僅在空草稿且無選單時接管導航/確認）
9. `handlePasteBurst`（非 bracketed paste 終端的貼上突發偵測與摺疊）
10. `handleGlobalComposeShortcut`（`Ctrl+R`、`Ctrl+G`、未開選單時的 `Ctrl+P`、`Ctrl+J`/`Alt+Enter`）
11. `handleCompletionKey`（`/`、`@` 與參數子選單）
12. `handleComposerKey`（`Ctrl+C`、`F2`、`F3`、`!`、`?`、捲動鍵、`Esc`、`↑/↓`、`Enter`）
13. 預設字元插入 `m.composer.Insert(text)` 並同步 shell mode 與補完狀態

---

## 3. 核心安全與一致性不變量

- **路徑與 Symlink 沙箱**（`internal/mcp/exec.go`）：所有檔案讀寫編輯皆先經 `resolveProjectRoot` 驗證專案白名單，再經 `resolveInRoot` + `evalSymlinksOrAncestor` 阻止 `..` 穿越與不存在路徑的祖先 symlink 逃逸。
- **Git Worktree 雙向驗證**（`internal/config/isolation.go`）：外部目錄必須同時滿足 `.git` 指向白名單專案 `.git/worktrees/<name>` 且其 `gitdir` 反向指向該目錄，防止偽造 `.git` 檔越權。
- **Bearer Token 執行緒安全與 Admin 通道分離**（`internal/mcp/serve.go`、`internal/mcp/admin_transport.go`）：`/mcp` 使用 `serveToken`（`muse-token.txt`），一律經 `GetServeToken`/`setServeToken`（由 `serveRootMu` 保護）存取並經 `requireBearerAuth` 常數時間比較。所有 `/admin/*` 端點僅掛載於獨立的 `NewAdminMux()`（Windows 預設 `127.0.0.1:8766` + `admin.addr`；Unix 使用 `0o600` socket + peer UID 驗證），永不掛載於 `:8765`，一律經 `requireAdminAuth` 驗證獨立 `admin-token.txt` 並拒絕 `Origin`、proxy/`Tailscale-*`/`X-Forwarded-*` 標頭與非 loopback `Host`。
  - 現行路由：`/admin/root`、`/admin/status`、`/admin/jobs`、`/admin/jobs/audit`、`/admin/jobs/`（kill）、`/admin/closed-jobs`、`/admin/closed-jobs/draft`、`/admin/closed-jobs/seal`、`/admin/closed-jobs/unseal`、`/admin/closed-jobs/run`、`/admin/outbox`、`/admin/outbox/`（ack/retry）、`/admin/shutdown`、`/admin/approvals/pending`、`/admin/approvals/decide`、`/admin/approvals/grants`（含 `/`）、`/admin/approvals/policy`、`/admin/approvals/policy/ack-reload`、`/admin/approvals/mode`、`/admin/approvals/heartbeat`。
- **多進程設定合併與鎖範圍**（`internal/config/config.go`）：寫回 `muse-config.json` 前經 `mergeDiskConfigLocked` 合併磁碟變更，其中 `AgentsInjected` 以磁碟紀錄為共享真相，避免背景/前景進程互蓋注入紀錄；`SetProject` 在釋放 `cfgMu` 後才呼叫 `OnProjectChanged`，避免 HTTP 同步 root 或 callback 重入造成 deadlock。
- **測試隔離**（`internal/{mcp,tui,session}/test_helpers_test.go`）：測試禁止直接裸改 `cfgVal`/`serveToken`；請使用 `withTempConfig`（自動將 `configPathOverride` 隔離至 `t.TempDir()`）、`withServeToken`、`withServeRoot`、`withFileMCPState`。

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

# 建置 SemVer 發行版執行檔與 SHA-256（輸出至 dist/，版本來源 VERSION）
task release:windows
```
