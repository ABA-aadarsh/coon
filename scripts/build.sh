#!/usr/bin/env bash
# Build all CLI release targets into cli/dist/.
# Usage: bash scripts/build.sh [version]   (default: dev)
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR/../cli"

VERSION="${1:-dev}"
MAX_BYTES=5242880 # 5 MB size gate (16-release.md)
LDFLAGS="-s -w -X github.com/coon/cli/internal/version.Version=${VERSION}"

mkdir -p dist

build_target() {
  local name="$1"
  local goos="$2"
  local goarch="$3"
  local bytes
  GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags "$LDFLAGS" -o "dist/$name" ./cmd/coon
  bytes="$(wc -c <"dist/$name" | tr -d '[:space:]')"
  if [ "$bytes" -gt "$MAX_BYTES" ]; then
    echo "build: FAIL — dist/$name is ${bytes} bytes (limit ${MAX_BYTES})" >&2
    exit 1
  fi
  echo "$name ${bytes} bytes"
}

TARGETS=(
  "coon-windows-amd64.exe windows amd64"
  "coon-darwin-arm64 darwin arm64"
  "coon-darwin-amd64 darwin amd64"
  "coon-linux-amd64 linux amd64"
  "coon-linux-arm64 linux arm64"
)

for target in "${TARGETS[@]}"; do
  # shellcheck disable=SC2086
  build_target $target
done

echo "build: sha256"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum dist/coon-*
else
  shasum -a 256 dist/coon-*
fi
