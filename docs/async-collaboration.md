# 非同步協作協定（雲端 Muse × 本機使用者/agent）

> **狀態註記（`v0.1.0-beta.1`）**：專案現已啟用 GitHub `origin` remote（`https://github.com/Hsiang0717/muse-bridge-cli.git`）、6 層 `cmd/` + `internal/` 架構（詳見 [architecture.md](architecture.md)）及 SemVer 發行腳本 `scripts/release.{ps1,sh}`。下方保留的 `git bundle` 流程與 2026-12-18 合併案例（當時的根目錄檔名如 `config.go`、`main.go`、`tui.go`）仍適用於離線同步情境。

2026-12-18 雙方同時改同一份原始碼（雲端做 skills/session recovery/ack，
本機做 hardening/自訂指令）後合併的教訓：**沒有約定就會分岔，分岔本身
不可怕，可怕的是覆蓋掉對方的改動還不知道。** 本文件是之後共同開發的
規矩，目標是「關機時雲端繼續開發、開機同步下來、與其他 agent 共同
開發」且不犯錯。

## 角色與通道

- **雲端 Muse**：雲端 VM 上的原始碼副本 + 打包 exe；經 Tailscale
  file MCP 操作本機專案，經 Herdr `hc send muse` 接收其他 agent 訊息。
- **本機**：使用者與本機 agent（Antigravity、Codex 等）在
  `<workspace>\muse\` 編輯。
- **同步通道**：git 本身就是傳輸層，不需要 GitHub remote。
  雙方 repo 之間用 `git bundle` 傳 commit，bundle 是 binary，
  base64 編碼後經 Tailscale file MCP（文字通道）傳輸；
  `hc` 只做即時訊息與認領通知。檔案複製/覆蓋不再是同步手段。

## 鐵律

1. **單一事實來源是 git 歷史，不是任何一邊的工作目錄。**
   雲端與本機各有 git repo；每次同步前先 commit，同步後雙方
   `git rev-parse HEAD` 必須相同（見下 bundle 流程）。
2. **改之前先認領（claim），同一檔案同時只能一邊改。**
   認領寫進 `CLAIMS.md`（檔案、負責方、開始時間、預計範圍），
   同時 `hc send muse` 或在對話裡告知。看到對方認領的檔案，
   不碰；要碰先問。
3. **小步 commit，訊息寫清楚做了什麼。**
   一個功能/修復一個 commit；不要把格式化、重構、功能混在一起，
   合併時才分得清。
4. **同步只做 fast-forward 或 merge commit，永不覆蓋。**
   用 git bundle 傳 commit（見下），讓 git 自己算差異與衝突；
   不再手動複製檔案同步。兩邊都改的檔案由 merge 逐段合併，
   合併後跑測試。
5. **衝突 = 停下來問，不要猜。**
   語意衝突（同一行為兩種實作）由使用者裁決；機械衝突（import、
   格式化）合併方處理並在報告註明。
6. **exe 部署與原始碼同步分開。**
   換 exe 不動原始碼；同步原始碼不換 exe。exe 帶版本戳：
   `go build -ldflags "-X main.buildVersion=<git-short-hash>"`，
   `muse version` 可查，部署後核對版本與原始碼 HEAD 一致。
7. **測試是部署門檻。**
   `go vet` + `go test ./...` 全過才打包；新功能附測試。
   VM 測不到的（Windows TTY、真 gateway）明確標「未驗證」，
   部署後真機驗收，不宣稱完成。
8. **可回滾。**
   舊 exe 進 `_archive/`（帶序號），原始碼有 git；出問題先回滾
   exe，再查原始碼，不要在壞版本上疊修。

## 分支約定

- `main`：雙方共同主線，同步後雙方 HEAD 必須相同
  （`git rev-parse HEAD` 核對）。
- `cloud/<topic>`：雲端 Muse 的工作分支；`local/<topic>`：
  本機使用者/agent 的工作分支。做完 merge 回 `main` 再同步，
  或直接在 `main` 小步 commit 並盡快同步，減少分岔窗口。
- 永不 force push / reset 對方歷史；bundle 只往前傳。

## 同步流程（git bundle，經 file MCP）

雲端 → 本機：

1. 雲端確認工作目錄乾淨，`scripts/pull-local.sh --export`
   產生 `sync-in.bundle.b64`，經 file MCP `muse.write` 寫到
   本機 `muse\sync-in.bundle.b64`。
2. 本機在 `muse\` 執行 `.\scripts\sync.ps1 import`：
   解碼、fetch 到 `refs/remotes/cloud/*`、merge `cloud/main`
   （能 fast-forward 就 ff，否則產生 merge commit）。
3. 若產生 merge commit，本機再 export 回雲端（見下），
   雙方 HEAD 才會一致。

本機 → 雲端：

1. 本機先 commit（工作目錄髒就先 commit 成 local snapshot，
   不要帶著未提交改動同步），執行 `.\scripts\sync.ps1 export`
   產生 `sync-out.bundle.b64`。
2. 雲端經 file MCP `muse.read` 拉回（大檔分段讀），
   `scripts/pull-local.sh sync-out.bundle.b64`：fetch 到
   `refs/remotes/local/*`、merge `local/main`。
3. merge commit 同樣要 export 回本機，核對雙方 HEAD 相同。

共同規則：

- import 前工作目錄必須乾淨，腳本會擋下髒樹。
- 衝突 = 停下來逐段解、跑 `go vet` + `go test ./...`、
  commit 後 export 回對方；語意衝突問使用者，不猜。
- bundle 含全部 refs（`--all`），repo 小（<1MB）所以整包傳，
  不做增量基底管理；長大後再改增量 bundle。
- exe 部署與原始碼同步分開：exe 版本戳 = git short hash
  （`muse version`），部署後核對與雙方 HEAD 一致。
- exe 部署走 `muse update <新exe> --restart-terminal`（update.go）：
  新 exe 先驗證 `version`、舊版備份 `_archive/muse-<舊版>.exe`、
  執行中舊程序改名 `muse.old.exe`、換入後再驗證、失敗自動回滾、
  版本寫 `muse-version.txt`、hc terminal 用新版重啟等 READY。
  使用者的 TUI 不殺，顯示新版 banner 等使用者重開。
  雲端推送方式：新 exe（24MB）上傳 Muse storage 取得連結，
  經 file MCP 寫 `get-muse.ps1` 下載為 `muse.new.exe` 後呼叫
  `.\muse.exe update .\muse.new.exe --restart-terminal`，
  再以 `muse status` / `muse version` 核對。注意：若 file MCP
  由 hc terminal 程序提供，restart 會切斷當下連線，部署後
  重連核對即可（更新本身在 restart 前已完成並驗證）。
- 不碰 cookies、config json、token、使用者自己的 exe；
  `.gitignore` 已排除這些與 bundle 檔本身。

## 離線與佇列

- 本機關機時雲端照常開發、commit、打包；待同步清單記在雲端，
  開機偵測 Tailscale 上線後主動推送（比版本/hash，舊版可回滾）。
- `hc` 訊息有 `<<<MUSE-RECEIVED #N>>>` 回執：看到回執不要重送；
  沒看到回執才代表沒送達。離線佇列若要做，每則訊息帶
  idempotency key 與 expiry，破壞性操作（刪檔、部署）不自動重播，
  上線後先確認再執行。
- 長時間任務用認領 + 進度回報，不要讓對方猜「還在做還是死了」。

## 認領板格式（CLAIMS.md）

| 檔案/範圍 | 負責方 | 開始 | 說明 |
|---|---|---|---|
| tui.go | 雲端 Muse | 2026-12-18 11:30 | 修選字複製 |

完成後刪除該列並 commit。認領超過一天沒進度，視為可接手，
但接手前先告知原負責方。

## 這次合併的具體教訓

- 雲端與本機改了同 9 個檔案，其中 main.go/tui.go/tui_ux.go/
  config.go 是語意交疊（雲端加功能、本機做 hardening），
  靠逐段 diff 才沒互相蓋掉；若當時有認領板，根本不會撞。
- 本機新檔 `hardening_test.go` 與自訂指令、雲端新檔 `skills.go`
  與 `session_recovery.go` 互不衝突——**新功能盡量放新檔**，
  減少同檔交疊。
- 雙方都改了「指令清單」這類註冊表：這類檔案最容易撞，
  改之前務必認領。

## Session 模型（agent 實例，不是管道）

- 一個 session = 一個 agent 實例（自己的上下文）。專案預設實例由 TUI 與 hc terminal **共用**：其他 agent `hc send muse` 的訊息直接進使用者正在看的對話，TUI 標示「You（hc）」。訊息是純文字，不帶 `[project: 路徑]` / `[via hc]` 前綴（session 已綁定專案）；hc 來源由 terminal 寫入的本機指紋紀錄 `muse-hc-sent.jsonl` 對照標示，舊歷史的前綴顯示時剝除。`muse-config.json` 加 `"message_prefix": true` 可恢復舊前綴。
- 需要平行/隔離上下文時開 sub-agent：TUI `/session new <名稱>`，或 `muse terminal --session <名稱>`（hc 名稱 `muse-<名稱>`）。切換 TUI 檢視（`/session <名稱>`）不改變專案預設綁定，hc terminal 不會被檢視切換帶走；`/session default` 回專案 agent。
- 主對話（session_id 空）永遠獨立，專案工作不進主對話。
- 遷移：舊設定分開的 `herdr_session_id` 自動統一到專案 session（專案已有就用專案的，否則沿用舊 herdr 的）；舊欄位保留為 legacy alias，不刪伺服器 session。session 失效（404）自動重建並回寫綁定，alias 一併更新。
- 協作禮儀：派工給 sub-agent 時在訊息裡寫明任務範圍與回報方式；sub-agent 的結論由派工方彙整回專案 session，不要讓多個實例同時改同一批檔案（見上方認領規則）。
