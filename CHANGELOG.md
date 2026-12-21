# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
