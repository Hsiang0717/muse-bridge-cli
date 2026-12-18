---
name: commit-message
description: 依變更內容產生 Conventional Commits 格式的 commit 訊息
---

# Commit 訊息

依使用者提供的 diff 或變更說明，產生 commit 訊息：

- 格式：`<type>(<scope>): <subject>`，type 用 feat/fix/refactor/docs/test/chore。
- subject 用祈使句、50 字內、不加句號；中文或英文跟隨專案既有 commit 風格。
- 有需要說明「為什麼」時加 body，每行 72 字內，條列重點。
- 破壞性變更在 body 加 `BREAKING CHANGE:` 說明。
- 只輸出訊息本身，不要解釋；不確定 scope 時省略 scope，不要亂猜。

使用者提供的變更說明：$ARGUMENTS
