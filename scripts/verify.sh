#!/bin/sh
# Single-source verification script for muse (Linux/macOS & Docker golang container).
# Modes: fast | scope <TestRegex> | full | smoke
set -eu

mode="${1:-fast}"
target="${2:-}"

case "$mode" in
  fast)
    go vet ./...
    go test -failfast -short ./...
    ;;
  scope)
    if [ -z "$target" ]; then
      echo "verify:scope requires a test regex (e.g. task verify:scope -- TestParseDelta)" >&2
      exit 2
    fi
    go vet ./...
    go test -failfast -count=1 -run "$target" ./...
    ;;
  full)
    go vet ./...
    GOOS=windows GOARCH=amd64 go vet ./...
    if [ "${MUSE_SKIP_RACE:-0}" = "1" ]; then
      go test -count=1 ./...
    else
      GOMAXPROCS="${MUSE_GOMAXPROCS:-2}" go test -race -count=1 ./...
    fi
    tmp="$(mktemp /tmp/muse-build-check.XXXXXX.exe)"
    trap 'rm -f "$tmp"' EXIT
    GOOS=windows GOARCH=amd64 go build -buildvcs=false -ldflags "-X main.buildVersion=verify-check" -o "$tmp" ./cmd/muse
    echo "full ok (linux+windows vet, race tests, windows build)"
    ;;
  smoke)
    tmp="$(mktemp /tmp/muse-smoke.XXXXXX)"
    trap 'rm -f "$tmp"' EXIT
    go build -buildvcs=false -ldflags "-X main.buildVersion=smoke-test" -o "$tmp" ./cmd/muse
    ver="$("$tmp" version)"
    if [ "$ver" != "muse smoke-test" ]; then
      echo "unexpected version output: $ver" >&2
      exit 1
    fi
    "$tmp" --help >/dev/null
    "$tmp" skills list >/dev/null
    echo "smoke ok: $ver"
    ;;
  *)
    echo "usage: scripts/verify.sh <fast|scope|full|smoke> [target]" >&2
    exit 2
    ;;
esac
