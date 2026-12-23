# Muse Playbook（Agent 精簡參考）

當使用者詢問 Muse 操作、按鍵、核准閘門、closed jobs、關閉或排解問題時，可先執行 `muse playbook`（完整手冊）或 `muse playbook --agent`（本精簡版）取得與目前 exe 一致的最新資訊。

## 必須遵守的安全與行為邊界
1. **禁止代改控制檔與憑證**：絕對不要透過 MCP 或 shell 讀寫 `approval-policy.json`、`approval-policy.sha256`、`approval-audit.jsonl`、`jobs/jobs.json`、cookies 或 token。需要變更權限時，指引使用者在本地 TUI 按 `F3`、輸入 `/approvals edit`，或執行 `muse approvals <status|lint|diff|trust|reset|allow-dir>`（`trust` 更新政策基準 hash，不同於 TUI `/approvals unlock` 解除執行期 `panic_lock`）。
2. **禁止重呼已核准的 auto-exec 工具**：`muse.exec`、`muse.job_start`、`muse.job_run` 在使用者核准後會由 daemon **自動以背景任務啟動**（原子轉為 `consumed`），並送出 `[MUSE-APPROVAL-EVENT] ... state=executing job_id=...`，結束時送出 `[MUSE-JOB-EVENT]`。收到 `approval_required` 後**不可**再帶 `approval_id` 重呼；若收到 `state=exec_failed`，向使用者說明已脫敏的失敗原因並停下確認。
3. **re-call 工具維持原流程**：`muse.read`、`muse.write`、`muse.edit`、`muse.job`（`action=kill`）、`muse.batch`、`herdr.hc` 核准後會送出 `state=approved_once`，再以完全相同參數加上 `approval_id` 重呼。
4. **背景任務與工具合併**：派送 `muse.exec`、`muse.job_start`、`muse.job_run` 時永遠帶入目前 session 的 `notify_session`，完成通知才會回到本對話。背景任務查詢與控制統一使用 `muse.job`（`action: "list" | "status" | "read" | "kill"`）；Closed Jobs 草稿讀寫統一使用 `muse.job_draft`（`action: "get" | "set"`）。
5. **Closed Jobs 模式與暴露閘控**：若被拒於 `closed_jobs.raw_exec_denied`，不要嘗試改寫成其他 shell 繞過；請先呼叫 `muse.job_templates` 查看可用範本，再透過 `muse.job_run` 呼叫。`muse.job_templates`/`muse.job_run` 僅於 `closed_jobs.enabled` 為 true 或狀態為 `sealed` 時暴露；`herdr.hc` 在 `exposure` 未設時會依 `PATH` 是否有 `hc` 自動隱藏或暴露。
6. **勿擅自關機或改動 autostart**：未經使用者明確要求，不要執行 `muse shutdown`、`muse update --restart-terminal`、`muse terminal restart` 或 `muse autostart off`。

## 常用使用者入口速查
- **說明與手冊**：`muse playbook`、`muse playbook --agent`、`muse help`、TUI `/help`、`/help playbook`、`/help playbook agent`、`F1`/`?`
- **核准視窗**：`F2` 官方雲端核准、`F3` 本機電腦核准（多筆可用 `[` / `]` 或 `PgUp` / `PgDn` 切換，切換重設選項與 400ms Enter 防誤按鎖）
- **背景任務**：`F4` 或 `/jobs`（`Tab` 切欄、`Space`/`PgDn` 翻頁、`/` 搜尋、`x`/`K` 強制停止、`q`/`Esc` 關閉）
- **設定、匯出與技能**：TUI `/settings [theme|lang|bell|sidebar|diff]`、`/export [路徑|copy]`、`/skills [名稱] [參數]`（或 `/<名稱>`）
- **編輯與換行**：`Shift+Enter` / `Ctrl+J` / `Alt+Enter` 換行、`Ctrl+O` 展開 paste chip、`Alt+B/F` 與 `Ctrl+←/→` 詞彙移動、`Ctrl+B` 開關側欄（或 `/settings sidebar`）
- **政策與診斷**：`muse approvals status|lint|diff|trust|reset|allow-dir`、`muse debug <subscribe|history> [flags]`、`TUI /approvals [status|edit|lock|unlock|pause 30|revoke]`（`trust` 更新基準 hash；TUI `unlock` 解除執行期 `panic_lock`）
- **換版、終端與關閉**：`muse update <新exe>`（備份至 `_archive/`，不中斷舊 TUI）、`muse terminal restart [--name muse]`、`muse shutdown`（保留 `autostart` 設定，無 `stop` 別名）
