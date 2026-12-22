#!/bin/sh
# Release build script for muse (Linux/macOS & Docker golang container).
# Usage: scripts/release.sh [version] [goos] [goarch] [include_hash:0|1]
# Outputs binary + .sha256 checksum under dist/.
set -eu

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo_root"

base_ver="${1:-}"
if [ -z "$base_ver" ]; then
  if [ -f VERSION ]; then
    base_ver="$(tr -d '[:space:]' < VERSION)"
  else
    base_ver="v0.1.0-beta.1"
  fi
fi

target_os="${2:-windows}"
target_arch="${3:-amd64}"
include_hash="${4:-1}"

stamp="$base_ver"
if [ "$include_hash" = "1" ]; then
  # Pass git_hash via env when running inside Docker without .git access or trust.
  short_hash="${MUSE_GIT_HASH:-}"
  if [ -z "$short_hash" ] && command -v git >/dev/null 2>&1; then
    short_hash="$(git rev-parse --short HEAD 2>/dev/null || true)"
  fi
  if [ -n "$short_hash" ]; then
    stamp="${base_ver}+${short_hash}"
  fi
fi

mkdir -p dist
ext=""
if [ "$target_os" = "windows" ]; then
  ext=".exe"
fi

# Strip '+' from filenames for safer Windows/URL handling; keep full SemVer in binary.
safe_ver="$(printf '%s' "$stamp" | tr '+' '-')"
out_name="muse-${safe_ver}-${target_os}-${target_arch}${ext}"
out_path="dist/${out_name}"

echo "building ${out_path} (buildVersion=${stamp})"
CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" \
  go build -buildvcs=false -trimpath \
  -ldflags "-s -w -X main.buildVersion=${stamp}" \
  -o "$out_path" ./cmd/muse

if command -v sha256sum >/dev/null 2>&1; then
  (cd dist && sha256sum "$out_name" > "${out_name}.sha256")
  echo "checksum: dist/${out_name}.sha256"
elif command -v shasum >/dev/null 2>&1; then
  (cd dist && shasum -a 256 "$out_name" > "${out_name}.sha256")
  echo "checksum: dist/${out_name}.sha256"
fi

if [ -f docs/playbook.md ] || [ -f docs/playbook-agent.md ]; then
  mkdir -p dist/docs
  [ -f docs/playbook.md ] && cp docs/playbook.md dist/docs/playbook.md
  [ -f docs/playbook-agent.md ] && cp docs/playbook-agent.md dist/docs/playbook-agent.md
  echo "docs: dist/docs/ (playbook.md, playbook-agent.md)"
fi

echo "release ok: ${out_path}"
