# 認領板（改檔案前先登記，見 docs/async-collaboration.md）

| 檔案/範圍 | 負責方 | 開始 | 說明 |
|---|---|---|---|
| tui.go, chat.go, gateway.go, main.go, tui_events.go（新）, probe 相關新檔與測試 | 雲端 Muse | 2026-12-18 15:40 | 事件驅動同步：移除定時 poll，先真機 probe chat.subscribe side session |
