# HITL 授權閘門設計（Approval Gate）

> **狀態備註（`refactor/simplify-commands`）**：本檔保留初期設計脈絡。現行實作已合併並更名：`muse.job_status`/`read`/`kill`/`list` → `muse.job`（`action: "list"|"status"|"read"|"kill"`）、`muse.job_draft_get`/`set` → `muse.job_draft`（`action: "get"|"set"`）、CLI `muse approvals unlock` → `muse approvals trust`（區別於 TUI `/approvals unlock` 的 `panic_lock`）、TUI `/lang` → `/settings lang`。

狀態：設計稿 **v4**，2026-12-22 經四位資安專家（應用安全與威脅建模、身分驗證與協定安全、可用安全與人因、Windows 端點與維運）與 macOS / Linux 跨平台研究整合定稿。尚未實作。

> **給一般使用者的白話一句話**
> 這是防止 AI 手滑、並在關鍵動作前請你親眼確認的**安全閥**，不是把程式完全關起來的**沙箱**。只要你核准執行（或允許它在專案裡改程式又自動跑測試），該程式仍擁有跟你帳號一樣的電腦權限。

---

## 1. 目標、界線與設計決策

- file MCP 目前的信任邊界是常駐指令與 agent 自律：`exec` 以使用者權限執行、不是 sandbox。本設計在 daemon 工具分派層（`internal/mcp`）加一層強制授權閘門，敏感操作須經使用者確認才執行（human-in-the-loop）。
- 官方 Muse 核准卡（付款、憑證、egress approval）由伺服器定義，本設計不偽造；它走既有 `egress.approvals` / `egress.approval.decide`。本閘門是 `muse.exe` / `muse` 本機授權，兩者在畫面上必須明確區分。
- 核心原則：**決定必須來自使用者的本機操作（或經嚴格驗證的對話決定），daemon 自己驗證**。agent 轉述「使用者同意了」不算數；MCP 工具呼叫無法冒充本機 admin。
- 失敗一律 **fail-closed**：政策檔損壞、完整性校驗失敗、分類器例外、路徑無法正規化時，非 `allow` 操作一律拒絕或進入鎖定模式，並在 TUI 與稽核紀錄說明原因。
- 本版鎖定的四項關鍵決策：
  1. **Phase 1–3 採 Global 政策與純記憶體 Global Grant**：現有 file MCP 不帶可信的呼叫者身分（`notify_session` 由 agent 自填，可偽造）。在確認上游平台支援多組不可偽造憑證並完成 Phase 4 前，不得以 `notify_session` 作為授權、grant 或工具揭露的隔離鍵；Phase 1–3 grant **僅存記憶體**，重開或更新 daemon 自動歸零（消除重啟時磁碟基準 hash 衝突與過期風險）。
  2. **`reason`、`scope`、`risk`、`expected` 四欄聲明在所有 `muse.exec` / `muse.job_start` 呼叫一律必填**（不論判定結果為 `allow`/`ask`/`deny`）。此為破壞性 schema 變更，實作期須同步更新 `AGENTS.md`、`examples/MUSE.md` 與既有測試。
  3. **職責分離：政策與名單對 Muse 永遠唯讀（去敏摘要）、寫入硬性 `deny`（不彈 `ask`）**：即使使用者在對話中明確要求修改政策、白名單或工具揭露清單，muse 也改不動，只能說明目前規則並引導使用者於 TUI `/approvals` 或手動編輯完成。
  4. **`nonce` 絕不交給 agent、Admin 控制面實體脫離 Tailscale**：`/admin/*` 不與對外的 `/mcp` 共用 port；授權憑證 `nonce` 只留在 daemon / 本機 TUI 通道。

---

## 2. 工具分類、目錄白名單與政策（單一事實來源）

### 2.1 工具分類（涵蓋 `internal/mcp/tools.go:ToolDefs()` 全部 **11** 個工具）

| 類別 | 工具 | 預設模式 | 備註 |
|---|---|---|---|
| `read` | `muse.read` | 依目錄白名單（未列入：`ask`） | 命中黑名單改走黑名單模式 |
| `job_read` | `muse.job`（`action: "list"\|"status"\|"read"`） | `allow` | 已補齊同專案驗證 |
| `write` | `muse.write`、`muse.edit` | 依目錄白名單（未列入：`deny`） | 控制檔/黑名單寫入硬性從嚴 |
| `exec` | `muse.exec`、`muse.job_start` | 依目錄 `exec_cwd` + §3 風險分級 | 閘門在 `toolExec` 進入點、`buildExecCmd` 與 auto-detach **前**對原始指令判定一次 |
| `job` | `muse.job`（`action: "kill"`） | `ask` | 終止背景程序樹（已同專案驗證） |
| `herdr` | `herdr.hc` | 唯讀 allowlist 子命令 `allow`；其餘一律 `ask`（預設**僅單次確認**） | `attach` 檢查改不分大小寫且禁前置全域旗標與 `stdin`；`send` 等可間接執行指令者預設**禁用時效/持續 grant** |
| `batch` | `muse.batch` | 全批 pre-flight 逐 op 判定 | 詳見 §2.4（巢狀 `muse.batch` 維持拒絕） |

每類別支援三種模式：`allow`（直接執行）、`ask`（建立 pending 等待確認）、`deny`（直接拒絕，回 `approval_denied` 與白話教學）。

`herdr.hc` 唯讀 allowlist（集中常數管理，實作前對齊 `hc --help`）：例如 `ls`、`list`、`status`、`read`、`logs`、`inspect`、`info`（禁止前置全域旗標與 `stdin`）；任何寫入/送訊/控制或未知子命令 fail-closed 為 `ask`。

### 2.2 目錄白名單、黑名單與控制檔保護

- **與既有專案邊界的銜接**：呼叫須先通過 `cfg.ResolveProjectRoot(project)`（註冊專案清單與雙向 git worktree 檢查，見 `internal/config/isolation.go`）與 `ResolveInRoot`（symlink/ancestor 收斂，見 `internal/mcp/exec.go`）；白名單在其上再疊加細粒度權限，**兩者皆須通過（交集語意）**。
- **白名單項目**：`{path, read: allow|ask|deny, write: allow|ask|deny, exec_cwd: allow|ask|deny}`，可巢狀，**最深層匹配贏**；未列入路徑預設 `read=ask`、`write=deny`、`exec_cwd=deny`。
- **單一黑名單 SSOT**：直接擴充既有 `internal/config/security.go`（`sensitiveExactNames` + `RedactSensitiveOutput`）：
  - 系統/憑證：`~/.ssh/`、`*.pem`、`*.key`、`.env`、`cookies.txt`、token/secret 檔、既有 `muse-agent-token.txt`、`muse-config*`。
  - **Muse 自身控制檔與稽核檔（寫入一律硬性 `deny`，絕不彈 `ask`）**：`cfg.MuseHomeDir()` 下的 `approval-policy.json`、`approval-grants.json`、`muse-token.txt`、`admin-token.txt`、`muse-audit.log`、`muse-diff.log`、`approval-audit.jsonl`（以及專案 `.muse/approval-policy.json`）。
  - **讀取限制**：`muse-token.txt`、`admin-token.txt`、`muse-agent-token.txt`、`cookies.txt` **讀寫皆硬性 `deny`**；政策與名單檔亦禁止直接讀原始 JSON（改透過 §6.1 去敏摘要回傳非機密設定與修改教學，防止完整黑名單 regex 外洩被探測繞過）。
- **自動執行設定／Hook 檔（白名單內仍預設 `write = ask`）**：為了防堵「寫檔後透過 `normal` 指令或 git 觸發任意程式」的 hook 注入，即使在 `write=allow` 的專案目錄內，修改下列檔案仍預設須經單次確認（TUI 可依需求調整）：`.git/hooks/**`、`.git/config`、`.vscode/**`、`.github/workflows/**`、`Taskfile.yml`、`Makefile`、`package.json`、`pyproject.toml`、`conftest.py`、`build.rs`、`*.ps1`、`*.bat`、`*.cmd`（註：修改既有 `*_test.go` 等測試檔仍屬日常開發，故於 §12 保留「測試腳本可間接執行程式」的提醒）。
- **竄改偵測與友善復原**（搭配「允許人手動編輯」）：
  - hash 計算前先**剝除 UTF-8 BOM 並正規化 `\r\n` → `\n`**，避免記事本 / VS Code 存檔格式差異誤觸鎖定。
  - **格式損壞（JSON/schema 無效）**：立即進入硬鎖定模式（全部改 `ask`/`deny`，保留唯讀），並在 TUI 提示修復方式。
  - **合法格式但 hash 不符**：不直接假設中毒，於 TUI 顯示**變動摘要**與簡單二選一：**「我剛自己改過，套用新設定」** vs **「不是我改的，保持鎖定並看紀錄」**。
  - 提供本機終端指令 `muse approvals status|lint|diff|trust|reset|allow-dir`（不依賴 HTTP token，直接本機互動確認），避免 `admin-token.txt` 遺失、打錯設定鍵名或誤鎖時無法排查復原。
  - **設定檔 Lint 與單一驗證核心（SSOT）**：daemon 載入、TUI `/approvals` 存檔、`muse approvals lint [path]`、`diff` 與 `trust` **全部共用同一個純函式 `ValidatePolicy(raw, opts)`**（依 `i18n.CurrentLang()` 輸出白話說明，支援 `zh-TW` / `en` + `--json` 固定英文 key/code；exit code：`0` 通過 / `1` Error 擋下套用 / `2` 僅 Warning 提醒確認）：
    - **Error（擋下套用）**：JSON 語法（含行號）、**禁止未知欄位（`DisallowUnknownFields`，防拼錯鍵名靜默失效）**、不存在的工具名（對齊 11 個 `ToolDefs()`）、非法 enum、regex 編譯失敗、`pending_ttl`/`exec_ttl` 為 `0`/負數/格式錯/超上限、控制檔或 token 被試圖移出硬性黑名單、相對路徑、`\\.\` / ADS 裝置路徑。
    - **Warning（提醒確認）**：`high_risk`/`destructive`/`auto_exec_config_write_mode` 設 `allow`、`allow_persistent: true`、`max_grant_ttl > 4h`、過寬 regex（如 `.*`）、**被遮蔽的規則**（如被上層黑名單蓋掉的白名單、`hidden` 工具仍寫 `allow_grant`）、目錄不存在/symlink/junction、跨平台提示（Windows 8.3 / macOS NFD / Linux 大小寫 / UTF-8 BOM）、自我鎖死提醒（全部工具 `hidden`/`deny` 或無有效目錄），以及 Phase 4 專案覆寫 `.muse/approval-policy.json` 試圖放寬使用者規則時列出將被自動收窄的項目。
    - `muse approvals diff` 則以白話列出「目前生效設定」與「編輯後檔案」的差異與風險變化，確認後才更新基準 hash 套用。
- **`exec` 參數路徑掃描定位**：`cwd` 受白名單 `exec_cwd` 硬性檢查；指令參數中的路徑僅作**啟發式風險升級訊號**（指向黑名單或白名單外即升至高風險確認），非硬性邊界（shell 變數展開、`~`、腳本內部存取無法靜態完全解析）。

### 2.3 規則優先序、單一工具覆寫與專案覆寫

單一層級由上而下先匹配先贏：
1. 硬性黑名單（token / 控制檔 / 稽核檔）
2. 路徑黑名單與自動執行設定／Hook 檔（`write = ask`）
3. 使用者自訂指令 `deny` / `ask` / `allow` pattern（argv 前綴或 regex；`deny > ask > allow`）
4. **個別 MCP 工具覆寫（`tools.<tool_name>`）**：未設定時繼承所屬類別與全域時效；設定後可細調單一工具：
   - 授權與揭露：`mode: allow|ask|deny`、`exposure: exposed|hidden`
   - 時效與臨時許可：`pending_ttl`（預設繼承全域 `10m`）、`exec_ttl`（預設繼承全域 `5m`）、`allow_grant: bool`、`max_grant_ttl`（預設 `1h`）、`allow_persistent: bool`（預設 `false`，避免誤設成永久放行）
   - *時效硬邊界*：`pending_ttl` / `exec_ttl` 不可設為 `0` 或無限；專案層級覆寫（Phase 4）合併一律取 `min`（只能縮短不能延長）。
   - 例如：
     - 允許改舊檔（`muse.edit = allow`），但建新檔要問（`muse.write = ask`）
     - 前景 `muse.exec` 依風險分級，但背景 `muse.job_start` 一律先問且 `allow_grant: false`
     - 允許列任務（`muse.job_list = allow`），但讀任務 log 怕含機密先問（`muse.job_read = ask`）
     - 緊急工具（`muse.job`、`herdr.hc`）可將 `pending_ttl` 壓短為 `2m`、`exec_ttl` 壓短為 `1m`
   - *安全底線*：單一工具設成 `allow` **仍不得**突破第 1–2 層黑名單、目錄白名單，或將 `destructive` / `high_risk` / `herdr.hc send` 的強制單次確認放寬（除非同時在進階設定明確修改風險等級規則）。
5. 目錄白名單（最深層匹配）+ 類別/風險等級預設模式

可選專案層級覆寫 `.muse/approval-policy.json`（Phase 4，可進 repo），合併時**只能更嚴、不能更鬆**：
- 授權模式：`deny > ask > allow`
- 工具揭露：`hidden > exposed`
- 逾時 / Grant TTL：取 `min`
- 白名單目錄：取交集（專案檔不得新增使用者未允許的目錄或放寬權限）
- 黑名單 / `deny` pattern：取聯集

### 2.4 `muse.batch` 語意（原子預檢）

- **全批 pre-flight 預檢**：在執行任何子 op **前**，先對所有 `ops` 完成 schema 驗證（含 `muse.exec`/`muse.job_start` 必填四欄聲明）、路徑正規化與政策判定。
- **禁子 op 夾帶 `approval_id`**：防止繞過整批 `op_hash` 核對。
- **禁混批寫入與自動放行執行**：若同一批同時含 `write`/`edit` 與會自動放行的 `exec`/`job_start`，**整批強制升為 `ask`**（避免前序寫檔落地後執行端才失敗或構成「寫完即跑」繞過）。
- 若任一 op 為 `deny` → 整批回 `approval_denied`（列被拒 index 與白話原因），不執行任何 op。
- 若任一 op 為 `ask`（含 `parallel: true` 時某筆 `muse.read` 命中敏感路徑）→ 整批不執行，建立**單一** pending（列出需確認的 op，風險取最高級），核准後帶**單一 `approval_id`** 與完整原始 `ops` 重呼叫。

---

## 3. `exec` 風險分級（拆開日常與高風險，減少疲勞）

分類器一律在 `buildExecCmd` **之前**分析原始 `spec.Command` / `spec.Argv`（避免 `exec.go` 內部組裝旗標干擾判定）；規則集中於 `internal/mcp/approval_classify.go`，附表驅動測試。無法判定或例外一律 fail-closed 至 `high_risk` / `sensitive`。

| 內部級別 | 畫面給一般人看的白話標籤 | 預設模式 | 涵蓋範例 | 允許時效 Grant？ |
|---|---|---|---|---|
| `safe` | **唯讀查詢（低風險）** | `allow` | **嚴格「子命令 + 旗標白名單」**，不走殼層：`git status/log/diff/show`、`rg`、`fd`、`ls`/`cat` 等。**明禁**可執行外部指令或跨目錄旗標：`rg --pre`、`fd -x/-X`、`git -c`/`-C`/`--git-dir`/`--work-tree`/`--exec-path`/`--ext-diff`（命中即升至高風險） | — |
| `normal` | **建置／測試（會在專案內執行程式）** | `allow`（可調 `ask`） | `go build/test`、`task verify*`、`pnpm test/build`、`uv run pytest` | — |
| `routine_change` | **例行開發異動（需要確認）** | `ask` | `git commit`、`git push`、專案內安裝依賴（`pnpm add`/`uv add`） | 可選短時效（預設 1h） |
| `high_risk` | **高風險／系統與對外操作** | `ask` | 部署（`muse update`）、網路下載執行（`curl\|sh`、`irm\|iex`）、改系統設定（registry/autostart/`schtasks`/`launchctl`/`systemctl`/`crontab`）、`sudo`/`doas`/`pkexec`/`su`、`osascript`、`pwsh -EncodedCommand`、命令串接含不明指令、觸及黑名單/白名單外路徑 | **否（僅單次確認）** |
| `destructive` | **不可復原操作（刪除／覆蓋／終止）** | `ask` | `rm`、`trash`、`del`/`erase`/`rd`/`rmdir`/`Remove-Item`/`ri`/`Clear-Content`、`find -delete/-exec`、`tar --to-command`、`xargs`、`sed -i`/`e`、`awk system()`、`git reset --hard`/`clean -fd`、磁碟格式化、關機/重啟、結束程序（`Stop-Process`/`taskkill`/`kill`）、`reg delete`、動態執行（`iex`/`Invoke-Expression`/`eval`/`exec`） | **否（僅單次確認）** |

> 註：內部保留 `safe` 命名以維持設定檔穩定，但 **UI 絕不呈現「安全」二字**，避免與非沙箱界線矛盾。若 `normal` 搭配「修改專案內測試/建置腳本」，仍可能間接執行任意程式碼（見 §11）。

---

## 4. 核准流程、三重時效性與狀態機

```
agent 呼叫工具
  → schema 驗證（exec / job_start 必檢四欄聲明：reason / scope / risk / expected）
  → 若帶 approval_id：
      加鎖檢查 {id, state, exec_expires_at, op_hash}
        - approved_once 且未過期且 op_hash 一致：原子轉 consumed → 執行 + audit
        - 已 consumed / denied / expired / op_hash 不符：拒絕（須重新申請）
  → 否則依政策 + 記憶體有效 grant 判定：
      - allow（政策或命中有效 allow grant）：執行 + audit
      - deny（政策或命中有效 deny grant）：回 approval_denied(去敏教學) + audit
      - ask：檢查全域 pending 上限（防洗版疲勞）與是否有在線 TUI
             若無在線 TUI：直接回 approval_unavailable（避免盲等 10 分鐘）
             否則建立 pending {id, nonce(僅內部/TUI), op_hash, category, risk, facts, agent_note, summary, created_at, expires_at=+10min}
             回 agent approval_required {id, summary, expires_at}（★不含 nonce★）
             TUI 經獨立 admin 通道取得 pending + nonce 並彈出 modal
  → 使用者決定（本機 TUI admin API；或 Phase 2 受信任通道）
      - 加鎖狀態轉換，第一個決定贏，後到者忽略並回報 already_decided
      - 只准這一次：pending → approved_once（exec_expires_at=+5min；執行後 consumed）
      - 時效核准（如 1 小時）：pending → approved_once + 寫記憶體 allow grant（僅 routine_change 等允許類別）
      - 持續核准（進階／需二次確認）：pending → approved_once + 寫記憶體 allow grant（至手動撤銷或重啟）
      - 拒絕 / 持續拒絕：pending → denied（可選寫記憶體 deny grant）
      - 逾時：pending → expired；approved_once 逾時未執行 → expired（回白話訊息提示重新確認）
```

### 4.1 三重時效性與預設精簡選項

所有審核皆有明確時效控制，到期自動失效、**不自動續期**，執行期 TTL 同時檢查 monotonic duration 與 wall-clock（防系統時鐘回撥）：
1. **Pending 等待時效**：預設 **10 分鐘**（`pending.expires_at`，可調），逾時轉 `expired` 等同拒絕。
2. **`approved_once` 執行時效**：按下核准後，預設 **5 分鐘**（`exec_expires_at`，可調）內須完成重呼叫，逾期作廢並顯示白話說明：「*已超過 5 分鐘尚未執行，核准已自動作廢，如需執行請重新確認。*」
3. **Grant 時效**：僅限允許的類別（如 `routine_change`、`write`）；`high_risk`、`destructive` 與 `herdr.hc send` 預設**強制僅提供單次確認 / 拒絕**。

預設彈窗只呈現 **3 個主要選項**（降低選擇疲勞）：
- **只准這一次（建議）**
- **接下來 1 小時允許同類**（僅非高危/非不可復原操作顯示）
- **這次拒絕**

`15 分鐘` / `4 小時` / `持續核准（需二次確認並標明全域範圍）` / `持續拒絕` 收進 **「更多選項」**。

### 4.2 `op_hash` 正規化契約

`op_hash = sha256(canonical_json(payload))`，涵蓋欄位：
- 工具名 `tool`
- 正規化後的 `project`（`internal/config/isolation.go` 名稱匹配分支亦須統一經 `EvalSymlinks`）
- 語意與控制欄位：
  - `read`/`write`/`edit`：正規化絕對路徑、`offset`/`limit`、`content`/`mode`、`old_text`/`new_text`/`if_match`/`replace_all`/`require_unique`
  - `exec`/`job_start`：`command`/`argv`/`shell`、正規化 `cwd`、`stdin`、**四欄聲明（`reason`/`scope`/`risk`/`expected`）**、`timeout_seconds`（鎖定上限）、`detach_after_seconds`（開關/值）、`notify_session`
  - `job_kill`：`job_id`
  - `herdr.hc`：`args`、`stdin`
  - `batch`：依輸入順序排列之所有子 op 正規化 payload + `parallel` + `stop_on_error`
- 排除的非語意欄位：`label`、`format`（不影響副作用與通知去向）。

### 4.3 競態、重啟與跨裝置選項（Phase 2）

- **原子消費**：`approved_once → consumed` 須在同一把鎖內完成，防並發雙重執行。
- **不阻塞 MCP**：首次呼叫立即回 `approval_required`，決定後 agent 重呼叫，避免 MCP timeout。
- **重啟**：daemon 重啟或 `muse update` 後，所有 `pending`、`approved_once` 與 Phase 1–3 記憶體 `grant` 一律清空（fail-closed；TUI 以白話註明「重開或更新後，臨時許可會自動歸零」）。
- **Phase 2 對話決定嚴格邊界**：
  - `internal/mcp` 目前無 `internal/protocol` 連線；實作前須定案採用 daemon 獨立 consumer 或在線 TUI 轉交（離線僅本機可決定）。
  - 因 `nonce` **不回給 agent**，選項必須由受信任系統端產生（不可由 agent 自組 `muse.create_options` 夾帶）。
  - 驗證時必須比對**未經 `SanitizeDisplay` 的原始訊息 text**（`sanitize.go:142,163` 會剝離 `<hc from=...>` 與 `[via hc]`）；拒絕含 `[project:`、`[via hc]`、`<hc`、`<agents-md`、`[MUSE-JOB-EVENT]`、`<<<MUSE-` 或 `HCSentSender(raw) != ""` 的訊息。
  - 必驗 `msg.Timestamp >= pending.CreatedAt` 並對 `decision_message_id` 去重，且核准回覆**禁止進入 `m.queue`** 延遲送出（參照 `tui_options.go:200`）。

### 4.4 憑證選型（Opaque Token ＋ 狀態表，非 JWT）

本設計**不採用 JWT**，而是使用 **≥128–256 bit CSPRNG 不透明隨機憑證（Opaque Token）＋ Daemon 記憶體狀態表**（比對一律走 `subtle.ConstantTimeCompare`）：
- **為何不用 JWT**：JWT 的優勢是無狀態跨服務驗證，但本機 daemon 同時是簽發者與唯一驗證者，且核心不變量全屬有狀態（一次性原子消費、立即撤銷、重啟歸零、綁定 `op_hash`）。若用 JWT 仍得補狀態表／黑名單，反而徒增金鑰管理與演算法混用風險（如 `alg: none`）。
- **借鏡現代 Token 概念**：`approval_id` 對應 `jti`（唯一防重放）；`created_at`/`expires_at` 對應 `iat`/`exp`（並搭 monotonic clock 防時鐘回撥）；`admin-token` vs `muse-token` 對應 `aud`（用途隔離）；Grant 範圍對應 `scope`；專案覆寫「只能更嚴不能更鬆」對應 Macaroons/Biscuit 的 attenuation。
- **未來考量**：僅在未來拆出跨機器/跨服務離線驗證時，才評估簽章憑證，且優先選 **PASETO 或 Ed25519**（避開 JWT 演算法誤用）。

---

## 5. Admin 控制面實體分離與認證

**現況重大缺口**：`internal/mcp/serve.go:280-286, 302` 將 `/mcp` 與 `/admin/{root,status,jobs,shutdown}` 掛在同一個 `127.0.0.1:8765` mux，並由 `tailscale serve --bg 8765` 整 port 反向代理至 Tailnet——僅查來源 IP 或僅換 token 仍可能讓 `/admin/*` 曝露於遠端；且 `HandleAdminRoot`（`serve.go:394-419`）未經 `ResolveProjectRoot` 驗證。

**v4 架構修正**：
- **雙 Listener 實體分離**：
  - **MCP Listener（`:8765`）**：只掛 `/mcp`，維持 `muse-token.txt`，僅此 listener 交給 `tailscale serve` 代理。
  - **Admin Listener（僅限本機 IPC，不經 Tailscale）**：掛載**全部** `/admin/*`（既有 `/admin/root`、`/admin/status`、`/admin/jobs`、`/admin/shutdown` 與新增 `/admin/approvals/*`）。
    - **Windows**：獨立 loopback-only HTTP port（動態或固定獨立本機埠，或 Named Pipe 僅授權當前使用者 SID）。
    - **macOS / Linux**：**Unix Domain Socket**（Linux 優先 `$XDG_RUNTIME_DIR/muse/admin.sock`，否則 `cfg.MuseHomeDir()/admin.sock`；父目錄 `0o700`、socket `0o600`；留意 macOS `sun_path` 104B / Linux 108B 上限，過長退回 `$TMPDIR/muse-<uid>/admin.sock`；啟動前檢查非 symlink 並清 stale socket）。連線層驗證對端 UID（Linux `SO_PEERCRED`、macOS `LOCAL_PEERCRED`/`getpeereid`）。
- **全面收編 `admin-token.txt` + HTTP 邊界防護**：全部 `/admin/*` 強制驗獨立 `admin-token.txt`（constant-time 比對）；`HandleAdminRoot` 補驗 `ResolveProjectRoot`。HTTP admin listener 強制校驗 `Host` 為 loopback，拒絕任何非空 `Origin`、`Tailscale-*` 與 `X-Forwarded-*` 標頭。
- **新增端點**：
  - `GET /admin/approvals/pending`（含 `nonce`、客觀事實、`agent_note` 與矛盾比對）
  - `POST /admin/approvals/decide`（`{id, nonce, decision, ttl, whitelist_add}`）
  - `GET /admin/approvals/grants` / `DELETE /admin/approvals/grants/{id}` / `DELETE /admin/approvals/grants`
  - `GET /admin/approvals/policy` / `PUT /admin/approvals/policy` / `POST /admin/approvals/policy/ack-reload`（更新基準 hash）
  - `POST /admin/approvals/mode`（`{mode: cautious|balanced|smooth, pause_minutes, locked}`）
  - `GET /admin/approvals/stream`（SSE / long-poll，或 TUI 2s tick 輪詢）

---

## 6. 白話聲明、三問優先與矛盾警示（`exec` / `job_start` 必備）

聲明機制定位為**防呆、人眼對照與事後稽核**，**不是**防破解的技術驗證。

每張確認卡最上方**優先用白話回答一般人真正關心的三件事**：
1. **會動到哪裡？**（專案資料夾內 / 專案外 / 系統設定）
2. **會不會傳出去？**（僅本機 / 會連網或傳送資料）
3. **做錯救不救得回來？**（可復原 / 部分可復原 / 不可復原）

再分欄並排以下兩區塊，不可互相取代：
- **系統偵測到的實際內容（AI 無法修改）**：完整指令/argv、正規化 `cwd`、命中規則與風險標籤。
- **AI 的說明（僅供參考，不保證正確）**：`muse.exec` / `muse.job_start` **所有呼叫一律必填**四個短句欄位：
  - `reason`：目的（為何要做）
  - `scope`：影響範圍（會動到哪些檔案/程序/網路）
  - `risk`：自評風險與回復方式（出事怎麼救）
  - `expected`：預期結果
  - 缺欄位或過短直接拒絕受理（不進 pending、不執行）。
- **矛盾警示（精準低誤報）**：僅在高落差時亮紅字 **`⚠ AI 的說明與實際指令明顯不符`**（比對須支援多語關鍵字，例如中文「唯讀／不修改」與英文 `read-only` / `no write` / `no changes`，同時比對客觀偵測到的寫入重導向、刪除、下載執行、`-EncodedCommand` 或黑名單路徑）；未命中時維持中性註記：**「未偵測到明顯字面衝突，仍請確認上方指令內容。」**（絕不暗示「沒警告＝已驗證安全」）。

說明長度三檔（預設 `standard`）：`brief`（三問標籤 + 摘要）、`standard`（三問 + 四欄 + 客觀偵測）、`detailed`（完整版 + 指令逐段拆解 + 命中規則 + 回復步驟）。

### 6.0 多國語言與國際化原則（i18n）

- **遵循既有 `internal/i18n/` 架構**：專案已支援 `zh-TW` 與 `en`（`MUSE_LANG` 環境變數 > `muse-config.json` `lang` > 預設值，可於 TUI 用 `/settings lang en|zh-TW` 即時切換，詳見 `internal/i18n/i18n.go`）。
- **新增字串必備雙語**：本閘門所有面向使用者的文字（modal、三問標籤、矛盾警示、`lint`/`diff` 白話訊息、教學指引、系統事件）一律走 `i18n.T()` / `i18n.Tf()`，並同步補齊 `internal/i18n/en.go`（受 `tui_i18n_guard_test.go` 守衛）。
- **協定、稽核與設定鍵固定使用英文**：JSON 鍵名、error code（`approval_required` / `approval_denied` / `rule_id`）、`approval-audit.jsonl` 事件碼、`--json` 輸出、MCP schema 說明一律用英文，確保跨語系解析與稽核一致性。
- **跨行程即時切換**：daemon 透過 admin IPC 回傳**結構化英文 code + 客觀資料欄位**，由 TUI 依當前 `i18n.CurrentLang()` 渲染——即使 pending 產生後使用者才切換 `/settings lang`，畫面也能立即換語系。
- **預設語系對齊**：Approval Gate **不另設獨立預設語言**，直接與全專案 `internal/i18n` 一致（若未來決定全專案改為國際預設 `en`，僅需調整 `internal/i18n/i18n.go` 並確保 `MUSE_LANG` 與既有 `muse-config.json` 行為不變）。

### 6.1 拒絕時的去敏教學回應

當呼叫因政策/名單被拒（特別是要求修改政策或白名單時），回傳結構化去敏資訊與白話教學（**不含** token、cookie 或完整黑名單 regex）：
> 「為了避免 AI 自行放寬權限，我不能修改規則。請按 `F3` 或輸入 `/approvals` →『允許的資料夾』手動加入。」

---

## 7. TUI 體驗、防誤按與設定介面

### 7.1 與官方核准卡共存及防誤觸

- **明確區分雙系統**：
  - 官方卡片：`[官方雲端 · 付款／帳密／對外連線]`（維持 `F2` 重開）
  - 本機授權：`[本機電腦 · 檔案與指令]`（獨立熱鍵 `F3` 或 `/approvals` 重開；`Esc` 暫時收起，保留至逾時）
- **焦點優先序與防連點**：`官方核准 > 本機授權 > panel > composer`；任何 modal 彈出後加 **300–500ms 鎖 Enter 防連點**，並在標題旁顯示：**「待確認：官方 X 件 / 本機 Y 件」**，避免插隊誤按付款/憑證卡。
- **系統事件白話格式**：`已允許「例行開發異動（git push）」（1 小時內有效，剩餘 59 分）`。

### 7.2 `/approvals` 設定面板（簡潔預設 + 進階收合）

- **預設首頁**：
  - 頂部固定一句白話界線：「*這是防止 AI 手滑與即時確認的安全閥，不是完全隔離的沙箱。*」
  - **3 檔情境模式**：`謹慎`（多數異動先問）/ `平衡`（預設）/ `順暢`（專案內低摩擦）。
  - **「最近活動」白話清單**：讓一般人一眼看懂 Muse 剛才改了什麼、跑了什麼。
  - **待確認清單** 與 **目前有效的臨時許可**（顯示剩餘倒數，一鍵撤銷）。
  - **暫停檢查（原 `/approvals off`）**：預設 **30 分鐘後自動恢復**，狀態列常駐黃色徽章；緊急煞車 `/approvals lock`（全部改為先問）。
- **進階設定分頁**：各類別/風險模式、**個別 MCP 工具細設定（模式 / 揭露 / 是否允許 Grant 與 TTL 上限，收在同一個 `tools.<tool_name>` 清單）**、目錄白名單與黑名單（含自動執行設定／Hook 檔清單）編輯、指令 pattern、說明檔位（`brief|standard|detailed`）、pending/執行時效、`allow` 稽核開關、以及竄改後的人工確認重載。

---

## 8. 稽核紀錄、脫敏與輪替

- **保留既有 `muse-audit.log` 格式不動**（避免破壞 `internal/tui/tui_activity.go:parseAuditLine`）。
- **新增獨立 `cfg.MuseHomeDir()/approval-audit.jsonl`**：
  - 預設僅記錄 `ask` / `deny` / `decision` / `policy_change` / `mode_change` / `grant_revoke`（`allow` 摘要可選開啟，避免膨脹）。
  - **容量輪替**：單檔上限 **10 MB**，保留 **5 份**。
  - **選配防竄改串鏈**：每行可附 `prev_hash`（SHA-256 鏈），輔助偵測事後刪改。
  - **全面脫敏**：`Audit()`（`serve.go:506`）與 `approval-audit.jsonl` 所有文字欄位（含 `err.Error()`、`reason`/`scope`/`risk`/`expected`、`stdin`）一律經過擴充後的 `config.RedactSensitiveOutput`（補齊 `admin-token.txt`、`Bearer ` 與常見 token pattern）。
  - *透明度註記*：Phase 2 `"chat"` 決定紀錄屬 best-effort，不具備密碼學不可否認性；既有 `muse update` 亦尚未內建 Authenticode / 簽章驗證，使用者應自行核對下載雜湊。

---

## 9. MCP 工具揭露控制

- `exposed`：出現在 `tools/list`，可呼叫（仍受閘門政策）。
- `hidden`：不出現在 `tools/list`；即使猜到名稱呼叫也回 `unknown tool`。
- **揭露與授權正交**：`exposure`（`exposed`/`hidden`）決定「AI 知不知道有這個工具」，`mode`（`allow`/`ask`/`deny`）決定「呼叫後能不能直接做、要不要先問」，兩者統一存於 `tools.<tool_name>`，可針對全部 11 個 MCP 工具逐一微調（例如 `exposed` + `ask`、`exposed` + `allow` 或直接 `hidden`）。
- **已知限制**：`internal/mcp/serve.go` 為無狀態 HTTP POST，無 `notifications/tools/list_changed` 推送管道；多數 client 僅在 `initialize` 抓一次 `tools/list`，但後端 `tools/call` 封鎖會立即生效。Phase 1–3 為 global 揭露；per-session 揭露留待 Phase 4。

---

## 10. 跨平台實作對照（Windows / macOS / Linux）

針對現有 codebase 盤點後的跨平台實作差異與待補缺口：

| 面向 | Windows | macOS（APFS） | Linux（ext4/btrfs） |
|---|---|---|---|
| **Admin IPC 隔離** | 獨立 loopback port 或 Named Pipe（DACL 限本人 SID） | Unix Domain Socket（`$TMPDIR/muse-<uid>/admin.sock` 或 `MuseHomeDir()/admin.sock`，留意 `sun_path` **104B** 上限）+ `LOCAL_PEERCRED` / `getpeereid` | Unix Domain Socket（優先 `$XDG_RUNTIME_DIR/muse/admin.sock`，留意 **108B** 上限）+ `SO_PEERCRED` |
| **控制檔與目錄權限** | Go `0o600`/`0o700` **無效**；須呼叫 `SetNamedSecurityInfo` 設受保護 DACL（僅本人 SID + `SYSTEM`）；`$MUSE_HOME` 在共用目錄時警告 | `EnsureMuseHomeDir` 啟動時 `lstat` 驗非 symlink、`uid == getuid()`、`mode & 0o077 == 0`；開檔強制 `O_NOFOLLOW`、`0o600`（`chflags uchg` 僅選用，會阻斷原子寫入） | 同 macOS（`lstat` + `O_NOFOLLOW` + `0o600`；`chattr +i` 需 root/cap 且阻斷寫回，不作預設） |
| **路徑正規化** | 補 `IsWithinRoot` 大小寫不敏感；`GetFullPathName` + `GetLongPathName`（還原 8.3 短檔名）；拒 `\\.\` / ADS / 尾端點空白；**剝除正規化 `\\?\C:\`**；實測 OneDrive reparse point | APFS 預設**大小寫不敏感** + `/var -> /private/var`、`/tmp -> /private/tmp`；須 `EvalSymlinks` + **Unicode NFC 正規化**（防 Finder NFD 差異） | 預設**大小寫敏感**（修正 `paths.go:SamePath` 誤用 `EqualFold`）；進階可用 `openat2` + `RESOLVE_BENEATH \| RESOLVE_NO_SYMLINKS`（kernel ≥ 5.6） |
| **Hardlink 防護** | —（已知盲區，見 §11） | 敏感檔檢查 `nlink > 1`（`Stat_t.Nlink`）警示/拒絕 | 同 macOS，另留意 `/proc/self/fd` 與裝置檔 |
| **Shell / Exec 加固** | 設 `NoDefaultCurrentDirectoryInExePath=1`；系統檔綁 `%SystemRoot%\System32\`；加強 `.bat`/`.cmd` 特殊字元阻擋；`pwsh` 評估改 `-Command -`（stdin）取代強制 `-ExecutionPolicy Bypass -EncodedCommand`（`exec.go:304-322`），清理殘留 `muse-pwsh-*.ps1` | 剝除 `DYLD_*`、`IFS`、`ENV`、`CDPATH`、`PATH` 中的 `.`/空段；分類納入 `osascript`、`launchctl`、`$(...)`、`eval`/`exec`/`source` | 剝除 `LD_PRELOAD`/`LD_LIBRARY_PATH`、`IFS`、`BASH_ENV`、`PROMPT_COMMAND`、`PATH` 中的 `.`/空段；分類納入 `systemctl`/`crontab`/`sudo`/`doas`/`pkexec` |
| **原子寫入** | `tools.go:writeFileAtomic` 加 `ERROR_SHARING_VIOLATION` 退避重試（3–5 次×50ms），**移除非原子 `os.WriteFile` fallback** | `CreateTemp(0o600)` → `Write` → `tmp.Sync()` → `Close` → `Rename` → 父目錄 `Sync()`，**移除非原子 fallback** | 同 macOS |
| **行程樹終止** | 現有 `proc_windows.go` Job Object | `proc_unix.go` 已用 `Setpgid` + `-pid` `SIGKILL`；建議先 `SIGTERM` 緩衝再 `SIGKILL`（註：孫行程 `setsid()` 可脫離） | 同 macOS |
| **桌面通知（Phase 3）** | `CREATE_NO_WINDOW` daemon 下 Toast 須註冊 AppUserModelID/捷徑，否則易靜默丟棄 | `osascript` 零依賴但無點擊回跳；完整互動需 `terminal-notifier` 或簽章 `.app` bundle | `notify-send`（`libnotify`）須有 `DBUS_SESSION_BUS_ADDRESS`；headless SSH 須優雅退回 |
| **現有 Repo 待修缺口** | `IsWithinRoot`、`writeFileAtomic`、`exec.go` | `autostart_unix.go`（stub）、`watchdog.go`/`update.go` 硬編碼 `muse.exe`、`login.go` 缺 `/Applications/*.app/...` | `autostart_unix.go`（stub）、`watchdog.go`/`update.go` 硬編碼 `muse.exe`、`paths.go:SamePath` 誤用 `EqualFold` |
| **OS 隔離升級（Phase 4+）** | 獨立低權限帳號 / Restricted Token / AppContainer / WSL 或容器 | 獨立低權限帳號或容器/VM（OrbStack/Docker/Colima/Tart）；*註：`sandbox-exec` 已 deprecated，不作長期承諾* | `Landlock`（kernel ≥ 5.13 免 root 最輕量）、`bubblewrap`（`bwrap`）、`systemd-run --user` + `seccomp` |

---

## 11. 實作分期與測試門檻

1. **Phase 1（核心閘門 · 跨平台 Global MVP）**：
   - Admin listener 實體分離（Windows loopback/Named Pipe、Unix UDS + `PEERCRED`）+ 全部 `/admin/*` 收編 `admin-token.txt` + `Host`/`Origin`/代理標頭檢查 + `HandleAdminRoot` 補驗 `ResolveProjectRoot`。
   - 擴充 `internal/config/security.go`（黑名單與 `RedactSensitiveOutput` SSOT，含 `admin-token.txt`、`muse-diff.log`、`approval-*`）+ `Audit()` 脫敏。
   - 跨平台控制檔權限（Windows DACL / Unix `lstat`+`O_NOFOLLOW`）+ `writeFileAtomic` 強化（去非原子 fallback）+ `paths.go`（Windows 大小寫 / 8.3 / `\\?\` / ADS；macOS NFC / APFS 大小寫；Linux 移除 `EqualFold`）。
   - 目錄白名單/黑名單 + 基準 hash（BOM/CRLF 正規化、友善二選一復原）+ 共用 `ValidatePolicy` 核心 + `muse approvals status|lint|diff|trust|reset|allow-dir` 本機 CLI。
   - 修復 `job_status`/`read`/`kill` 同專案隔離 + `herdr.hc` 唯讀 allowlist（禁 `send` 時效 grant、`attach` 不分大小寫）+ `muse.batch` pre-flight 全檢（禁混批自動放行、禁子 op `approval_id`）。
   - `internal/mcp/approval_classify.go`（五級標籤、`safe` 嚴格旗標白名單、`exec.go` 前置分類與環境變數淨化、表驅動測試）。
   - `muse.exec`/`muse.job_start` 必填四欄聲明（`reason`/`scope`/`risk`/`expected`）+ 三問置頂 + 矛盾警示 + 去敏教學回應 + 同步更新 `AGENTS.md`、`examples/MUSE.md` 與既有測試。
   - `pending`（10m）/ `approved_once`（5m 執行窗口）/ 純記憶體 `grant`（禁用於 `high_risk`/`destructive`/`herdr.hc send`）狀態機 + `nonce` 不回給 agent + 原子消費 + `op_hash`（含四欄聲明與 `timeout`/`detach`/`notify_session`）+ pending 限流。
   - `approval-audit.jsonl`（輪替 10MB×5 份）+ TUI 本機授權 modal（3 主選項 + 防連點 300–500ms + 官方/本機區分 + `F3` 重開 + 白話系統事件）。
2. **Phase 2（受信任對話選項決定）**：
   - 定案 daemon consumer 或 TUI relay；嚴格解析未清洗原始訊息、排除一切非人類來源、檢查時間戳與 `message_id` 去重、禁進 `m.queue`。
3. **Phase 3（`/approvals` 面板與跨平台通知）**：
   - 3 檔情境模式、`最近活動` 白話清單、暫停檢查（30 分鐘自動恢復）、工具揭露開關與進階設定分頁。
   - 桌面通知（處理 Windows AppUserModelID、macOS/Linux 環境探測退回）。
4. **Phase 4（進階強化與 OS 隔離）**：
   - 上游支援前提下導入不可偽造 per-session 憑證，解鎖 session 級政策/grant/揭露。
   - 專案層級 `.muse/approval-policy.json` 嚴格合併。
   - 評估 Linux `Landlock`/`bwrap`、Windows 低權限帳號/Restricted Token、macOS 低權限帳號/容器隔離。

每期門檻：claim 登記、`task verify:full` + `task verify:smoke`、部署與 TUI 重啟經使用者確認。單元測試須涵蓋：分類器表驅動（含 Windows/macOS/Linux 逃逸旗標）、路徑正規化（大小寫/symlink/8.3/NFC/ADS/`\\?\`）、`writeFileAtomic`、BOM/CRLF hash 正規化、`ValidatePolicy` 與 `lint`（未知欄位/TTL 邊界/遮蔽規則/危險放寬警示）、四欄聲明缺漏拒絕、矛盾警示（中/英關鍵字）、i18n `en` 目錄完整度、`op_hash` 不符、`nonce` 不外洩、並發雙重消費、`muse.batch` pre-flight 與混批、三重時效性、`admin` 分離與標頭防護、跨專案 `job_*` 封鎖、`hidden` 工具封鎖。

---

## 12. 威脅模型與已知限制（非沙箱聲明）

- **寫檔後經 `normal` 執行**：白名單內可寫且 `normal`（`go test`/`task verify`/`pnpm test`）自動放行時，修改測試檔仍可能觸發任意程式碼執行（`Taskfile.yml`/`package.json`/`.git/hooks/**` 等高敏感自動化設定檔已預設改為寫入 `ask` 收窄風險，見 §2.2）。
- **同帳號權限邊界**：MCP 硬性 `deny`、admin 分離與 `sha256` 偵測只防 HTTP MCP 與誤改，擋不住已在同 OS 使用者權限下執行的惡意程序（可讀 token、改檔、殺 daemon、篡改稽核）。**真隔離必須靠 §10 列出的 OS 級沙箱/低權限帳號。**
- **分類器與路徑掃描屬啟發式**：parser differential（Go 分類器 vs `cmd.exe`/`pwsh`/`sh`）、變數展開、腳本內容、Windows hardlink 與 TOCTOU 無法完全根除。
- **對話與人為因素**：`chat` 決定依賴 gateway 可用性且不具密碼學不可否認性；四欄聲明可被刻意誤導，無法取代人工審視。
- **更新與快取**：`muse update` 尚未內建 Authenticode/簽章驗證；多數 MCP client 會快取 `tools/list`（後端呼叫封鎖則立即生效）。
- **單一 connector 限制**：若上游僅支援單一 MCP connector/token，必須維持 global 政策，不偽裝具備 session 隔離。

---

## 附錄：預設 `approval-policy.json` 範例（人工維護參考）

> 實際檔案存於 `cfg.MuseHomeDir()/approval-policy.json`；對 MCP 永遠唯讀（去敏摘要）、寫入硬性 `deny`。若人工編輯後觸發 hash 差異，TUI 會顯示差異並提供「我剛自己改過，套用新設定」選項。

```json
{
  "version": 1,
  "profile": "balanced",
  "defaults": {
    "pending_ttl": "10m",
    "exec_ttl": "5m",
    "grant_ttl_presets": ["15m", "1h", "4h"],
    "default_grant_ttl": "1h",
    "pause_auto_resume": "30m",
    "explain_level": "standard",
    "audit_allow": false,
    "pending_limit": 20
  },
  "unlisted_directory_defaults": {
    "read": "ask",
    "write": "deny",
    "exec_cwd": "deny"
  },
  "categories": {
    "read": "allow",
    "job_read": "allow",
    "write": "allow",
    "exec": {
      "safe": "allow",
      "normal": "allow",
      "routine_change": "ask",
      "high_risk": "ask",
      "destructive": "ask"
    },
    "job": "ask",
    "herdr": {
      "read_only": "allow",
      "default": "ask"
    }
  },
  "auto_exec_config_write_mode": "ask",
  "directories": [
    {
      "path": "<由使用者於 /approvals 手動加入>",
      "read": "allow",
      "write": "allow",
      "exec_cwd": "allow"
    }
  ],
  "tools": {
    "muse.job_start": {
      "mode": "ask",
      "allow_grant": false,
      "allow_persistent": false
    },
    "muse.job": {
      "pending_ttl": "2m",
      "exec_ttl": "1m",
      "allow_grant": false,
      "allow_persistent": false
    },
    "herdr.hc": {
      "exposure": "exposed",
      "pending_ttl": "2m",
      "exec_ttl": "1m",
      "allow_grant": false,
      "allow_persistent": false
    }
  }
}
```
