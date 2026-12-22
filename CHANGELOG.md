# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.2.0-beta.1] - 2026-12-22

### Added
- **Approval Gate (Phase 1 & 2) & Separated Admin IPC**: Policy engine (`internal/mcp/approval_*.go`), peercred/ACL-separated admin transport (`internal/mcp/admin_transport*.go`), `muse approvals` CLI, CAS policy save with `hash_mismatch` hardening, local approval modal (`F3`) with multi-pending switching, `/approvals` policy editor, `[MUSE-APPROVAL-EVENT]` notifications, and auto-execution of approved `job_start`, `job_run`, and `exec` calls.
- **Bubble Tea v2 & Editable Multi-line Composer**: Migrated TUI to `charm.land/bubbletea/v2` with native `Shift+Enter`, IME cursor support, editable multi-line composer buffer (`internal/tui/tui_composer.go`), paste chips (`Ctrl+O` expand), and paste-burst / bracketed-paste protection.
- **Closed Jobs & Split-Pane `/jobs` Manager**: Added closed jobs mode (`internal/mcp/closed_jobs.go`), job kill API, Closed Jobs editor tab, and split-pane `/jobs` manager (`internal/tui/tui_jobs_manager.go`).
- **Graceful Shutdown**: Added `muse shutdown` / `muse stop` CLI commands and TUI `/shutdown` command (`internal/mcp/shutdown.go`).
- **Bundled Playbooks**: Embedded user and agent playbooks (`docs/playbook.md`, `docs/playbook-agent.md`, `docs/embed.go`) exposed via `muse playbook`, TUI `/playbook`, and release packaging scripts.
- **Config & Filesystem Hardening**: Added path canonicalization, junction safety, atomic file writes, and cross-platform ACL helpers in `internal/config/`.
- **Unified TUI Keymap & Submenus**: Unified key bindings across composer, approvals, panels, and `/jobs`, and completed `/approvals`, `/diff`, and `/jobs` submenus with editor paging keys.

### Fixed
- Rendered `[MUSE-APPROVAL-EVENT]` messages as System Event turns instead of blank `You` turns.
- Fixed `/jobs` split-pane alignment, sidebar width, and `Esc`/pane navigation.
- Fixed `/approvals` modal/panel transitions and added the `status` subcommand.
- Fixed multi-line paste bursts via Enter debounce and bracketed paste handling.
- Resolved P0 security and job management issues in `internal/mcp/`.

## [0.1.0-beta.1] - 2026-12-21

### Architecture
- Refactored the codebase from a single `package main` root into a strict 6-layer, zero-cycle DAG:
  `internal/i18n -> internal/config -> internal/protocol -> internal/session -> internal/mcp | internal/terminal | internal/tui -> cmd/muse`.
- Isolated all reverse-engineered upstream web/gateway endpoints, wire markers, and event/history decoders inside `internal/protocol/` as an Anti-Corruption Layer (ACL), enforced by `internal/protocol/acl_guard_test.go` and golden fixtures in `internal/protocol/testdata/`.
- Replaced hidden cross-package `init()` callback wiring with explicit composition-root setup in `cmd/muse/main.go` (`mcp.WireConfigHooks()`, `tui.WireSessionHooks()`, `config.BuildVersion`).

### Added
- SemVer `VERSION` file (`v0.1.0-beta.1`), cross-platform release scripts (`scripts/release.sh`, `scripts/release.ps1`) with SHA-256 checksums, and `Taskfile.yml` `release:windows` task targeting `./cmd/muse` (supports `-buildvcs=false` for Docker `golang:1.26` builds).
- Full `zh-TW` / `en` internationalization coverage enforced by `internal/tui/tui_i18n_guard_test.go`.
- Breakaway daemon spawn, update restart helper, and Windows autostart support.

### Fixed
- Prevented parent-child process chaining on `/restart` (flat single-layer Windows supervisor loop with `MUSE_RESTART_CHILD=1` and exit code `75`, Unix `syscall.Exec`, and closing `GatewaySender` before re-exec).
- Narrowed `cfgMu` lock scope in `internal/config.SetProject` so `OnProjectChanged` runs after releasing the mutex, preventing re-entrant deadlocks and stalls during HTTP root sync.
- Mapped numeric `client_app_id` (Android app) and `hatch-web` metadata cleanly to semantic Web/App source badges and added System Event turn role for `[MUSE-JOB-EVENT]`.
- Cleaned up remaining fullwidth punctuation i18n leftovers and diff summary formatting.
