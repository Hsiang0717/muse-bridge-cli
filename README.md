# muse.exe — 一個 exe 搞定

把 `muse.exe` 放在一個固定位置（例如 `C:\Users\Administrator\muse\`），不用每個專案複製一份。設定、登入狀態、token 都存在 exe 旁邊。

## 第一次使用

1. 雙擊 `muse.exe`
2. 它會開啟瀏覽器讓你登入 muse.ai，登入後自動儲存，不用複製任何東西
3. 接著自動啟動 file MCP + Tailscale Serve，並開啟聊天介面

之後雙擊就直接回到上次的專案和聊天介面。

## 切換專案

聊天介面裡：

- `/project` — 開專案切換選單（目前專案預選）
- `/project D:\path\to\project` — 加入並切換到該資料夾
- `/project 名稱` — 切換到已加入的專案

切換後，Muse 經 file MCP 能操作的範圍立刻跟著換到新專案（根目錄限制照樣生效，不能跳出專案資料夾）。

也可以從命令列：`muse.exe D:\path\to\project` 直接開該專案。切換專案時，聊天 session 也會跟著切到該專案自己的 session。

## Session = agent 實例（不汙染主對話）

一個 session 就是一個 agent 實例（有自己的上下文），不是溝通管道。每個專案有一個預設 agent 實例，**TUI 和 Herdr hc terminal 共用同一個 session**：其他 agent 用 `hc send muse` 送的訊息會直接出現在 TUI 裡，標示「You（hc）」，你不用切換就看得到。專案工作不會進主對話（主對話永遠是獨立的）。

聊天介面裡：

- `/session` 或 `/session list` — 列出 agent 實例（`*` 是目前檢視）
- `/session new 名稱` — 建立 sub-agent 實例（自己的上下文）並切換檢視；不改變專案預設，hc terminal 照樣對專案 agent 說話
- `/session 名稱|id` — 切換檢視到既有實例
- `/session default` — 回到專案預設 agent
- `/session main` — 回到主對話

訊息送出的是純文字，不再帶 `[project: 路徑]` / `[via hc]` 前綴（session 已綁定專案，路徑是多餘的）；hc 來源由本機指紋紀錄（exe 旁 `muse-hc-sent.jsonl`）標示。想恢復舊前綴，在 `muse-config.json` 加 `"message_prefix": true`。

狀態列會顯示目前檢視的實例。TUI 閒置時每約 6 秒同步目前 session 的新訊息：在 web、手機或 `hc send muse` 送進同一個 session 的訊息，會自動出現在 TUI 裡（重複的會去重）。

命令列：`muse terminal` 預設就是專案 agent（與 TUI 共用）；`muse terminal --session 名稱` 為某個 sub-agent 實例開 hc 終端，hc 名稱建議 `muse-<名稱>`（例如 `hc run --bg --name muse-reviewer muse.exe terminal --session reviewer`，其他 agent 用 `hc send muse-reviewer` 呼叫它）；`--session main` 用主對話。`muse send "訊息" --session 名稱` 送到指定實例。

舊版設定裡分開存的 herdr session 會自動遷移：專案已有 session 就用專案的，否則沿用舊 herdr session 當專案預設；舊欄位保留為 alias，伺服器上的 session 不會被刪除。

## Herdr

```
hc run --bg --name muse C:\Users\Administrator\muse\muse.exe terminal
hc send muse "幫我看這個專案"
hc wait muse --output "<<<MUSE-READY>>>"
hc read muse --lines 50
```

其他 agent 用同樣方式呼叫。回覆包在 `<<<MUSE-REPLY-BEGIN>>>` / `<<<MUSE-REPLY-END>>>` 之間，訊息會自動帶上目前專案路徑。

送出後先等 `<<<MUSE-RECEIVED #N>>>`：看到它代表訊息已收到並排入佇列（前一則還在回覆時也會立刻出現），不要因為還沒回覆就重送，重送會變成兩則。序號每則遞增；多行訊息用 `<<<BEGIN>>>` … `<<<SEND>>>` 包起來，收到 `<<<SEND>>>` 才算一則完整訊息並回執。永遠送到名稱 `muse`，不要用 `t8x` 這類地址——terminal 重開地址就變，名稱不變。

TUI 與 terminal 模式會輸出 OSC 7501 狀態（idle/working/done/blocked/error，等核准時 blocked 加 `kind=permission`），Herdr 原生追蹤 status/turn，`hc wait muse` 可直接等它停下來。Muse 經 `herdr.hc` 送訊給其他 agent 時會注入 `HC_TERMINAL_ID`，訊息帶 `<hc from="tXX muse">` 來源標籤；send 結果附帶目標前景程式（`[hc-target] foreground=...`），送之前先確認對方是 shell 還是 TUI/agent。

## 指令

| 指令 | 用途 |
|---|---|
| `muse [路徑]` | 登入檢查 + file MCP + 聊天介面（雙擊就是這個） |
| `muse terminal [--session 名稱\|main]` | Herdr hc 迴圈（預設與 TUI 共用專案 session；--session 名稱 = sub-agent 實例） |
| `muse serve [路徑]` | 只跑 file MCP，無介面 |
| `muse login` | 開瀏覽器登入，自動存 cookies |
| `muse status` | 登入、連線、專案狀態 |
| `muse send "訊息" [--session 名稱\|main]` | 送出並印出回覆（預設主對話） |
| `muse skills [list]` | 列出 Agent Skills |
| `muse update <新exe> [--restart-terminal]` | 安全換版：先驗證新 exe、備份舊版到 `_archive/`、改名換入、失敗自動回滾；不動 cookies/config/token/profile |
| `muse restart-terminal [--name muse]` | 重啟 Herdr hc terminal 並等 `<<<MUSE-READY>>>` |

### 自動更新（雲端部署新版）

雲端 Muse 把新 exe 送到本機（例如 `muse.new.exe`）後執行：

```
.\muse.exe update .\muse.new.exe --restart-terminal
```

更新只換 exe 本身：執行中的舊程序改名為 `muse.old.exe` 繼續跑，舊版另備份一份到
`_archive\muse-<舊版>.exe`，新版版本寫入 `muse-version.txt`。新 exe 驗證不過
（`version` 跑不起來）就完全不動；換入後驗證失敗自動回滾。`--restart-terminal`
會 kill 名稱 `muse` 的 hc terminal、用新版重開並等 READY。開著的 TUI 不會被殺：
它偵測到磁碟上版本較新時顯示「新版已部署，重開 TUI 生效」banner。`muse status`
同時顯示執行中與磁碟上版本。

聊天介面：`/help` 看指令；核准請求會跳出選項（←/→ 選、Enter 送出、PgUp/PgDn 看細節、Esc 關閉不決定、F2 重開）。

## 聊天介面提示（TUI）

- 畫面上方常駐顯示目前專案、Session、file MCP 狀態與 Herdr `hc` 狀態（例如 `hc: muse@t8j live`；沒找到 muse terminal 或沒裝 `hc` 也會明說）。啟動時有歡迎區塊，寫明其他 agent 如何用 `hc send muse "..."` 呼叫 Muse。
- 輸入框 placeholder 會輪換提示（`/ 查看指令`、`@檔案 附加`、`/project 切換專案` 等）；回覆中、待核准、連接中會改顯示對應狀態。
- 輸入 `/` 開指令選單（`Ctrl+P` 指令面板同一個選單）：附中文說明；打字即時篩選，`↑↓`/`Ctrl+P`/`Ctrl+N` 選擇（到底循環），`PgUp`/`PgDn` 跳頁，`Home`/`End` 首尾，`Tab` 填入編輯，`Enter` 確認，`Esc` 關閉選單（保留輸入）。
- 子選單：`/project`、`/session`、`/theme`、`/skills`、`/skill`、`/agents`、`/bell`、`/attach` 選了指令後再選項目（專案/session/主題/skill/檔案清單，預選目前值）；`→` 進子選單，`←`/`Shift+Tab`/`Esc` 回上一層（不直接全關），子選單 `Enter` 直接執行、`Tab` 只填入。裸指令 `Enter` 直接開子選單（`/project`、`/session`、`/theme`、`/bell`、`/agents`、`/skills`、`/attach`）；清單與說明（`/help`、`/status`、`/history`、`/search`、`/agents view`）用覆蓋面板呈現，結果與錯誤只顯示在狀態列，不洗對話視窗。
- 輸入 `@` 開檔案選單：模糊搜尋目前專案檔案（略過 `.git`、`node_modules` 等），`Tab`/`Enter` 補完路徑，`→` 進資料夾、`←` 回上一層；路徑含空格會自動加引號。核准 picker 用 `←/→/↑/↓/Tab` 移動（循環）、數字鍵直選、`PgUp`/`PgDn` 細節、`Esc` 先關細節再關選單。
- 選項按鈕（App 的 `create_options`）：最新一則未回答的選項會釘在輸入框上方，`↑↓`/`Ctrl+P`/`Ctrl+N` 選擇、`Enter` 或滑鼠點選送出該選項原文（與 App 點按鈕相同）、`Esc` 忽略；直接打字回覆永遠可用，送出任何訊息後選項即失效。已回答/過期的選項只留 `[選項：…]` 摘要行。內部標記（widget token、AGENTS.md 注入區塊、hc/terminal 協議標記等）一律經顯示淨化管線轉成摘要，不會以原始碼出現在畫面、匯出或複製內容裡。
- 底部常駐快捷鍵提示；輸入框空白時按 `?` 開快捷鍵說明，`Esc`/`?` 關閉。`PgUp`/`PgDn` 捲動對話，`Esc` 在回覆中是中斷顯示（回覆若在背景完成，會經同步出現在 session 裡）。
- 對話區右側有卷軸（`█` 滑塊、`│` 軌道），滑鼠滾輪捲動對話（每格 3 行，`Shift+滾輪` 9 行，視終端機是否回報 Shift）；點卷軸可跳到該位置，拖曳也可以。指令/`@` 選單開啟時，在選單上滾輪改為移動選取，點選單項目直接補完；點輸入框聚焦。
- 在底部時新訊息自動跟隨捲到底；捲上去看舊訊息時不會被新訊息拉走，底部會顯示「↓ 新訊息」，按 `End` 或點它回到底部。`PgUp`/`PgDn` 照常捲動，輸入框空白時 `Home`/`End` 回到頂部/底部（`Ctrl+Home`/`Ctrl+End` 隨時可用）。
- 滑鼠拖曳可直接選取對話文字（反白顯示），放開自動複製到剪貼簿；點一下清除選取，`Esc` 也可清除。`Ctrl+C` 在有選取時複製、無選取時離開，`Ctrl+Shift+C` 一律複製，`Shift+方向鍵` 可擴大/縮小選取。拖到畫面上下緣會自動捲動延伸選取。複製同時走系統剪貼簿與 OSC 52（Windows Terminal 支援）。不想放開就自動複製，可在 `muse-config.json` 加 `"copy_on_release": false`，改用 `Ctrl+C` 手動複製。終端機原生的 `Shift+拖曳` 選取仍可用。

## exe 旁邊的檔案

- `muse-config.json` — 專案清單、目前專案、各專案綁定的 session
- `cookies.txt` — 登入狀態（不要分享）
- `muse-token.txt` — file MCP token（不要貼到聊天裡；舊的 `muse-agent-token.txt` 會自動沿用）
- `muse-go-profile/` — 登入專用瀏覽器設定檔
- `muse-audit.log` — file MCP 操作記錄（更新/重啟也記在這）
- `muse-version.txt` — 磁碟上 exe 的版本（`muse update` 寫入）
- `muse.old.exe` — 上一版執行檔（更新時改名保留，確認新版穩定後可刪）

想撤銷：刪掉 `cookies.txt`、`muse-token.txt` 和 `muse-go-profile/`，並在 Tailscale 後台移除裝置。

## AGENTS.md 常駐指令

相容 Codex / Claude Code / `.agents/` 通用佈局：專案根目錄放 `AGENTS.md`
（或 `CLAUDE.md`、`.agents/AGENTS.md`），全域放 `~/.muse/AGENTS.md`
（也讀 `~/.agents/AGENTS.md`、`~/.codex/AGENTS.md`、`~/.claude/CLAUDE.md`）。
session 首次訊息注入，之後不重複；改檔或 `/agents reload` 下一則重新注入。
`/agents` 查看載入清單。載入順序、override、巢狀、@import、32KiB 上限
見 `docs/agents-md.md`。

## Agent Skills

相容 Claude Code / OpenCode / Codex 的 Agent Skills 格式：一個資料夾一個 skill，
裡面放 `SKILL.md`（YAML frontmatter 的 `name`、`description` + Markdown 指示內文）。

發現位置（同名時前面優先）：

1. `<專案>/.muse/skills/<名稱>/SKILL.md`
2. `<專案>/.claude/skills/`、`<專案>/.agents/skills/`（相容既有 skill）
3. `~/.muse/skills/`，以及 `~/.claude/skills/`、`~/.agents/skills/`

聊天介面裡：

- `/skills` — 列出 skill（名稱、說明、來源路徑），同時重新掃描
- `/skill <名稱> [參數]` — 呼叫 skill
- `/<skill名稱> [參數]` — 直接呼叫（也會出現在 `/` 指令選單）；與內建指令同名時改用 `/skill <名稱>`
- 呼叫時 skill 內文以 `<skill>` 區塊送給 Muse，參數附在後面；內文裡的
  `$ARGUMENTS` 會代入參數，`${CLAUDE_SKILL_DIR}` 代入 skill 資料夾路徑
- 回覆中呼叫會排入佇列

命令列 `muse skills list` 也可列出。範例在 `examples/skills/`
（`code-review`、`commit-message`），複製到專案 `.muse/skills/` 即可用。
Herdr terminal（`hc`）協定不變，skills 是 TUI/CLI 功能。

## 自訂指令

`<專案>/.muse/commands/<名稱>.md` 放指令模板，聊天介面裡 `/<名稱> [參數]` 呼叫，
也會出現在 `/` 選單與 `/help`；模板裡的 `$ARGUMENTS` 會代入參數。
與內建指令同名時內建優先；與 Agent Skill 同名時 skill 優先。

## 誠實說明

- 主對話回覆用 live delta 串流顯示；session（側邊對話）沒有 live 事件，靠 history 輪詢（0.5–2 秒自適應），所以串流感較弱但一樣會顯示 partial。
- TUI 同步靠閒置輪詢 history（約 6 秒），不是即時推送；來源標籤（web/手機等）只在事件有帶來源欄位時顯示。
- 工具活動行只在 live 事件有提供時顯示。
- 核准選項由伺服器定義，本程式照實呈現與送出。
- 附件目前是把路徑隨訊息送出，Muse 經 file MCP 讀取；圖片位元組上傳尚未實作。

## 主流 code agent CLI 操作（參考 OpenCode/Codex/Gemini CLI/Crush）

- 多行輸入：`Ctrl+J`（或 `Alt+Enter`）換行，`Enter` 送出整段；狀態列顯示草稿行數。
- 訊息佇列：回覆中按 `Enter` 排入佇列，回覆完成自動送下一則；輸入框空白時 `Esc` 收回最新一則。
- `Ctrl+R` 搜尋輸入歷史（打字篩選，`↑↓`/`Ctrl+R` 找新舊，`PgUp`/`PgDn` 跳，`Home`/`End` 首尾，`Enter`/`Tab` 選取）；`Ctrl+G` 外部編輯器（`$EDITOR`，Windows 預設記事本）；`Ctrl+P` 指令面板。
- 輸入框空白時按 `!` 進入本機指令模式：提示符號由 `>` 變橘色 `!`，輸入指令（如 `git status`）Enter 在專案目錄執行，輸出顯示在對話區，執行後回到一般模式；Esc 或刪掉 `!`（空指令時 Backspace）離開。
- `/export [路徑]` 匯出對話 Markdown；`/copy` 複製上一則回覆；`/theme dark|light`；`/bell` 回覆完成鈴聲。
- 與成熟 CLI 的功能對照、待做與不適用項目見 `docs/tui-feature-gap.md`。
- 即時工作狀態：底部狀態列顯示 Muse 正在做什麼（思考中／串流回覆／讀取・修改檔案／執行指令／等待核准），含 spinner 與已用時間、佇列數，以及各 hc agent 狀態（idle/working/blocked）。活動證據來自 file MCP audit log（`muse-audit.log`，只記工具與目標路徑/指令，不記內容）。
