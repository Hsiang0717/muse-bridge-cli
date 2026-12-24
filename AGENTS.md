# muse-bridge-cli 專案開發規範

本檔僅適用於開發 `muse-bridge-cli`（`muse.exe` 原始碼，位於 `muse/` repo）本身；通用協作原則由各工具全域指令（如 `~/.muse/MUSE.md`）管理。完整架構與協作細節見 `docs/architecture.md` 與 `docs/async-collaboration.md`。

## 協作與認領

- 修改檔案前先檢查 `CLAIMS.md`：同一檔案同時只由單邊修改；開工前登記，完成後移除該列。
- 新功能優先拆新檔（如 `internal/mcp/*.go`、`internal/tui/*.go`），減少在註冊表（`internal/mcp/tools.go`、`internal/tui/tui_completion.go`、`cmd/muse/main.go`）與其他開發者撞檔。
- 原始碼採嚴格 6 層無循環 DAG（`internal/i18n → internal/config → internal/protocol → internal/session → internal/mcp | internal/terminal | internal/tui → cmd/muse`）；所有官方逆向端點、wire 標記與事件／歷史解碼統一收口於 `internal/protocol/` ACL（`internal/protocol/endpoints.go` 等），由 `internal/protocol/acl_guard_test.go` 守衛邊界。

## 驗證門檻

- 提交與打包前必須通過 `task verify:full`（Linux + Windows `go vet`、`-race` 測試、Windows 交叉建置）與 `task verify:smoke`。
- 測試禁止直接裸改全域設定或 token，請使用各套件的 `test_helpers_test.go`（`internal/mcp/`、`internal/tui/`、`internal/session/`，`withTempConfig` 會自動隔離 `MUSE_HOME`）。
- 無法在容器內驗證的本機行為（Windows TTY、真實 Noise XX Gateway、Job Object 實機行為）須明確標示，待本機真機實測後再宣稱完成。

## 同步與部署（分開兩件事）

- 原始碼同步採 git（fast-forward / merge commit，永不覆蓋）；語意衝突停下來確認，不猜。
- 發行建置優先走 `scripts/release.ps1` / `scripts/release.sh`（讀取 `VERSION`，`task release:windows`），執行檔換版走 `muse update <新exe> --restart-terminal`（或先將舊 exe 封存至 `_archive/`），不擅自關閉使用者使用中的 TUI；部署後核對 `muse version` 與原始碼 HEAD / tag 一致。

## 背景 job notify 路由

- 經 file MCP 派背景任務（`muse.exec` 設 `background: true` 或可能 auto-detach 的呼叫）時，必須帶 `notify_session` 為自己 session 的 id（常駐指令注入的身分區塊會宣告；主對話用 `"main"`）。MCP 請求不帶呼叫者身分，不帶的話完成事件送專案預設 session，不一定是派 job 的 session。
- MCP 工具精簡為 6 個：`muse.read`（預設 hashline，`raw: true` 回原文，`format: "json"` 含 `snapshot` 與乾淨 `content`）、`muse.write`、`muse.edit`（僅支援 hashline `edits` + `snapshot`）、`muse.exec`（每次呼叫皆建立 `DefaultJobManager` job 紀錄；`background: false` 最多等待 `detach_after_seconds` 後回傳輸出與 `job_id` 且不重複通知；`background: true` 立即回傳 `job_id` 且預設 `ask` 無 grant；逾時 auto-detach 回傳 `[AUTO-DETACHED]` 並啟用通知）、`muse.job`（`action: "list" | "status" | "read" | "kill"`）與 `herdr.hc`（未設 `exposure` 時依是否在作用中 Herdr 環境 `isHerdrActive` / `HC_TERMINAL_ID` 自動開關）。

## 本機授權閘門（Approval Gate）

- 所有 `muse.exec` 呼叫一律必填四個短句聲明欄位：`reason`（為何需要）、`scope`（影響範圍）、`risk`（風險與回復方式）、`expected`（預期結果），每欄至少 3 字元，缺欄直接拒收。
- 若工具回傳 `approval_required`（含 `approval_id`，不含 `nonce`），請等待使用者在本機 TUI 按 `F3` 確認；`muse.exec` 核准後會自動執行（切勿重呼；`background: true` 預設強制 `ask` 且禁止 grant），re-call 工具（`muse.read`/`muse.write`/`muse.edit`/`muse.job` `action=kill`/`herdr.hc`）核准後再以**完全相同參數**加上 `approval_id` 重呼叫。
- 政策與名單檔（`approval-policy.json`、`approval-grants.json`、token、`admin-token.txt`、稽核檔）對 MCP 硬性禁止寫入與原始讀取；需要調整請引導使用者在本機 TUI `/approvals` 或執行 `muse approvals <status|lint|diff|trust|reset|allow-dir>`（`trust` 更新政策基準 hash，不同於 TUI `/approvals unlock` 解除執行期 `panic_lock`）。
