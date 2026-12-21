# AGENTS.md 常駐指令規格

muse.exe 讀取本機的 AGENTS.md / CLAUDE.md 作為常駐指令，session
首次訊息注入，之後不重複；檔案改了（指紋變化）或 `/agents reload`
會在下一則訊息重新注入。TUI、hc terminal、CLI `muse send` 共用
同一條注入路徑。`/agents` 查看載入清單與大小，welcome 顯示載入提示。

## 載入順序（後者較接近專案，衝突時以後者為準）

| 順序 | 路徑 | 來源 |
|---|---|---|
| 1 | `~/.codex/AGENTS.md` | Codex 全域（相容） |
| 2 | `~/.claude/CLAUDE.md` | Claude Code 全域（相容） |
| 3 | `~/.agents/AGENTS.md` | `.agents/` 通用全域 |
| 4 | `~/.muse/AGENTS.md`（`AGENTS.override.md` 優先）及 `~/.muse/MUSE.md` | muse 全域 |
| 5 | `<專案>/.agents/AGENTS.md` | `.agents/` 專案基底 |
| 6 | `<專案>/AGENTS.md`（`AGENTS.override.md` 優先） | 專案 |
| 7 | `<專案>/CLAUDE.md` 或 `.claude/CLAUDE.md`，再 `CLAUDE.local.md` | 專案（Claude 相容） |
| 8 | `<專案>/MUSE.md` 與巢狀目錄同上（`.agents/AGENTS.md` 基底 + 根檔） | 專案（Muse 專用）與 `@檔案` 提及沿途目錄，由淺到深 |

規則：

- `AGENTS.override.md` 與 `AGENTS.md` 同目錄時，只讀 override（Codex 行為）。
- `CLAUDE.md` 與 `.claude/CLAUDE.md` 是二選一，先存在者勝；`CLAUDE.local.md` 隨後附加。
- AGENTS.md 與 CLAUDE.md 同時存在時兩者都讀（與 Claude Code 不同：
  Claude 只在沒有 CLAUDE.md 時讀 AGENTS.md；muse 取聯集，方便混用工具）。
- 全域相容檔（Codex/Claude）都存在時也都讀，muse 自己的最後、優先權最高。
  不想重複就只留一份。
- 巢狀：訊息 `@sub/main.go` 時，`sub/` 的指令檔一併載入（closer wins）；
  專案根是天花板，不往上找父目錄。
- `CLAUDE.md` 的 `@path` import 行會展開（相對該檔目錄，`~/` 亦可），
  最多 4 跳、循環保護；找不到的 import 保留原樣。
- 合計上限 32 KiB（Codex `project_doc_max_bytes` 預設），超出截斷並在
  注入內容中註明。
- 注入格式：`<agents-md path="...">內容</agents-md>` 逐檔分隔；
  TUI 顯示歷史與 `/export` 時會剝除整塊（含開頭說明行），
  只留一行 `[AGENTS.md 已載入: N 檔]`，不刷版。注入指紋以
  磁碟上的 `muse-config.json` 為準，TUI 與 hc terminal 並行
  時也只注入一次。

## 與各工具的對照

| | Codex | Claude Code | muse.exe |
|---|---|---|---|
| 檔名 | `AGENTS.md`、`AGENTS.override.md` | `CLAUDE.md`、`.claude/CLAUDE.md`、`CLAUDE.local.md` | 全部相容 |
| 全域 | `~/.codex/AGENTS.md` | `~/.claude/CLAUDE.md` | 上述 + `~/.agents/AGENTS.md` + `~/.muse/AGENTS.md` |
| 專案 | 根目錄往 cwd 串接，近者勝 | 祖先目錄啟動載入、子目錄開檔時載入 | 根 + `@提及` 沿途巢狀，近者勝 |
| 上限 | 32 KiB | 無硬上限（建議精簡） | 32 KiB |
| @import | 無 | 有，4 跳 | 有，4 跳 |

## `.agents/` 通用目錄

`.agents/` 是正在收斂的跨工具通用目錄佈局：

```
~/.agents/
  AGENTS.md            全域常駐指令
  skills/<名稱>/SKILL.md
  mcp-settings.json    （muse.exe 未讀）
<專案>/.agents/
  AGENTS.md            專案基底指令
  skills/<名稱>/SKILL.md
<專案>/AGENTS.md       專案作用中指令
```

成熟度區分：

- **已確立**：`AGENTS.md`（AAIF 主導的開放格式，Codex 等多工具採用）、
  Agent Skills（agentskills.io，`SKILL.md` 格式，muse.exe 已支援
  `.agents/skills/`）。
- **形成中**：`.agents/` 目錄協定本身（dotagents 等草案變體），
  各工具支援程度不一；muse.exe 讀 `~/.agents/AGENTS.md` 與
  `<專案>/.agents/AGENTS.md`，`mcp-settings.json` 尚未支援。

建議放法：跨工具共用的寫 `.agents/AGENTS.md` 或根目錄 `AGENTS.md`；
muse 專屬的全域偏好寫 `~/.muse/AGENTS.md`。
