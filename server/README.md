# coon server

The self-hosted half of coon: a Cloudflare Worker that stores project env values and
serves them to the CLI.

- JSON API under `/api/v1` (Hono), D1 (SQLite) via Drizzle, encrypted at rest (AES-GCM).
- Google OAuth only; the admin pre-allots slots, nobody self-signs-up.
- Writes are CAS on a document revision — no silent overwrites.
- Owner-only web UI at `/admin` (server-rendered, no JS).
- One daily cron (`0 3 * * *`, 03:00 UTC): audit retention, expired sessions, expired
  OAuth challenges, stale rate-limit buckets.

Local development lives in `../DEVELOPMENT.md`. This file is the operator guide.

## Prerequisites

- Cloudflare account; a `workers.dev` subdomain is enough, a custom domain is optional.
- Node ≥ 20 + npm (wrangler comes from `server/devDependencies`; no global installs).
- Google Cloud project (OAuth client + consent screen).
- A base64 tool for the master key (`openssl`, or any equivalent).

## First deploy (once per server)

Work from `server/`:

```bash
npm ci
npx wrangler login          # once per machine
```

1. **Create the database**

   ```bash
   npx wrangler d1 create coon
   ```

   Copy the printed `database_id` into `wrangler.toml` — **both** D1 bindings:
   the top-level `[[d1_databases]]` and `[[env.production.d1_databases]]`. They
   point at the same database; the committed value is the placeholder
   `replace-with-real-id`.

2. **Register the Google OAuth client**

   In Google Cloud Console → APIs & Services → Credentials → Create credentials →
   OAuth client ID → **Web application**. Authorized redirect URIs — **both**:
   - `http://127.0.0.1:51789/callback` — CLI loopback login. Google requires the port;
     51789 is fixed so one entry covers every CLI on every machine.
   - `https://<your-worker-host>/api/v1/oauth/web/callback` — owner `/admin` login.

   OAuth consent screen: **Internal** if the team is on Google Workspace; otherwise
   **External / Testing** with the team's gmails added as test users (100 test-user
   limit — comfortably above the 50-user scale coon targets). No verification needed.

3. **Set the four secrets**

   ```bash
   openssl rand -base64 32                          # generate; store it offline
   npx wrangler secret put COON_OWNER_EMAIL --env production
   npx wrangler secret put COON_MASTER_KEY --env production   # paste the 44-char value
   npx wrangler secret put COON_GOOGLE_CLIENT_ID --env production
   npx wrangler secret put COON_GOOGLE_CLIENT_SECRET --env production
   ```

   Each `secret put` prompts for the value; paste it and it is stored encrypted on
   Cloudflare's side. The master key must decode to **exactly 32 bytes**; anything
   else fails at boot. Generate it once and store it — see [Secrets](#secrets).

   `wrangler.toml` defines `[env.production]`, so `--env production` targets the
   same `coon` worker with production vars (see `plans/16-release.md`).

4. **Apply migrations**

   ```bash
   npx wrangler d1 migrations apply coon --remote
   ```

5. **Deploy**

   ```bash
   npx wrangler deploy --env production
   ```

   The `[env.production]` block sets `ENVIRONMENT = "production"` and
   `COON_SERVER_NAME = "coon"` and redeclares the D1 binding and the daily cron;
   the top-level `[vars]` stay `ENVIRONMENT = "development"` for local dev.

   **`production` matters.** While `ENVIRONMENT` says `development`, the test-only
   e2e bypass token path is live; `production` rejects it outright.

6. **First request = first boot**

   `curl https://<host>/health` → `{"ok":true}`, then open
   `https://<host>/admin/login` and log in with `COON_OWNER_EMAIL`. The first request
   validates the env, writes the `server_meta` row and creates the owner account.
   From then on the owner email and the recorded server name are fixed (see
   [Operating](#operating)).

A worker with a missing or malformed secret refuses to serve: every request answers
`500 {"error":{"code":"SERVER_ERROR",...}}` and the log carries `boot_failed` with the
failing field, never the value.

## Subsequent deploys

```bash
npx wrangler d1 migrations apply coon --remote          # only when migrations were added
npx wrangler deploy --env production
```

- Migrations run **before** the deploy, never after.
- Secrets do not need re-uploading unless they changed.
- Release checklist: `scripts/check.sh` green, `docs/QA.md` passed against the real
  deploy (including a real second-account Google login),
  `npx wrangler secret list --env production` shows all four, cron observed running
  once in prod, then the git tag + GitHub Release.

## Rollback

```bash
npx wrangler rollback        # previous deployed version of the code
```

**Migrations are forward-only.** A rollback restores code only — the schema stays at
the current migration. Roll back only to a version that is compatible with the
current schema; otherwise roll forward with a new migration. Never edit or delete a
committed migration file.

## Operating

- **Fixed at first boot.** `server_meta` gets its `server_name` and the owner account
  is created on the first request. Editing `COON_SERVER_NAME` afterwards has no
  effect — the API and the UI read the recorded row — and editing
  `COON_OWNER_EMAIL` does not transfer ownership. Set both correctly before the
  first request — an owner change means a fresh database and a redeploy.
- **`/admin` UI (owner only).** `GET /admin/login` starts the Google web flow
  (`/api/v1/oauth/web/callback`), cookies from then on. Pages: dashboard, slots,
  admins, projects (apps + environments), scopes, audit. Admins and users get the
  same 403 page; the UI never renders env values.
- **Cron.** `0 3 * * *` (03:00 UTC): deletes audit rows older than 90 days, expired
  sessions, expired OAuth challenges and stale rate-limit buckets. Logs
  `cron_cleanup` with counts only.
- **Audit log.** Append-only: one row per env read/write and per admin action.
  Carries actor, action, project/app/env ids, revision, timestamp — never values,
  tokens or the master key. Retained 90 days, then pruned by the cron.
- **Health / config.** `GET /health` is unauthenticated liveness.
  `GET /api/v1/config` returns `serverName`, `apiVersion` (`v1`) and the public
  `googleClientId` — never a secret.

## Secrets

| Name                        | Format                                                 | Purpose                                                     |
| --------------------------- | ------------------------------------------------------ | ----------------------------------------------------------- |
| `COON_OWNER_EMAIL`          | gmail address                                          | bootstraps the immutable owner account                      |
| `COON_MASTER_KEY`           | base64 of exactly 32 bytes (`openssl rand -base64 32`) | AES-256-GCM key for every env document                      |
| `COON_GOOGLE_CLIENT_ID`     | string                                                 | OAuth client id (also served publicly via `/api/v1/config`) |
| `COON_GOOGLE_CLIENT_SECRET` | string                                                 | OAuth client secret (server-side only)                      |

> **Losing `COON_MASTER_KEY` means every stored env value is unrecoverable.** Values
> are encrypted at rest with that key and nothing keeps a copy. Generate it once,
> store it offline in a password manager, and treat it as the single most important
> artifact of this deployment. v1 has **no recovery path and no key rotation**.

- Never put secrets in `wrangler.toml`, in repo files, or in GitHub secrets for
  deployment — deploys run from the owner's machine.
- The Google client secret is rotatable: create a new secret in the console,
  `wrangler secret put COON_GOOGLE_CLIENT_SECRET`, done. Existing sessions survive
  (id_token verification uses Google's JWKS, not the secret).
- Rotating `COON_MASTER_KEY` is **not supported in v1** (the `key_id` column exists
  to make it possible later).

## Known limitations

- Owner immutable; owner email change = fresh DB redeploy.
- CI/machine tokens not available (v1).
- One environment per directory via `.coon.<app>`; multi-env same-dir needs `--out`
  one-offs.
- Fixed OAuth loopback port 51789 (or `--port` + matching Google URI).
- No secret rotation UI (manual re-encrypt script is a v2 item; documented as
  follow-up in `plans/17-open-questions.md`).

## Versioning

Server and CLI share one semantic version per release. The API contract has its own
`apiVersion` (`v1`, part of every `/api/v1` path) and is independent of the semver; a
breaking endpoint change means `/api/v2` mounted alongside, never a silent break. The
CLI refuses a server whose `apiVersion` differs from its own.
