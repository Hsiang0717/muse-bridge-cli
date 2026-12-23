<p align="center">
  <img src="docs/assets/hero-banner.jpg" alt="muse-bridge-cli Hero Banner" width="100%" />
</p>

<h1 align="center">muse-bridge-cli</h1>

<p align="center">
  <strong>給雲端 Muse Agent 使用的單一執行檔本機橋接層、沙箱 File MCP 與事件驅動長任務 Harness</strong>
</p>

<p align="center">
  <a href="README.md">English README</a> ·
  <a href="#系統架構">系統架構</a> ·
  <a href="#tui-介面預覽">介面預覽</a> ·
  <a href="#延遲與長任務趨勢對照">趨勢對照</a> ·
  <a href="#mcp-工具清單">MCP 工具</a> ·
  <a href="#tui-指令與快捷鍵">TUI 指令</a> ·
  <a href="#快速開始">快速開始</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26" />
  <img src="https://img.shields.io/badge/Platform-Windows%20%7C%20Linux%20%7C%20macOS-1f2937?style=flat-square" alt="Platform" />
  <img src="https://img.shields.io/badge/Protocol-Noise%20XX%20%2B%20MCP-6366f1?style=flat-square" alt="Protocol" />
  <img src="https://img.shields.io/badge/Status-Beta%20v0.2.0--beta.1-3b82f6?style=flat-square" alt="Beta v0.2.0-beta.1" />
</p>

---

**`muse-bridge-cli`**（單一執行檔 `muse.exe`）將你的本機工作站變成 **雲端 Muse Agent** 的高可靠開發環境：在嚴格的專案根目錄沙箱下提供本機讀寫與執行能力，並由本機 Harness 扛住長任務監控與自動喚醒，避免雲端 Agent 回合卡死或逾時白跑。

### 核心特色

- **單一執行檔獨立運作（零外部必備依賴）**：內建 Bubble Tea TUI、背景 File MCP daemon 與原生本機 Job Harness；Herdr（`hc`）整合完全解耦為選用附加功能。
- **自動計時轉交 Harness（Auto-Detach）**：`muse.exec` 短指令直接同步回傳；一旦超過預設門檻（**20 秒**），不殺行程直接無縫轉交本機 Harness 背景接管（輸出零遺失），完成、失敗、逾時或卡住（`stalled`）時再透過 Noise XX `chat.stream` 主動推送 `[MUSE-JOB-EVENT]` 喚醒雲端 Muse Agent。
- **Approval Gate 核准閘門與分離 Admin IPC**：策略驅動的本機核准引擎（`internal/mcp/approval_*.go`）、具 peercred / ACL 隔離的 admin 通道、支援 CAS 存檔的 `/approvals` 策略編輯器、可多筆切換的本機核准視窗（`F3`）、`[MUSE-APPROVAL-EVENT]` 系統事件通知，以及核准後自動執行 `job_start`/`job_run`/`exec`。
- **多層本機安全防護**：路徑正規化與 junction / symlink 祖先沙箱、原子寫入、跨平台 ACL helper、git worktree 雙向驗證、常數時間 Bearer Token 認證、SHA-256 `if_match` 原子寫入防撞、Windows Job Object（`KILL_ON_JOB_CLOSE`）/ Unix PGID 整樹清理，以及 `.bat`/`.cmd` 參數安全檢查。
- **乾淨的 `~/.muse/` 目錄與 `MUSE.md`**：設定檔、憑證、token、日誌與 Muse 專用常駐指令（`MUSE.md`）集中管理於 `~/.muse/`（支援 `MUSE_HOME` 覆寫），專案內維持通用的 `AGENTS.md` / `CLAUDE.md` 與 Agent Skills（`SKILL.md`）。
- **逆向協議層獨立收口（ACL）**：所有官方 Web / Gateway 端點常數、wire 標記與事件／歷史解碼集中於 [`internal/protocol/endpoints.go`](internal/protocol/endpoints.go) 及同套件 ACL 模組（由 `acl_guard_test.go` 守衛），官方更新時只需維護極少數協議層程式碼。

---

## 系統架構

雲端 Muse Agent 是**有狀態的遠端 Agent**（而非傳統無狀態 LLM API）。程式碼採用嚴格的 6 層無循環 `cmd/` + `internal/` 分層（`internal/i18n → internal/config → internal/protocol → internal/session → internal/mcp | internal/terminal | internal/tui → cmd/muse`），並以兩條解耦通道完成雙向協作：

```mermaid
flowchart LR
    subgraph Cloud["雲端 Muse Agent"]
        Agent["有狀態雲端 Agent<br/>(記憶 / 瀏覽器 / 多 Session)"]
    end

    subgraph Local["本機工作站（單一 muse 執行檔）"]
        Daemon["muse serve 背景 Daemon<br/>127.0.0.1:8765"]
        Sandbox["路徑與 Worktree 沙箱<br/>internal/mcp/exec.go · internal/config/isolation.go"]
        Harness["本機長任務 Harness<br/>Job Object / PGID + 事件監控"]
        TUI["Bubble Tea TUI<br/>多 Session + /diff + 核准"]
        Home["~/.muse/<br/>config · cookies · token · MUSE.md"]
    end

    Agent -->|"Pull：MCP JSON-RPC<br/>(Tailscale Serve HTTPS)"| Daemon
    Daemon --> Sandbox
    Daemon -->|"超過 20s 自動轉交<br/>或 muse.job_start"| Harness
    Harness -->|"Push：[MUSE-JOB-EVENT]<br/>Noise XX Fire-and-Forget 喚醒"| Agent
    TUI <-->|"即時事件訂閱 + 對話<br/>(Noise XX WebSocket)"| Agent
    Daemon -.-> Home
    TUI -.-> Home
```

---

## TUI 介面預覽

<p align="center">
  <img src="docs/assets/tui-preview-zh.png" alt="muse-bridge-cli Editorial Studio TUI 截圖（Tokyo Midnight 深色主題）" width="100%" />
</p>

<sub>截圖由 <code>v0.1.0-beta.1</code> 實際 Bubble Tea TUI 輸出渲染而成（使用去敏示範資料；包含漸層 ASCII Hero、<code>Ctrl+B</code> 即時側欄、<code>You</code> / <code>Muse</code> / <code>系統事件</code> 語意回合與背景任務狀態）。<code>v0.2.0-beta.1</code> 新增 Bubble Tea v2、Approval Gate 視窗／編輯器、雙欄 <code>/jobs</code> 管理器與內嵌 Playbook。</sub>

---

## 延遲與長任務趨勢對照

遠端經由 WAN / Tailscale 呼叫本機 MCP 每通約有 **1.5–2.0 秒 RTT**。透過 `muse.batch` 批次執行與 **Auto-Detach 本機長任務 Harness**，能大幅壓低多步操作總延遲，並徹底消除長任務卡死或 60 秒逾時硬殺問題：

<p align="center">
  <img src="docs/assets/latency-trend.svg" alt="延遲與長任務阻塞趨勢圖" width="100%" />
</p>

```mermaid
xychart-beta
    title "多步讀寫流程總耗時：逐筆 MCP vs muse.batch（秒）"
    x-axis ["1 步", "3 步", "5 步", "8 步", "10 步"]
    y-axis "總耗時 (秒)" 0 --> 20
    line "逐筆呼叫 MCP (~1.75s RTT)" [1.8, 5.3, 8.8, 14.0, 17.5]
    line "muse.batch（單次往返）" [1.8, 1.9, 2.0, 2.2, 2.3]
```

| 痛點場景 | 傳統 File MCP | `muse-bridge-cli` |
|---|---|---|
| 10 步連續讀檔/改檔 | ~17.5 秒（10 次往返） | **`muse.batch` ~2.3 秒（降幅 87%）** |
| 2–10 分鐘建置 / 測試 | 卡死雲端回合、60 秒逾時硬殺 | **20 秒自動轉交背景 + 完成主動推回喚醒** |
| Windows 引號與編碼 | `cmd /C` 三層轉譯 + CP950 亂碼 | `argv` 陣列 + `shell: "pwsh"` UTF-16LE / UTF-8 |
| 逾時殘留孫進程 | `Process.Kill()` 留孤兒 | Windows **Job Object**（`KILL_ON_JOB_CLOSE`）/ Unix PGID |
| 雙邊協作改檔互蓋 | 盲目替換第一處 | SHA-256 `if_match` + `require_unique` + 原子寫入 |

---

## MCP 工具清單

監聽於 `127.0.0.1:8765/mcp`（Bearer Token 認證，搭配 `tailscale serve --bg 8765` 對外安全暴露）：

| 工具 | 說明 |
|---|---|
| `muse.read` | 根目錄受控讀檔 / 列目錄、8 MiB 防 OOM 上限、`format: "json"` 回傳 `sha256` 與行數 |
| `muse.edit` | 同目錄 tmp+rename 原子寫入，支援 `if_match`（SHA-256 防撞）、`require_unique`、`replace_all` 與 diff 記錄 |
| `muse.write` | 原子覆寫或附加寫入，自動建立父目錄 |
| `muse.exec` | 支援 `argv` 陣列（無 shell + `.bat/.cmd` 防呆）、`shell: "pwsh"`（UTF-16LE `-EncodedCommand` + 長腳本回退）、`stdin`、`cwd` 沙箱、`format: "json"` 與 **20 秒自動轉交** |
| `muse.job_start` | 原生背景長任務，OS 事件阻塞等待、`timeout_seconds`、`idle_timeout_seconds`（無輸出 `stalled` 警告）與終態 `[MUSE-JOB-EVENT]` 主動喚醒 |
| `muse.job` | 管理背景任務（依專案範圍），必填 `action`：`"list"` / `"status"` / `"read"` / `"kill"`。`list`/`status`/`read` 為唯讀（支援 `offset`/`limit` 或 `tail_lines` 分段讀 log，可用於 `muse.batch` `parallel: true`）；`kill` 中止整棵行程樹（`high_risk`、不可逆，需單次核准） |
| `muse.job_templates` | 列出使用者定義的 Closed Jobs 範本與參數結構（唯讀；僅於 `closed_jobs.enabled` 為 true 或狀態為 `sealed` 時暴露） |
| `muse.job_draft` | 讀取或更新協作編輯中的 Closed Jobs 草稿，必填 `action`：`"get"` / `"set"`（須由人類封存後才可執行範本；除非明確設為 `hidden` 否則保持暴露） |
| `muse.job_run` | 依名稱與驗證參數執行已封存的 Closed Jobs 範本（純 `argv` 無 shell；僅於 `closed_jobs.enabled` 為 true 或狀態為 `sealed` 時暴露；異動型需單次核准並自動執行） |
| `muse.batch` | 單次往返執行最多 32 個 MCP 操作（共享 `project`、`stop_on_error`、2 MiB 輸出上限、原子 pre-flight 核准檢查；純唯讀操作可設 `parallel: true`：`muse.read`、`muse.job` 的 `action: list\|status\|read`） |
| `herdr.hc` | 選用 Herdr（`hc`）整合介面（未設 `exposure` 時依 `PATH` 是否有 `hc` 自動開關；明確設 `"exposed"` / `"hidden"` 可覆寫） |

**工具暴露閘控（Exposure Gating）：** `closed_jobs.deny_raw_exec` 生效時會隱藏 `muse.exec` 與 `muse.job_start`。`herdr.hc` 在 `exposure` 未設定時會依 `PATH` 是否有 `hc` 自動隱藏或暴露（明確 `"exposed"` 強制顯示，`"hidden"` 一律隱藏）。`muse.job_templates` 與 `muse.job_run` 僅在 `closed_jobs.enabled` 為 true 或狀態為 `sealed` 時暴露；`muse.job_draft` 除非明確設為 `"hidden"` 否則保持暴露。

**本機 Admin 控制通道（永不掛載於 `:8765`）：** 獨立實體隔離的 listener — Windows 預設 `127.0.0.1:8766`（動態 fallback 並寫入 `MUSE_HOME/admin.addr`），macOS/Linux 使用 `0o600` Unix domain socket 並驗證 peer UID（`SO_PEERCRED` / `LOCAL_PEERCRED`）。統一以獨立 `admin-token.txt` Bearer Token 驗證，拒絕瀏覽器 `Origin`、`Forwarded` / `Tailscale-*` / `X-Forwarded-*` 標頭與非 loopback `Host`。
- 核心與任務：`/admin/root`、`/admin/status`、`/admin/jobs`、`/admin/jobs/audit`、`/admin/jobs/<id>/kill`、`/admin/shutdown`
- Closed Jobs 與 Outbox：`/admin/closed-jobs`、`/admin/closed-jobs/draft`、`/admin/closed-jobs/seal`、`/admin/closed-jobs/unseal`、`/admin/closed-jobs/run`、`/admin/outbox`、`/admin/outbox/<id>/<ack|retry>`
- 核准管理：`/admin/approvals/pending`、`/admin/approvals/decide`、`/admin/approvals/grants`、`/admin/approvals/grants/<id>`、`/admin/approvals/policy`、`/admin/approvals/policy/ack-reload`、`/admin/approvals/mode`、`/admin/approvals/heartbeat`

---

## TUI 指令與快捷鍵

### 內建斜線指令（`/`）

| 指令 | 說明 |
|---|---|
| `/help [playbook\|playbook agent]` | 顯示指令、快捷鍵與內嵌使用者／Agent Playbook（CLI 為 `muse playbook [--agent\|--path]`） |
| `/project [路徑\|名稱]` | 列出或切換專案（File MCP 根目錄與專案 Session 即時跟隨） |
| `/session [list\|new <名稱>\|<名稱>\|default\|main]` | 管理 Agent 實例：列出、切換檢視、開隔離 sub-agent、回專案預設或主對話 |
| `/status` | 查看目前專案、Session、File MCP daemon 與選用 `hc` 狀態 |
| `/settings [theme\|lang\|bell\|sidebar\|diff]` | 偏好設定（兩層子選單）：`theme <名稱>`、`lang <代碼>`（會持久化；`MUSE_LANG` 優先）、`bell <on\|off>`、`sidebar`、`diff <expand\|collapse>` |
| `/jobs [job-id]` | 開啟雙欄 `/jobs` 管理介面（`F4`；進行中與 Closed Jobs 分頁、中止任務與 log 檢視） |
| `/approvals [status\|edit\|lock\|unlock\|pause\|revoke]` | 管理 Approval Gate 策略（CAS 編輯器分頁 4：`Closed Jobs`）與執行期狀態（TUI `/approvals unlock` 解除執行期 `panic_lock`，不同於 CLI `muse approvals trust` 更新政策基準 hash） |
| `/diff` | 檢視近期本機 `muse.edit` / `muse.write` 修改 diff（預設展開/摺疊改由 `/settings diff` 控制） |
| `/search <關鍵字>` | 搜尋目前畫面內容 |
| `/export [路徑\|copy]` | 匯出對話為 Markdown 檔，或 `copy` 複製上一則回覆到剪貼簿 |
| `/agents [reload]` | 查看已載入的 `MUSE.md` / `AGENTS.md` / `CLAUDE.md` 清單，或強制下一則重新注入 |
| `/skills [名稱] [參數]` | 列出或呼叫 Agent Skills（`SKILL.md`，亦可直接用 `/<skill名稱>` 呼叫） |
| `/clear` · `/restart` · `/shutdown` · `/quit` | 清除畫面、就地重啟 TUI（更新後保留草稿與 Session 套用新版）、優雅關閉 daemon 與 TUI（CLI 為 `muse shutdown`，無 `stop` 別名）或離開 |

亦可於 `<專案>/.muse/commands/<名稱>.md` 或 `~/.muse/commands/<名稱>.md` 新增自訂指令模板（`$ARGUMENTS` 會自動代入參數）。

### 常用快捷鍵

- **選單與補完**：`/` 或 `Ctrl+P`（指令面板，支援 `→`/`←` 進出兩層子選單；`Esc`/`←` 逐層退回）、`@`（專案檔案模糊搜尋）
- **多行與佇列**：Bubble Tea v2 可編輯多行 Composer，支援原生 `Shift+Enter`、`Ctrl+J` / `Alt+Enter`（換行）、貼上 chip（`Ctrl+O` 展開）、`Enter`（送出，回覆中自動排隊；空輸入框按 `Esc` 收回最新排隊訊息）
- **進階模式**：空輸入框按 `!`（本機 shell 模式直接執行指令）、`Ctrl+B`（開關側欄，或 `/settings sidebar`）、`Ctrl+R`（反向歷史搜尋）、`Ctrl+G`（開啟外部編輯器 `$EDITOR`）、`F1`/`?`（快捷鍵總覽）、`F2`（重開遠端待核准視窗）、`F3`（開啟本機 Approval Gate 核准視窗，支援多筆切換）、`F4`（開關 `/jobs`）
- **捲動與複製**：滑鼠滾輪 / 右側卷軸 / `PgUp`/`PgDn` 捲動；拖曳反白放開自動複製（系統剪貼簿 + OSC 52，`Ctrl+Shift+C` 一律複製）

---

## 快速開始

### 1. 從原始碼建置

需要 Go 1.26+（或透過內附 `Taskfile.yml` 使用 Docker `golang:1.26`）：

```bash
go build -ldflags "-X main.buildVersion=$(git rev-parse --short HEAD)" -o muse ./cmd/muse
```

在 Linux/macOS 交叉編譯 Windows 版：

```bash
GOOS=windows GOARCH=amd64 go build -ldflags "-X main.buildVersion=$(git rev-parse --short HEAD)" -o muse.exe ./cmd/muse
```

或使用發行腳本建置含 SemVer 與 SHA-256 校驗檔的產物至 `dist/`（版本來源 `VERSION`）：

```bash
# Windows（偏好原生 go，否則使用 WSL docker-debian golang:1.26）
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts/release.ps1 -Verify

# Linux / macOS / Docker
sh scripts/release.sh
```

### 2. 常用指令

```bash
# 互動精靈：瀏覽器自動登入 -> 啟動背景 MCP daemon -> 開啟 TUI
./muse /path/to/your/project

# 僅執行背景 File MCP daemon（無介面）
./muse serve /path/to/your/project

# 檢查登入狀態、Noise XX Gateway 連線、Session 與版本
./muse status

# 送出訊息（--wait 0 為 fire-and-forget 立即返回）
./muse send "建置已完成" --session my-project --wait 0

# 其他常用 CLI 指令
./muse approvals <status|lint|diff|trust|reset|allow-dir>   # trust 更新政策基準 hash（不同於 TUI /approvals unlock）
./muse terminal restart [--name muse]                       # 重啟 Herdr hc terminal
./muse debug <subscribe|history> [flags]                    # 唯讀上游訂閱與歷史事件探針
./muse shutdown                                             # 優雅關閉（保留 autostart，無 stop 別名）
```

### 3. 設定與資料目錄（`~/.muse/`）

所有執行期設定與狀態統一集中在 `~/.muse/`（可用環境變數 `MUSE_HOME` 覆寫）：

```text
~/.muse/
├── MUSE.md            # 全域 Muse 專用常駐指令
├── muse-config.json   # 專案清單、目前專案、各專案綁定的 session
├── cookies.txt        # 瀏覽器登入憑證（0600，切勿提交）
├── muse-token.txt     # File MCP Bearer Token（0600，切勿分享）
├── browser-profile/   # 登入專用瀏覽器設定檔
├── commands/          # 全域自訂斜線指令（*.md）
├── skills/            # 全域 Agent Skills（<名稱>/SKILL.md）
├── muse-audit.log     # File MCP 與長任務通知稽核日誌
└── muse-diff.log      # 供 TUI /diff 面板檢視的精簡 diff 紀錄
```

常駐指令載入順序（後者覆蓋前者）：`~/.codex/AGENTS.md` → `~/.claude/CLAUDE.md` → `~/.agents/AGENTS.md` → `~/.muse/MUSE.md` → `<專案>/AGENTS.md` → `<專案>/CLAUDE.md` → `<專案>/MUSE.md`。

---

## 開發與驗證

專案內建跨平台驗證入口（[`Taskfile.yml`](Taskfile.yml)）：

```bash
task verify:fast          # go vet + fail-fast 短測試
task verify:scope -- TestExecAutoDetach
task verify:full          # Linux + Windows go vet、-race 測試、Windows 建置檢查
task verify:smoke         # 建置暫存執行檔並驗證 CLI 基本契約
task release:windows      # 建置含 SemVer 與 SHA-256 的 Windows 發行版至 dist/
```

詳細模組分層與安全不變量見 [`docs/architecture.md`](docs/architecture.md)。

---

## 安全提醒

- **切勿提交或外洩** `cookies.txt`、`muse-token.txt`、`muse-config.json`、`browser-profile/` 或 `*.log`（均已列於 [`.gitignore`](.gitignore)）。
- 本專案為 Beta 階段的個人工作流獨立實作；上游協議定義已收口於 [`internal/protocol/endpoints.go`](internal/protocol/endpoints.go)（由 `internal/protocol/acl_guard_test.go` 守衛邊界），便於隨官方更新局部調整。

---

## Star 趨勢圖

<a href="https://www.star-history.com/#Hsiang0717/muse-bridge-cli&Date">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Hsiang0717/muse-bridge-cli&type=Date&theme=dark" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=Hsiang0717/muse-bridge-cli&type=Date" />
   <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=Hsiang0717/muse-bridge-cli&type=Date" />
 </picture>
</a>
