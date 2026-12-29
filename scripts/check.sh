#!/usr/bin/env bash
# The whole local gate — same commands as .github/workflows/ci.yml.
# CI is the authority; this exists so developers catch the same failures pre-push.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"
cd "$REPO_ROOT"

# wrangler's --dry-run writes a bundle; never leave it behind (gitignored anyway).
cleanup() { rm -rf "$REPO_ROOT/server/dist-ci"; }
trap cleanup EXIT

echo "check: server — lint, typecheck, test (coverage gate), bundle dry-run"
(cd server && npm run lint && npm run typecheck && npm test && npx wrangler deploy --dry-run --outdir dist-ci)
cleanup

echo "check: zero test skips (server)"
if server_skips="$(grep -rnE '(describe|it|test)\.(skip|todo)\(' server/test)"; then
  echo "$server_skips"
  echo "check: FAIL — skipped/todo tests in server/test" >&2
  exit 1
fi

echo "check: cli — gofmt, vet, test"
(cd cli && test -z "$(gofmt -l .)" && go vet ./... && go test ./...)

echo "check: zero test skips (cli)"
# Files carrying //go:build integration never compile under `go test ./...`;
# they skip-guard on COON_E2E_URL and run only via scripts/e2e.sh — excluded.
cli_skips=""
while IFS= read -r f; do
  if hits="$(grep -nE 't\.Skip\(' "$f")"; then
    cli_skips="${cli_skips}${f}:${hits}"$'\n'
  fi
done < <(grep -rL '//go:build integration' cli --include='*.go' || true)
if [ -n "$cli_skips" ]; then
  printf '%s' "$cli_skips"
  echo "check: FAIL — t.Skip in cli" >&2
  exit 1
fi

echo "check: site - static checks and local /coon/ path serve"
node "$SCRIPT_DIR/site-check.mjs"

echo "check: build - 5 targets + size gate"
bash "$SCRIPT_DIR/build.sh"

echo "check: OK"
