#!/usr/bin/env bash
# scripts/e2e.sh — full CLI <-> server e2e (plans/13-cli-testing.md).
#
# Boots a local wrangler dev server on a throwaway D1, seeds the owner session
# and the slot/session rows the bypass token needs, creates the project/apps/
# environments/scopes through the admin API, then runs the guarded Go
# integration tests against it. Always kills the server and restores the dev's
# own .dev.vars, on success and on failure.
#
# Test-only by design: the fixed COON_E2E_ALLOW_TOKEN is rejected outright when
# ENVIRONMENT=production (server/src/middleware/auth.ts).
set -u -o pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

PORT="${COON_E2E_PORT:-8787}"
BASE="http://127.0.0.1:${PORT}"
PERSIST=".wrangler/e2e-state"
LOG=".wrangler/e2e-dev.log"

# Fixed tokens seeded below. The owner token is the bypass token; the user
# tokens only ever authenticate through the normal hash lookup.
OWNER_TOKEN="e2e-owner-token-0000000000000000000000"
USER_TOKEN="e2e-user-token-00000000000000000000001"
WRITEONLY_TOKEN="e2e-writeonly-token-000000000000000"
NOSCOPE_TOKEN="e2e-noscope-token-0000000000000000"

USER_ID="11111111-1111-4111-8111-111111111111"
WRITEONLY_ID="22222222-2222-4222-8222-222222222222"
NOSCOPE_ID="33333333-3333-4333-8333-333333333333"

PROJECT_NAME="e2e-proj"

DEV_PID=""
DEV_VARS_BACKUP=""

log() { printf '%s\n' "$*"; }

# json_field <path> — reads JSON on stdin and prints one dotted path (ids only).
json_field() {
  node -e '
    let d = "";
    process.stdin.on("data", (c) => (d += c)).on("end", () => {
      try {
        let v = JSON.parse(d);
        for (const k of process.argv[1].split(".")) v = v[k];
        if (v === undefined || v === null) { console.error(d); process.exit(1); }
        console.log(v);
      } catch (err) { console.error(d); process.exit(1); }
    });
  ' "$1"
}

# sha256hex <token> — the server stores SHA-256 hex digests as session keys.
sha256hex() {
  node -e 'console.log(require("crypto").createHash("sha256").update(process.argv[1]).digest("hex"))' "$1"
}

api() {
  curl -sS -H "Authorization: Bearer ${OWNER_TOKEN}" -H "Content-Type: application/json" "$@"
}

stop_server() {
  if [ -n "$DEV_PID" ]; then
    kill "$DEV_PID" >/dev/null 2>&1 || true
    wait "$DEV_PID" >/dev/null 2>&1 || true
  fi
  # The wrangler wrapper can leave its node child listening; free the port.
  case "$(uname -s)" in
    MINGW*|MSYS*|CYGWIN*)
      netstat -ano 2>/dev/null \
        | grep -E "LISTENING" \
        | grep -E "[:.]${PORT}[[:space:]]" \
        | awk '{print $NF}' \
        | sort -u \
        | while read -r pid; do
            [ -n "$pid" ] && taskkill //F //PID "$pid" >/dev/null 2>&1
          done
      ;;
    *)
      if command -v lsof >/dev/null 2>&1; then
        lsof -ti "tcp:${PORT}" 2>/dev/null | while read -r pid; do kill "$pid" 2>/dev/null; done
      fi
      ;;
  esac
}

restore_dev_vars() {
  local dev_vars="$ROOT/server/.dev.vars"
  if [ -n "$DEV_VARS_BACKUP" ]; then
    mv -f "$DEV_VARS_BACKUP" "$dev_vars"
  else
    rm -f "$dev_vars"
  fi
}

cleanup() {
  stop_server
  restore_dev_vars
}
trap cleanup EXIT INT TERM

wait_health() {
  local deadline=$((SECONDS + 60))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if curl -sf "${BASE}/health" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

ensure_go() {
  if ! command -v go >/dev/null 2>&1; then
    if [ -x "/c/Program Files/Go/bin/go.exe" ]; then
      export PATH="/c/Program Files/Go/bin:${PATH}"
    elif [ -x "/usr/local/go/bin/go" ]; then
      export PATH="/usr/local/go/bin:${PATH}"
    fi
  fi
  command -v go >/dev/null 2>&1 || { log "e2e: go not found on PATH"; exit 1; }
}

cd "$ROOT/server" || exit 1

log "e2e: preparing local server (port ${PORT})"

if [ ! -d node_modules ]; then
  log "e2e: installing server dependencies"
  npm install || exit 1
fi

# Deterministic test secrets. An existing .dev.vars (a developer's real one) is
# moved aside and restored by the EXIT trap.
if [ -f .dev.vars ]; then
  DEV_VARS_BACKUP="$ROOT/server/.dev.vars.e2e-backup"
  mv -f .dev.vars "$DEV_VARS_BACKUP" || exit 1
fi
cat > .dev.vars <<EOF
COON_SERVER_NAME=coon-e2e
COON_OWNER_EMAIL=owner@test.dev
COON_MASTER_KEY=MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=
COON_GITHUB_CLIENT_ID=test-client-id
COON_GITHUB_CLIENT_SECRET=test-secret
COON_E2E_ALLOW_TOKEN=${OWNER_TOKEN}
EOF

WRANGLER="./node_modules/.bin/wrangler"

rm -rf "$PERSIST"
mkdir -p .wrangler

log "e2e: applying migrations"
"$WRANGLER" d1 migrations apply coon --local --persist-to "$PERSIST" >"$LOG.migrate" 2>&1 || {
  log "e2e: migrations failed; tail of $LOG.migrate:"
  tail -n 40 "$LOG.migrate"
  exit 1
}

log "e2e: starting wrangler dev"
rm -f "$LOG"
"$WRANGLER" dev --local --port "$PORT" --persist-to "$PERSIST" >"$LOG" 2>&1 &
DEV_PID=$!

if ! wait_health; then
  log "e2e: server did not answer /health within 60s; tail of $LOG:"
  tail -n 60 "$LOG"
  exit 1
fi

NOW=$(node -e 'console.log(Date.now())')
EXPIRES=$(node -e 'console.log(Date.now() + 86400000)')

SEED_SQL="
INSERT INTO users (id,email,github_login,github_id,name,role,created_at,updated_at) VALUES
  ('${USER_ID}','e2e-user@test.dev',NULL,NULL,NULL,'user',${NOW},${NOW}),
  ('${WRITEONLY_ID}','e2e-writeonly@test.dev',NULL,NULL,NULL,'user',${NOW},${NOW}),
  ('${NOSCOPE_ID}','e2e-noscope@test.dev',NULL,NULL,NULL,'user',${NOW},${NOW});
INSERT INTO sessions (token_hash,user_id,created_at,expires_at)
  SELECT '$(sha256hex "$OWNER_TOKEN")', id, ${NOW}, ${EXPIRES} FROM users WHERE email='owner@test.dev';
INSERT INTO sessions (token_hash,user_id,created_at,expires_at) VALUES
  ('$(sha256hex "$USER_TOKEN")','${USER_ID}',${NOW},${EXPIRES}),
  ('$(sha256hex "$WRITEONLY_TOKEN")','${WRITEONLY_ID}',${NOW},${EXPIRES}),
  ('$(sha256hex "$NOSCOPE_TOKEN")','${NOSCOPE_ID}',${NOW},${EXPIRES});
"

log "e2e: seeding slots and sessions"
"$WRANGLER" d1 execute coon --local --persist-to "$PERSIST" --command "$SEED_SQL" >"$LOG.seed" 2>&1 || {
  log "e2e: seeding failed; tail of $LOG.seed:"
  tail -n 40 "$LOG.seed"
  exit 1
}

if ! curl -sf -H "Authorization: Bearer ${OWNER_TOKEN}" "${BASE}/api/v1/me" >/dev/null; then
  log "e2e: the seeded owner session does not authenticate; tail of $LOG:"
  tail -n 40 "$LOG"
  exit 1
fi

log "e2e: seeding project, apps, environments and scopes through the admin API"
PROJECT_ID=$(api -X POST -d "{\"name\":\"${PROJECT_NAME}\"}" "${BASE}/api/v1/admin/projects" | json_field id) || {
  log "e2e: project creation failed"
  exit 1
}
api -X POST -d '{"name":"api"}' "${BASE}/api/v1/admin/projects/${PROJECT_ID}/apps" >/dev/null || exit 1
api -X POST -d '{"name":"web"}' "${BASE}/api/v1/admin/projects/${PROJECT_ID}/apps" >/dev/null || exit 1
api -X POST -d '{"name":"dev","fileType":".dev.vars"}' \
  "${BASE}/api/v1/admin/projects/${PROJECT_ID}/environments" >/dev/null || exit 1
api -X POST -d '{"name":"prod","fileType":".env"}' \
  "${BASE}/api/v1/admin/projects/${PROJECT_ID}/environments" >/dev/null || exit 1

scope_set() {
  api -X PUT -d "{\"userId\":\"$1\",\"projectId\":\"${PROJECT_ID}\",\"canRead\":$2,\"canWrite\":$3,\"appIds\":[]}" \
    "${BASE}/api/v1/admin/scopes" >/dev/null
}

# e2e-user: full project access (sync/push/conflict scenarios).
scope_set "$USER_ID" true true || exit 1
# write-only users: a visible project whose env read is forbidden (403 / exit 3
# on sync, --force hint on push). A user with literally no scope has no visible
# project at all, which the CLI reports as NOT_FOUND/exit 1 (plans/10 step 3).
scope_set "$WRITEONLY_ID" false true || exit 1
scope_set "$NOSCOPE_ID" false true || exit 1

log "e2e: running integration tests"
ensure_go
cd "$ROOT/cli" || exit 1

COON_E2E_URL="$BASE" \
COON_E2E_TOKEN="$OWNER_TOKEN" \
COON_E2E_USER_TOKEN="$USER_TOKEN" \
COON_E2E_WRITEONLY_TOKEN="$WRITEONLY_TOKEN" \
COON_E2E_NOSCOPE_TOKEN="$NOSCOPE_TOKEN" \
COON_E2E_PROJECT="$PROJECT_NAME" \
  go test -tags=integration -count=1 ./internal/e2e
STATUS=$?

if [ "$STATUS" -eq 0 ]; then
  log "e2e: PASS"
else
  log "e2e: FAIL (exit ${STATUS}); tail of ${LOG}:"
  tail -n 60 "$ROOT/server/$LOG" 2>/dev/null
fi
exit "$STATUS"
