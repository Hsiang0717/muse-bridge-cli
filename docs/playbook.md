# Muse 操作手冊（Playbook）

本手冊隨 `muse.exe` 一併內嵌並發佈，無需原始碼即可查閱：

- CLI：`muse playbook`（完整版）、`muse playbook --agent`（Agent 精簡版）、`muse playbook --path`（檢視隨附檔案位置）
- TUI：`/help playbook`、`/help playbook agent`、或 `/help`

> 預設設定與憑證位置：`~/.muse/`（或 `MUSE_HOME`）。包含 `config.json`、`admin-token.txt`、`admin.addr`、`approval-policy.json`、`approval-policy.sha256`、`approval-audit.jsonl`、`jobs/jobs.json` 與 `jobs/job-*.log`。請勿將 token、cookies 或政策檔貼進聊天視窗。

---

## 1. 安裝、啟動、換版與關閉

| 場景 | 指令 | 說明 |
| :--- | :--- | :--- |
| 啟動聊天介面（TUI） | 雙擊 `muse.exe` 或 `muse [專案路徑]` | 檢查登入、啟動本機 file MCP daemon、開啟 TUI |
| 登入帳號 | `muse login [--browser <路徑>] [--timeout 秒]` | 開啟瀏覽器登入並自動儲存 cookies |
| 檢查狀態 | `muse status` / `muse version` | 查看登入、連線、專案與建置版本 |
| 僅跑 file MCP（無介面） | `muse serve [路徑]` | 前景執行 file MCP daemon（`127.0.0.1:8765`） |
| Herdr 終端機協作 | `muse terminal [--session <名稱\|main>] [--project <路徑\|名稱>]` | 啟動 `hc` 協作迴圈 |
| 單次發訊息 | `muse send "訊息" [--session <名稱\|main>] [--attach <檔案>]` | 送出並印出回覆 |
| 安全換版 | `muse update <新exe> [--restart-terminal]` | 驗證、備份舊版至 `_archive/`、失敗自動回滾；不動 cookies/config/token |
| 重啟終端協作 | `muse terminal restart [--name muse]` | 重啟 Herdr `hc terminal` 並等 READY |
| 優雅關閉全部 | `muse shutdown` 或 TUI `/shutdown` | 停止 file MCP daemon、hc terminal 與背景任務（無 `stop` 別名）；**保留 `autostart` 設定** |
| 上游協定診斷 | `muse debug <subscribe\|history> [flags]` | 唯讀探測上游訂閱與歷史事件結構 |
| 開機自啟設定 | `muse autostart [on\|off\|status]` | 控制登入後是否自動啟動 file MCP daemon |
| Agent Skills 清單 | `muse skills [list]` | 檢視專案 `.muse/skills` 與 `~/.muse/skills` |

> **提醒**：執行 `muse update` 不加 `--restart-terminal` 時，執行中的舊 TUI 與 hc terminal 不會中斷；重新開啟 TUI 後即使用新版。執行 `muse shutdown` 不會修改 `autostart`；若想關閉開機自啟，請另外執行 `muse autostart off`。

---

## 2. TUI 完整按鍵對照表

**全域原則**：`Esc` 逐層返回、`Enter` 確認、方向鍵移動、`Tab` 切焦點（浮層無分欄時切選項）、`?`/`F1` 說明、`q` 關唯讀浮層、`F2` 官方核准、`F3` 本機核准、`F4` 任務管理。

| 區域 | 按鍵 | 功能 |
| :--- | :--- | :--- |
| **全域** | `F1` / `?`（輸入框空白） | 開關快捷鍵說明（`Esc`/`q`/`?`/`F1` 關閉） |
| | `F2` | 重開官方雲端核准選單（付款／帳密／對外連線） |
| | `F3` | 重開本機授權選單；無待辦時開啟狀態面板 |
| | `F4` | 開關 `/jobs` 背景任務管理面板 |
| | `Ctrl+B` | 開關右側即時狀態欄（寬螢幕 `>= 116` 欄，或 `/settings sidebar`） |
| | `Ctrl+P` | 指令面板（開啟全部 slash 指令） |
| | `q` | 關閉唯讀浮層（`?`、資訊面板、`/jobs`；不會搶打字區） |
| | `Esc` | 逐層返回（確認 → 細節/更多 → 浮層/選單 → 中斷回覆 → 退出 `!` → 收回佇列 → 清草稿） |
| **輸入與編輯** | `Enter` | 送出訊息（回覆中送出 = 排入佇列） |
| | `Shift+Enter` / `Ctrl+J` / `Alt+Enter` | 多行輸入換行 |
| | `Ctrl+O` | 展開游標最近的摺疊貼上區塊（paste chip） |
| | `Ctrl+A` / `Ctrl+E` | 移到行首 / 行尾 |
| | `Alt+B` / `Alt+F`、`Ctrl+←` / `Ctrl+→` | 向左 / 向右移動一個詞彙（paste chip 視為單一原子） |
| | `Ctrl+U` / `Ctrl+K` / `Ctrl+W` | 刪到行首 / 刪到行尾 / 刪左側一個詞彙 |
| | `Ctrl+R` | 反向搜尋輸入歷史（`↑↓`/`Ctrl+R`、`PgUp/PgDn`、`Enter` 選取） |
| | `Ctrl+G` | 用外部編輯器（`$EDITOR`）編輯草稿 |
| | `!`（輸入框空白） | 切換本機 bash 指令模式（`Esc` 或空白 `Backspace` 離開） |
| | `Ctrl+C` / `Ctrl+Shift+C` | 有選取時複製文字；無選取時 `Ctrl+C` 離開 |
| | `Shift+方向鍵` | 擴大 / 縮小選取範圍 |
| **捲動與選單** | `↑` / `↓` | 多行游標移動或歷史切換（選單開啟時改為導航） |
| | `PgUp` / `PgDn` | 對話半頁捲動 |
| | `Home` / `End` | 回到頂部 / 底端（`Ctrl+Home`/`End` 強制捲動） |
| | `/`、`@` | 指令（16 個內建，含 `/settings` 兩層子選單、`/help playbook`、`/export [路徑\|copy]`） / 附加檔案補完（`↑↓`/`Ctrl+P/N`、`→` 進子選單、`Tab` 填入、`Enter` 確認、`←`/`Esc` 返回；`j`/`k`/`q` 不會搶篩選輸入） |
| **F2 官方與 F3 本機核准** | `[` / `]` 或 `PgUp` / `PgDn` | 多筆核准切換（依 ID 釘選，切換時自動重設選項與 400ms Enter 防誤按鎖） |
| | `←`/`→`/`↑`/`↓`/`hjkl`/`Tab`/`Shift+Tab` | 移動核准選項 |
| | `Home` / `End`、`1–9` | 跳到首尾 / 數字鍵直選選項 |
| | `i` / `d`（`F2`）、`M`（`F3`） | 展開官方細節 / 本機更多選項（15m/1h/4h/持續核准/持續拒絕） |
| | `Enter` / `Esc` | 送出決定（多筆時自動跳下一筆） / 退一層或暫收（不決定） |
| **`/jobs`（`F4`）** | `Tab` / `←` / `→` / `h` / `Enter` / `l` | 切換任務清單與日誌欄 |
| | `↑↓`/`j`/`k`/`g`/`G`、`Space`/`PgDn` | 移動 / 捲動；日誌欄 `Space`/`PgDn` 翻頁 |
| | `f` / `i` / `z` / `r` | 清單篩選或日誌追尾 / 詳情 / 放大 / 重新整理 |
| | `/`、`n`/`N`、`x`/`K`、`q`/`F4`/`Esc` | 搜尋日誌 / 跳轉結果 / 強制停止（含 `y/n` 確認） / 關閉 |
| **`/approvals` 編輯器** | `Tab` / `1–4` | 切換分頁（Categories / Dirs / Tools / Closed Jobs） |
| | `h`/`j`/`k`/`l`、`Enter`/`Space` | 移動游標或循環選項 |
| | `a` / `d` / `r` | Dirs 新增/刪除目錄；Tools 重設覆寫（衝突時載入最新） |
| | `Ctrl+S` / `s` | 預覽差異並儲存（`Esc` 具未儲存保護） |

---

## 3. 核准閘門（Approval Gate）

Muse 區分兩種互不混淆的核准：

1. **官方雲端（`F2`）**：付款、帳密、對外連線等雲端操作。焦點優先權高於本機核准。
2. **本機電腦（`F3`）**：透過 file MCP 對本機檔案、指令、背景任務與 Herdr 的操作。

### 風險分類與預設模式
- `safe`：唯讀查詢（如 `ls`、`read`）
- `normal`：一般建置／測試（專案內執行）
- `routine_change`：例行開發異動（如寫檔／一般修改）
- `high_risk`：高風險／系統與對外操作、控制類 `herdr.hc`
- `destructive`：不可復原操作（刪除／覆蓋／終止）

> `high_risk` 與 `destructive` 永遠強制禁止時間放行（grant）與持續核准，只能單次決定。

### 白名單與授權類型
- **目錄白名單（`directories`）**：每個目錄獨立設定 `read` / `write` / `exec_cwd`（`allow` / `ask` / `deny`）；未列入的目錄套用 `unlisted_directory_defaults`。
- **只准這一次（`approve_once`）**：建議預設。
- **時間放行（`15m` / `1h` / `4h`）**：僅限記憶體內有效，daemon 重啟後自動歸零。
- **持續核准 / 持續拒絕**：全域記憶體規則（需二次確認），重啟後歸零，可隨時於 `/approvals` 撤銷。

### Auto-Execute on Approval（核准即自動執行）
- **`muse.exec`、`muse.job_start`、`muse.job_run`**：核准後 daemon 會原子轉為 `consumed`，重新驗證硬邊界（政策 `status=ok`、未鎖定、`closed_jobs` 規則、`verify_script_sha256`），直接交由 `JobManager` 以背景任務啟動，並送出 `[MUSE-APPROVAL-EVENT] ... state=executing job_id=...`；完成後由 `[MUSE-JOB-EVENT]` 通知。**請勿再帶 `approval_id` 重呼**。若邊界檢查或啟動失敗，會送出 `state=exec_failed`（錯誤已脫敏）且不會啟動程序；剛發出的 grant 也會自動撤銷。
- **`muse.read`、`muse.write`、`muse.edit`、`muse.job`（`action=kill`）、`muse.batch`、`herdr.hc`**：維持 re-call 流程，核准後收到 `state=approved_once`，再以相同參數加 `approval_id` 重呼。

> **工具暴露閘控**：`herdr.hc` 在 `exposure` 未設定時會依 `PATH` 是否有 `hc` 自動隱藏或暴露（明確 `"exposed"` 強制顯示，`"hidden"` 一律隱藏）。`muse.job_templates` 與 `muse.job_run` 僅於 `closed_jobs.enabled` 為 true 或狀態為 `sealed` 時暴露；`muse.job_draft`（`action: "get" | "set"`）除非明確設為 `"hidden"` 否則保持暴露；`closed_jobs.deny_raw_exec` 生效時會隱藏 `muse.exec` 與 `muse.job_start`。

### 多筆核准切換
待核准超過 1 筆時，`F2` 與 `F3` 都會顯示 `第 X / Y 筆` 與精簡摘要清單，用 `[` / `]` 或 `PgUp` / `PgDn` 切換；切換與自動跳下一筆時會重設選項狀態並重新啟動 400ms 防誤按鎖。

---

## 4. `/approvals` 設定與 CLI

- **TUI**：
  - `/approvals`（有待辦開選單，無待辦開狀態面板）
  - `/approvals status` / `/approvals edit`（開啟互動編輯器）
  - `/approvals lock` / `/approvals unlock`（緊急全問鎖定與解除執行期 `panic_lock`）
  - `/approvals pause 30`（限時暫停非高風險檢查，上限 240 分鐘，會自動恢復）
  - `/approvals revoke`（撤銷所有記憶體內臨時許可）
- **CLI**：
  - `muse approvals status`：檢視政策狀態與雜湊
  - `muse approvals lint`：驗證 `approval-policy.json` 語法與安全規則
  - `muse approvals diff`：比對目前檔案與基準雜湊差異
  - `muse approvals trust [--yes --emergency-unlock]`：人工確認後更新政策基準雜湊（`approval-policy.sha256`）；**不同於 TUI `/approvals unlock`（僅解除執行期 `panic_lock`）**
  - `muse approvals reset`：重設政策為預設範本
  - `muse approvals allow-dir <路徑>`：新增目錄至白名單

---

## 5. Closed Jobs 模式（受限命名任務）

啟用（或狀態為 `sealed`）後，系統暴露 `muse.job_templates` 與 `muse.job_run`，禁止原始 `muse.exec` / `muse.job_start`（當 `deny_raw_exec` 生效時直接隱藏並硬拒絕）；協作草稿工具 `muse.job_draft`（`action: "get" | "set"`）則維持暴露除非明確設為 `"hidden"`。執行只接受 `argv` 陣列，禁止 shell（`sh`/`bash`/`pwsh`/`cmd`/`.bat`/`.cmd`）。

### 完整合法 JSON 範例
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
    "herdr": { "read_only": "allow", "default": "ask" }
  },
  "auto_exec_config_write_mode": "ask",
  "directories": [
    { "path": "C:\\path\\to\\your\\project", "read": "allow", "write": "ask", "exec_cwd": "allow" }
  ],
  "closed_jobs": {
    "enabled": true,
    "deny_raw_exec": true,
    "allow_read_only_tools": true,
    "require_approval_for_writes": true,
    "disable_grants": true,
    "disable_pause": true,
    "herdr_control_mode": "deny",
    "max_concurrent_jobs": 4,
    "retain_duration": "168h",
    "max_retained": 100,
    "jobs": {
      "check-script": {
        "description": "執行受雜湊釘選的檢查腳本",
        "argv": ["python3", "scripts/check.py"],
        "effect": "read_only",
        "approval": "allow",
        "verify_script_sha256": {
          "scripts/check.py": "<64位小寫SHA-256 hex>"
        }
      },
      "fmt-go": {
        "description": "格式化單一 Go 檔案（需單次核准）",
        "argv": ["gofmt", "-w", "--", "{{target}}"],
        "effect": "mutating",
        "approval": "ask",
        "params": {
          "target": {
            "type": "file",
            "required": true,
            "allowed_roots": ["${PROJECT_ROOT}/internal"],
            "allowed_exts": [".go"],
            "must_exist": true,
            "reject_symlinks": true,
            "reject_sensitive": true
          }
        }
      }
    }
  }
}
```

### 隔離測試步驟（不改動正式 `~/.muse/approval-policy.json`）
1. 建立暫存資料夾作為隔離的 `MUSE_HOME`，放入上述 `approval-policy.json`（填入真實腳本的 SHA-256 hex，Windows 可用 `Get-FileHash -Algorithm SHA256 <檔>`）。
2. 設定暫時環境變數執行驗證：
   - PowerShell：`$env:MUSE_HOME = "<暫存路徑>"; muse approvals lint; Remove-Item Env:MUSE_HOME`
   - Linux/macOS：`MUSE_HOME="<暫存路徑>" muse approvals lint`
3. 確認無 `[ERROR]` 後再套用至正式環境，並執行 `muse approvals lint` 與 `muse approvals trust`（如手動編輯過檔案；非互動模式需 `--yes --emergency-unlock`）更新基準雜湊。

---

## 6. 常見問題排解

| 症狀 / 錯誤碼 | 原因與處理 |
| :--- | :--- |
| `approval_unavailable` | 本機 TUI 未連線（或心跳逾時 15 秒）。請開啟 `muse` TUI，或用 `muse approvals status` 檢查狀態。 |
| `hash_mismatch` / 政策被鎖定 | `approval-policy.json` 與 `approval-policy.sha256` 不符。先執行 `muse approvals diff` 確認內容；確認是本人修改後再於 TUI 按 `F3` 套用或執行 `muse approvals trust`（不同於 TUI `/approvals unlock` 解除執行期 `panic_lock`）。 |
| `corrupt` | 政策檔 JSON 格式損壞，系統進入硬鎖定。執行 `muse approvals lint` 找出錯誤行號修復，或 `muse approvals reset`。 |
| `policy_conflict` | 儲存 `/approvals` 時政策檔已被其他地方修改。在 Tools 分頁或衝突提示按 `r` 重新載入最新內容。 |
| `approval_queue_full` | 待核准數量已達 `pending_limit`（預設 20）。按 `F3` 處理或拒絕既有請求。 |
| `verify_script_sha256 mismatch` | 釘選腳本在核准前後被修改，系統 fail-closed 拒絕啟動。檢查檔案是否遭改動，確認無誤後更新政策雜湊。 |
| 背景任務沒回到我的 session | 派送 `muse.exec` / `muse.job_start` / `muse.job_run` 時未帶 `notify_session`。帶入自己的 session ID 後完成通知會精準送回原對話。 |
| 換版後 TUI 還是舊功能 | `muse update` 不會強制殺掉已開啟的 TUI；請輸入 `/restart` 或關閉重開 TUI。 |
| 想查背景任務 log 或強制停止 | 在 TUI 按 `F4` 或輸入 `/jobs`，切換到日誌欄可用 `/` 搜尋、`n/N` 跳轉、`x`/`K` 強制停止。 |
| `muse shutdown` 後重開機仍自動啟動 | `shutdown` 保留 `autostart` 設定。如需停用開機自啟，請執行 `muse autostart off`。 |
