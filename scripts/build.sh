#!/usr/bin/env bash
# Build all CLI release targets into cli/dist/.
# Usage: bash scripts/build.sh [version]   (default: dev)
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR/../cli"

VERSION="${1:-dev}"
# Owner decision 2026-11-29: gate raised 5 MB -> 10 MiB (10,485,760 bytes); see plans/07.
SIZE_GATE=10485760
COMMIT="${GIT_COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo "")}"
BUILD_DATE="${BUILD_DATE:-$(date -u +%Y-%m-%d)}"
LDFLAGS="-s -w -X github.com/coon/cli/internal/version.Version=${VERSION} -X github.com/coon/cli/internal/version.Commit=${COMMIT} -X github.com/coon/cli/internal/version.BuildDate=${BUILD_DATE}"

# owner decision 2026-11-29: pin release toolchain to go1.24 (size gate 10 MiB; see plans/07). GOTOOLCHAIN auto-downloads go1.24.0 on first run.
export GOTOOLCHAIN="go1.24.0"

mkdir -p dist

build_target() {
  local name="$1"
  local goos="$2"
  local goarch="$3"
  local bytes
  GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags "$LDFLAGS" -o "dist/$name" ./cmd/coon
  bytes="$(wc -c <"dist/$name" | tr -d '[:space:]')"
  if [ "$bytes" -gt "$SIZE_GATE" ]; then
    echo "build: FAIL — dist/$name is ${bytes} bytes (limit ${SIZE_GATE})" >&2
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
CHECKSUM_FILES=(coon-windows-amd64.exe coon-darwin-arm64 coon-darwin-amd64 coon-linux-amd64 coon-linux-arm64)
if command -v sha256sum >/dev/null 2>&1; then
  (cd dist && sha256sum "${CHECKSUM_FILES[@]}" > checksums.txt)
else
  (cd dist && shasum -a 256 "${CHECKSUM_FILES[@]}" > checksums.txt)
fi
cat dist/checksums.txt
