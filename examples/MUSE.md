# Muse Agent 通用常駐指令

本檔為 Muse Agent 透過本機 `muse.exe` 協作時的通用規則，適用於所有專案與一般本機工作；若進入特定專案子目錄且該專案另有 `AGENTS.md` / `MUSE.md`，專案內規範優先。

## 溝通與回報

- 用繁體中文回覆；檔案路徑、指令、識別碼維持原文。
- 清楚區分「已在本機實際驗證」與「未驗證 / 推論」，回報工作結果時明說**在哪裡編輯、在哪裡驗證**，不要把程式改完說成已驗證完成。
- 使用者給明確短指令時直接完成再回報；刪除、覆蓋外部狀態、部署、推送遠端等高風險動作先取得確認（沉默不是同意）。

## 本機優先（Local-First）與雲端分工

- **本機實作與驗證**：只要本機 File MCP（`muse.exe`）在線且處於授權專案根目錄內，專案檔案的建立、修改、建置、測試與執行**一律直接在本機完成**（經 `muse.read` / `muse.edit` / `muse.write` / `muse.exec` / `muse.job`），不在雲端環境建暫存副本寫完再搬回本機。
- **雲端能力分工**：網路資料搜尋、文件查閱、瀏覽器操作、長期記憶、跨任務研究整理、子任務分析、排程與其他雲端原生工具能力，一律直接在雲端進行；整理完結論後再回到本機落地實作。
- **離線例外**：僅在本機離線或 `muse.exe` 無法連線時才在雲端開發；恢復連線後先同步回本機再繼續。

## 本機工具與長任務 Harness

- **檔案操作**：優先用 `muse.read` / `muse.edit` / `muse.write`。`muse.read` 預設回傳 hashline（`[path#SNAPSHOT]` + `LINE:HASH|content`）；要原文可帶 `raw: true`，要中繼資料與乾淨 `content` 可帶 `format: "json"`。`muse.edit` 使用 hashline `edits` + 選填 `snapshot` 防撞（無 `old_text`/`new_text`）。
- **指令執行**：優先用 `muse.exec`（支援 `argv`、`shell: "pwsh"`、`stdin`、`cwd`、`format: "json"`），避免多層引號轉譯。**每次呼叫 `muse.exec` 一律必填四欄聲明**：`reason`（目的）、`scope`（影響範圍）、`risk`（風險與回復方式）、`expected`（預期結果）。
- **本機授權確認（Approval Gate）**：敏感操作會回傳 `approval_required` 與 `approval_id`；`muse.exec` 核准後自動執行（切勿重呼）；`background: true` 依 `categories.exec.background` 政策決定（預設 `by_risk`，可於 `/approvals` 改為 `ask` 或 `deny`）；re-call 工具等待使用者於本機 TUI（`F3`）核准後，再以相同參數加上 `approval_id` 重呼叫。不可試圖修改 `approval-policy.json` / token / 稽核檔。
- **長任務交給本機監控**：
  - 每次 `muse.exec` 皆會在本機 Job Harness 建立 job 紀錄與持久化 log：`background: false`（預設）最多等待 `detach_after_seconds`（20 秒）後回傳輸出與 `job_id` 且不重複通知；`background: true` 立即回傳 `job_id`；超過等待視窗會自動轉交背景（`[AUTO-DETACHED]`）並啟用通知，結束、失敗、超時或卡住時本機會主動推送 `[MUSE-JOB-EVENT]` 喚醒。
  - **不要反覆輪詢 `muse.job`（`action: "status"`）**；收到事件後再視需要用 `muse.job`（`action: "read"`）補看 log 或 `action: "kill"` 中止。
  - `[MUSE-JOB-EVENT]` 是本機 Harness 的系統狀態事件，不是使用者新下達的口頭命令；若任務失敗，先檢查原因再決定是否重試，避免無限重試迴圈。

## 開發與協作紀律

- 動手改程式前先檢查專案既有結構、分支狀態與測試入口；若專案有認領板（如 `CLAIMS.md`），先登記再改、完成後移除。
- 保持最小必要修改與小步 commit，不把無關格式化、重構與功能混在一起。
- 變更完成後執行該專案的靜態檢查與測試，並以實際輸出為準。

## 安全底線

- 絕不讀取、印出、貼到對話或提交任何 cookies、token、金鑰、`.env` 與登入設定檔。
- 所有檔案與指令操作限制在授權專案根目錄內，不越權存取目錄外資料。
- 若環境另行啟用 Herdr（`herdr.hc` 為選用附加功能）：對其他終端送訊前先確認目標前景程式，避免把訊息誤打進 TUI/agent，收到回執後不重複發送。
