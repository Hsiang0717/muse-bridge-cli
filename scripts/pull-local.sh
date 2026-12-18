#!/usr/bin/env bash
# Cloud side of the bundle sync (see docs/async-collaboration.md).
# Usage:
#   scripts/pull-local.sh <sync-out.bundle.b64>   # import local commits
#   scripts/pull-local.sh --export [file]         # export cloud commits
# The .b64 file travels over the text-only Tailscale file MCP channel:
# cloud writes it with muse.write, local imports with scripts/sync.ps1;
# local exports, cloud reads it back (in chunks if large) and runs this.
set -euo pipefail
cd "$(dirname "$0")/.."

assert_clean() {
  if [ -n "$(git status --porcelain)" ]; then
    echo "Working tree is dirty. Commit first, then sync:" >&2
    git status --short >&2
    exit 1
  fi
}

if [ "${1:-}" = "--export" ]; then
  assert_clean
  out="${2:-sync-in.bundle.b64}"
  bundle="${out%.b64}"
  git bundle create "$bundle" --all
  base64 -w 76 "$bundle" > "$out"
  rm -f "$bundle"
  echo "Exported $(git rev-parse --short HEAD) -> $out ($(stat -c%s "$out") bytes)"
  exit 0
fi

file="${1:?usage: pull-local.sh <sync-out.bundle.b64> | --export [file]}"
assert_clean
bundle="$(mktemp --suffix=.bundle)"
trap 'rm -f "$bundle"' EXIT
base64 -d "$file" > "$bundle"
git bundle verify "$bundle"
git fetch "$bundle" "+refs/heads/*:refs/remotes/local/*"
# Fast-forward when possible, otherwise a real merge commit.
# The merge commit must then be exported back so both HEADs match.
git merge --no-edit refs/remotes/local/main
echo "HEAD: $(git rev-parse HEAD)"
