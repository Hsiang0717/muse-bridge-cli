<p align="center">
  <img src="docs/assets/hero-banner.jpg" alt="muse-bridge-cli Hero Banner" width="100%" />
</p>

<h1 align="center">muse-bridge-cli</h1>

<p align="center">
  <strong>Single-Binary Local Bridge, Sandboxed File MCP Daemon &amp; Event-Driven Job Harness for Cloud Muse Agent</strong>
</p>

<p align="center">
  <a href="README_zh-TW.md">繁體中文版 README</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#tui-preview">TUI Preview</a> ·
  <a href="#performance--latency-trends">Latency Trends</a> ·
  <a href="#mcp-tool-suite">MCP Tools</a> ·
  <a href="#tui-commands--shortcuts">TUI Commands</a> ·
  <a href="#quick-start">Quick Start</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Go-1.26-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26" />
  <img src="https://img.shields.io/badge/Platform-Windows%20%7C%20Linux%20%7C%20macOS-1f2937?style=flat-square" alt="Platform" />
  <img src="https://img.shields.io/badge/Protocol-Noise%20XX%20%2B%20MCP-6366f1?style=flat-square" alt="Protocol" />
  <img src="https://img.shields.io/badge/Status-Beta%20v0.2.0--beta.1-3b82f6?style=flat-square" alt="Beta v0.2.0-beta.1" />
</p>

---

**`muse-bridge-cli`** (`muse.exe`) is a standalone Go binary that turns your local workstation into a first-class execution environment for a **Cloud Muse Agent** — without exposing your machine outside a root-confined sandbox or blocking cloud agent turns on long-running commands.

### Why `muse-bridge-cli`?

- **One Binary, Zero External Prerequisites**: Works completely standalone (Bubble Tea TUI + background File MCP daemon + native Job Harness). Optional [Herdr (`hc`)](https://github.com/herdr) integration is cleanly decoupled as an add-on.
- **Auto-Detach Local Job Harness**: Short commands run synchronously in `muse.exec`; anything exceeding the threshold (default **20s**) is seamlessly promoted to a local background job — preserving pre/post-detach output with zero lost bytes — and wakes the Cloud Muse Agent once via Noise XX `chat.stream` when finished, failed, timed out, or stalled.
- **Approval Gate & Separated Admin IPC**: Policy-driven local approval engine (`internal/mcp/approval_*.go`) with peercred/ACL-separated admin transport, CAS policy editor (`/approvals`), multi-pending local approval modal (`F3`), `[MUSE-APPROVAL-EVENT]` system notifications, and auto-execution of approved `job_start`/`job_run`/`exec` calls.
- **Defense-in-Depth Local Sandbox**: Path canonicalization & junction/symlink ancestor confinement, atomic file writes, cross-platform ACL helpers, bidirectional git worktree verification, constant-time Bearer auth, SHA-256 `if_match` atomic file edits, Windows Job Object (`KILL_ON_JOB_CLOSE`) / Unix PGID process-tree cleanup, and `.bat`/`.cmd` injection guards.
- **Clean `~/.muse/` Workspace & `MUSE.md`**: Runtime config, credentials, tokens, logs, and Muse-specific instructions (`MUSE.md`) live cleanly in `~/.muse/` (`MUSE_HOME`), keeping project repositories clutter-free while staying compatible with cross-tool `AGENTS.md`, `CLAUDE.md`, and Agent Skills (`SKILL.md`).
- **Isolated Upstream Protocol Layer (ACL)**: All reverse-engineered web/gateway endpoints, wire markers, and event/history decoders are isolated in [`internal/protocol/endpoints.go`](internal/protocol/endpoints.go) and sibling ACL files (guarded by `acl_guard_test.go`) so upstream changes require minimal, localized updates.

---

## Architecture

Cloud Muse Agent is a **stateful remote agent**, not a stateless LLM API. The codebase follows a strict 6-layer, zero-cycle `cmd/` + `internal/` DAG (`internal/i18n → internal/config → internal/protocol → internal/session → internal/mcp | internal/terminal | internal/tui → cmd/muse`) and bridges the agent across two decoupled channels:

```mermaid
flowchart LR
    subgraph Cloud["Cloud Muse Agent"]
        Agent["Stateful Cloud Agent<br/>(Memory / Browser / Sessions)"]
    end

    subgraph Local["Local Workstation (Single muse Binary)"]
        Daemon["muse serve Daemon<br/>127.0.0.1:8765"]
        Sandbox["Path &amp; Worktree Sandbox<br/>internal/mcp/exec.go · internal/config/isolation.go"]
        Harness["Local Job Harness<br/>Job Object / PGID + Event Watcher"]
        TUI["Bubble Tea TUI<br/>Multi-session + /diff + Approvals"]
        Home["~/.muse/<br/>config · cookies · token · MUSE.md"]
    end

    Agent -->|"Pull: MCP JSON-RPC<br/>(Tailscale Serve HTTPS)"| Daemon
    Daemon --> Sandbox
    Daemon -->|"Auto-Detach (&gt;20s)<br/>or muse.job_start"| Harness
    Harness -->|"Push: [MUSE-JOB-EVENT]<br/>Noise XX Fire-and-Forget"| Agent
    TUI <-->|"Live Subscribe + Chat<br/>(Noise XX WebSocket)"| Agent
    Daemon -.-> Home
    TUI -.-> Home
```

---

## TUI Preview

<p align="center">
  <img src="docs/assets/tui-preview.png" alt="muse-bridge-cli Editorial Studio TUI Screenshot (Tokyo Midnight)" width="100%" />
</p>

<sub>Rendered from the <code>v0.1.0-beta.1</code> Bubble Tea TUI with synthetic demo data (Tokyo Midnight theme, live sidebar via <code>Ctrl+B</code>, semantic <code>You</code> / <code>Muse</code> / <code>System Event</code> turns, and running Job Harness telemetry). <code>v0.2.0-beta.1</code> adds Bubble Tea v2, Approval Gate modals/editor, split-pane <code>/jobs</code>, and bundled playbooks.</sub>

---

## Performance & Latency Trends

Remote MCP calls over WAN/Tailscale typically incur **1.5–2.0s RTT per tool call**. `muse-bridge-cli` solves the two biggest bottlenecks: **multi-op round-trip accumulation** (`muse.batch`) and **cloud turn blocking / premature timeouts** (Auto-Detach Local Job Harness).

<p align="center">
  <img src="docs/assets/latency-trend.svg" alt="Latency and Agent Blocking Trend Chart" width="100%" />
</p>

```mermaid
xychart-beta
    title "Multi-Operation Workflow Latency: Sequential MCP vs muse.batch (Seconds)"
    x-axis ["1 op", "3 ops", "5 ops", "8 ops", "10 ops"]
    y-axis "Total Wall Time (s)" 0 --> 20
    line "Sequential MCP (~1.75s RTT)" [1.8, 5.3, 8.8, 14.0, 17.5]
    line "muse.batch (1 round trip)" [1.8, 1.9, 2.0, 2.2, 2.3]
```

| Bottleneck | Legacy File MCP | `muse-bridge-cli` |
|---|---|---|
| 10-step read/edit workflow | ~17.5s (10 round trips) | **~2.3s** via `muse.batch` (-87%) |
| Long build / test (2–10 min) | Blocks cloud turn, hard-killed at 60s | **Capped at 20s** auto-detach + event push wake-up |
| Windows shell quoting & encoding | `cmd /C` triple-escaping + CP950 garble | `argv` array + `shell: "pwsh"` UTF-16LE / UTF-8 |
| Orphan child processes on timeout | `Process.Kill()` leaks grandchildren | Windows **Job Object** (`KILL_ON_JOB_CLOSE`) / Unix PGID |
| Concurrent edit collisions | Blind first-match overwrite | SHA-256 `if_match` + `require_unique` + atomic rename |

---

## MCP Tool Suite

Exposed on `127.0.0.1:8765/mcp` (Bearer-authenticated; pair with `tailscale serve --bg 8765`):

| Tool | Capabilities |
|---|---|
| `muse.read` | Root-confined file read / directory listing, 8 MiB OOM guard, opt-in `format: "json"` with `sha256` & line count |
| `muse.edit` | Atomic tmp+rename edits with `if_match` (SHA-256 optimistic lock), `require_unique`, `replace_all`, and unified diff log |
| `muse.write` | Atomic overwrite or append with automatic parent directory creation |
| `muse.exec` | Direct `argv` (no shell, `.bat/.cmd` guard), `shell: "pwsh"` (UTF-16LE `-EncodedCommand` + long-script fallback), `stdin`, `cwd` confinement, `format: "json"` (`exit_code`/`stdout`/`stderr`/`duration_ms`), and **20s Auto-Detach** |
| `muse.job_start` | Native background job with OS event wait, `timeout_seconds`, `idle_timeout_seconds` (`stalled` alert), and automatic `[MUSE-JOB-EVENT]` push |
| `muse.job` | Manage background jobs (scoped to project) via `action`: `"list"` / `"status"` / `"read"` / `"kill"`. `list`/`status`/`read` are read-only (log paging via `offset`/`limit` or `tail_lines`, allowed in `muse.batch` `parallel: true`); `kill` terminates the job and its process tree (`high_risk`, irreversible, requires single-use approval when gated) |
| `muse.job_templates` | List user-defined Closed Jobs templates and parameter schemas (read-only; exposed only when `closed_jobs.enabled` is true or state is `sealed`) |
| `muse.job_draft` | Read or update the co-editable Closed Jobs draft via `action`: `"get"` / `"set"` (human must seal before templates execute; exposed unless explicitly `hidden`) |
| `muse.job_run` | Run a sealed Closed Jobs template by name with validated parameters (`argv`-only, no shell; exposed only when `closed_jobs.enabled` is true or state is `sealed`; mutating jobs require single-use approval and auto-execute) |
| `muse.batch` | Execute up to 32 MCP ops in 1 round trip with shared `project`, `stop_on_error`, 2 MiB output cap, atomic pre-flight approval check, and opt-in `parallel: true` for pure read-only ops (`muse.read`, `muse.job` with `action: list\|status\|read`) |
| `herdr.hc` | Optional Herdr (`hc`) bridge (auto-gated on `hc` in `PATH` unless overridden with `exposure: "exposed"` / `"hidden"`) |

**Tool exposure gating:** `muse.exec` and `muse.job_start` are hidden when `closed_jobs.deny_raw_exec` is effective. `herdr.hc` is auto-gated on `hc` in `PATH` when `exposure` is unset (explicit `"exposed"` forces visible, `"hidden"` always hides). `muse.job_templates` and `muse.job_run` are hidden unless `closed_jobs.enabled` is true or closed-jobs state is `sealed`; `muse.job_draft` remains exposed unless explicitly set to `"hidden"`.

**Local Admin Control Plane (never mounted on `:8765`):** runs on a physically separated listener — `127.0.0.1:8766` (default, dynamic fallback persisted to `MUSE_HOME/admin.addr`) on Windows, or a `0o600` Unix domain socket with peer UID verification (`SO_PEERCRED` / `LOCAL_PEERCRED`) on macOS/Linux. Protected by a separate `admin-token.txt` Bearer token; rejects browser `Origin`, proxy/`Tailscale-*`/`X-Forwarded-*` headers, and non-loopback `Host`.
- Core & jobs: `/admin/root`, `/admin/status`, `/admin/jobs`, `/admin/jobs/audit`, `/admin/jobs/<id>/kill`, `/admin/shutdown`
- Closed Jobs & outbox: `/admin/closed-jobs`, `/admin/closed-jobs/draft`, `/admin/closed-jobs/seal`, `/admin/closed-jobs/unseal`, `/admin/closed-jobs/run`, `/admin/outbox`, `/admin/outbox/<id>/<ack|retry>`
- Approvals: `/admin/approvals/pending`, `/admin/approvals/decide`, `/admin/approvals/grants`, `/admin/approvals/grants/<id>`, `/admin/approvals/policy`, `/admin/approvals/policy/ack-reload`, `/admin/approvals/mode`, `/admin/approvals/heartbeat`

---

## TUI Commands & Shortcuts

### Slash Commands (`/`)

| Command | Description |
|---|---|
| `/help [playbook\|playbook agent]` | Show commands, shortcuts, or the bundled user / agent playbooks (`muse playbook [--agent\|--path]` in CLI) |
| `/project [path\|name]` | List or switch active project (File MCP root & project session follow immediately) |
| `/session [list\|new <name>\|<name>\|default\|main]` | Manage agent instances: switch views, spawn isolated sub-agents, or return to project default / main chat |
| `/status` | Inspect current project, session, File MCP daemon, and optional Herdr `hc` status |
| `/settings [theme\|lang\|bell\|sidebar\|diff]` | Preferences with 2-level submenus: `theme <name>`, `lang <code>` (persisted; `MUSE_LANG` takes precedence), `bell <on\|off>`, `sidebar`, `diff <expand\|collapse>` |
| `/jobs [job-id]` | Open the split-pane `/jobs` manager (`F4`; active & Closed Jobs tab, kill API, log inspection) |
| `/approvals [status\|edit\|lock\|unlock\|pause\|revoke]` | Manage Approval Gate policies (CAS save, editor Tab 4 `Closed Jobs`) and runtime state (TUI `/approvals unlock` clears runtime `panic_lock`; CLI `muse approvals trust` updates policy baseline hash) |
| `/diff` | View recent local `muse.edit` / `muse.write` unified diffs (expand/collapse default via `/settings diff`) |
| `/search <keyword>` | Search the current viewport |
| `/export [path\|copy]` | Export conversation to Markdown, or `copy` the last reply to clipboard |
| `/agents [reload]` | Inspect loaded `MUSE.md` / `AGENTS.md` / `CLAUDE.md` files or force re-injection |
| `/skills [name] [args]` | List or invoke Agent Skills (`SKILL.md`, also callable directly via `/<skill-name>`) |
| `/clear` · `/restart` · `/shutdown` · `/quit` | Clear screen, hot-restart TUI (preserving draft & session after `muse update`), gracefully shut down daemon + TUI (`muse shutdown` in CLI, no `stop` alias), or quit |

Custom slash commands can also be added as Markdown templates under `<project>/.muse/commands/<name>.md` or `~/.muse/commands/<name>.md` (`$ARGUMENTS` expands inline).

### Key Shortcuts

- **Command & File Menus**: `/` or `Ctrl+P` (command palette + 2-level submenus with `→`/`←`; `Esc`/`←` steps back one level), `@` (fuzzy file picker)
- **Multiline & Queue**: Bubble Tea v2 editable multi-line composer with native `Shift+Enter`, `Ctrl+J` / `Alt+Enter` (newline), paste chips (`Ctrl+O` expand), `Enter` (send, or queue while agent is busy; `Esc` pops queued message)
- **Power Tools**: `!` on empty input (run local shell command inline), `Ctrl+B` (toggle sidebar, or `/settings sidebar`), `Ctrl+R` (reverse history search), `Ctrl+G` (open `$EDITOR`), `F1`/`?` (shortcut overlay), `F2` (reopen pending cloud approval picker), `F3` (open local Approval Gate modal with multi-pending switching), `F4` (toggle `/jobs`)
- **Navigation & Copy**: Mouse wheel / scrollbar / `PgUp`/`PgDn` to scroll; drag-select auto-copies via system clipboard + OSC 52 (`Ctrl+Shift+C` always copies)

---

## Quick Start

### 1. Build from Source

Requires Go 1.26+ (or Docker via the included `Taskfile.yml`):

```bash
go build -ldflags "-X main.buildVersion=$(git rev-parse --short HEAD)" -o muse ./cmd/muse
```

Cross-compile for Windows from Linux/macOS:

```bash
GOOS=windows GOARCH=amd64 go build -ldflags "-X main.buildVersion=$(git rev-parse --short HEAD)" -o muse.exe ./cmd/muse
```

Or build versioned release artifacts with SHA-256 checksums under `dist/` (reads `VERSION`):

```bash
# Windows (native go or WSL docker-debian golang:1.26)
pwsh -NoProfile -ExecutionPolicy Bypass -File scripts/release.ps1 -Verify

# Linux / macOS / Docker
sh scripts/release.sh
```

### 2. First Launch

```bash
# Interactive wizard: browser login -> background MCP daemon -> Bubble Tea TUI
./muse /path/to/your/project

# Headless File MCP daemon only
./muse serve /path/to/your/project

# Check auth, Noise XX gateway, sessions, and binary version
./muse status

# Fire-and-forget notification into a session
./muse send "Build finished" --session my-project --wait 0

# Other CLI utilities
./muse approvals <status|lint|diff|trust|reset|allow-dir>   # trust updates policy baseline hash (distinct from TUI /approvals unlock)
./muse terminal restart [--name muse]                       # restart Herdr hc terminal
./muse debug <subscribe|history> [flags]                    # read-only upstream wire diagnostics
./muse shutdown                                             # graceful shutdown (preserves autostart; no stop alias)
```

### 3. Configuration Layout (`~/.muse/`)

All runtime state is centralized in `~/.muse/` (override with `MUSE_HOME`):

```text
~/.muse/
├── MUSE.md            # Global Muse-specific standing instructions
├── muse-config.json   # Registered projects, active root, session bindings
├── cookies.txt        # Browser session cookies (0600, never commit)
├── muse-token.txt     # File MCP Bearer token (0600, never share)
├── browser-profile/   # Dedicated Chromium login profile
├── commands/          # Global custom slash commands (*.md)
├── skills/            # Global Agent Skills (<name>/SKILL.md)
├── muse-audit.log     # File MCP & job notification audit trail
└── muse-diff.log      # Capped unified diffs for TUI /diff viewer
```

Instruction precedence (later wins): `~/.codex/AGENTS.md` → `~/.claude/CLAUDE.md` → `~/.agents/AGENTS.md` → `~/.muse/MUSE.md` → `<project>/AGENTS.md` → `<project>/CLAUDE.md` → `<project>/MUSE.md`.

---

## Development & Verification

The repository includes an agent-first verification harness ([`Taskfile.yml`](Taskfile.yml)) supporting both native Go and Docker `golang:1.26`:

```bash
task verify:fast          # go vet + fail-fast short tests
task verify:scope -- TestExecAutoDetach
task verify:full          # Linux + Windows go vet, -race tests, Windows build check
task verify:smoke         # Build temp binary and verify CLI contract
task release:windows      # Build versioned Windows release binary + SHA-256 under dist/
```

See [`docs/architecture.md`](docs/architecture.md) for module boundaries, TUI focus chain, and security invariants.

---

## Security & Disclaimer

- **Never commit or share** `cookies.txt`, `muse-token.txt`, `muse-config.json`, `browser-profile/`, or `*.log`. All are excluded in [`.gitignore`](.gitignore).
- This project is an independent, beta-stage Go client/bridge for personal workflows. Protocol definitions are isolated in [`internal/protocol/endpoints.go`](internal/protocol/endpoints.go) (with ACL boundary tests in `internal/protocol/acl_guard_test.go`) and may require updates as upstream services evolve.

---

## Star History

<a href="https://www.star-history.com/#Hsiang0717/muse-bridge-cli&Date">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=Hsiang0717/muse-bridge-cli&type=Date&theme=dark" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=Hsiang0717/muse-bridge-cli&type=Date" />
   <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=Hsiang0717/muse-bridge-cli&type=Date" />
 </picture>
</a>
