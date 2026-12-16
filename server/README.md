# coon server

The self-hosted half of coon: a Cloudflare Worker that stores project env values and
serves them to the CLI.

- JSON API under `/api/v1` (Hono), D1 (SQLite) via Drizzle, encrypted at rest (AES-GCM).
- GitHub OAuth only; the admin pre-allots slots, nobody self-signs-up.
- Writes are CAS on a document revision — no silent overwrites.
- Owner-only web UI at `/admin` (server-rendered, no JS).
- One daily cron (`0 3 * * *`, 03:00 UTC): audit retention, expired sessions, expired
  OAuth challenges, stale rate-limit buckets.

Local development lives in `../DEVELOPMENT.md`. This file is the operator guide.

## Prerequisites

- Cloudflare account; a `workers.dev` subdomain is enough, a custom domain is optional.
- Node ≥ 20 + npm (wrangler comes from `server/devDependencies`; no global installs).
- A GitHub account (the OAuth App is created under it).
- A base64 tool for the master key (`openssl`, or any equivalent).

## First deploy (once per server)

Work from `server/`:

```bash
npm ci
npx wrangler login          # once per machine
```

1. **Create the database and a machine-local config**

   ```bash
   npx wrangler d1 create coon
   cp wrangler.toml wrangler.local.toml     # Windows: copy wrangler.toml wrangler.local.toml
   ```

   Copy the printed `database_id` into **both** D1 bindings of
   `wrangler.local.toml`: the top-level `[[d1_databases]]` and
   `[[env.production.d1_databases]]`. They point at the same database.

   `wrangler.local.toml` is gitignored on purpose: a D1 id is account-specific,
   so the committed `wrangler.toml` keeps the `replace-with-real-id` placeholder
   and every operator fills their own local copy. Local dev, tests and e2e keep
   using `wrangler.toml` — `--local` ignores the id. Remote commands (deploy,
   remote migrations, remote secrets) take `-c wrangler.local.toml`.

   Keep the binding name **`DB`** in both files. The worker reads `c.env.DB`;
   any other name makes every request fail.

2. **Register the GitHub OAuth app**

   GitHub → Settings → Developer settings → OAuth Apps → **New OAuth App**.
   Homepage URL: your worker host. Authorization callback URLs — **both**:
   - `http://127.0.0.1/callback` — CLI loopback login. GitHub ignores the port of a
     registered loopback URI, so the CLI can bind any free port.
   - `https://<your-worker-host>/api/v1/oauth/web/callback` — owner `/admin` login.

   Turn **wildcard matching off** on both: a single-URI OAuth app has it enabled by
   default, which would accept any path or subdomain below the registered URL.
   There is no consent screen, app review or publishing step; any GitHub account can
   log in as soon as it has a slot.

3. **Set the four secrets**

   ```bash
   openssl rand -base64 32                          # generate; store it offline
   npx wrangler secret put COON_OWNER_EMAIL --env production -c wrangler.local.toml
   npx wrangler secret put COON_MASTER_KEY --env production -c wrangler.local.toml   # paste the 44-char value
   npx wrangler secret put COON_GITHUB_CLIENT_ID --env production -c wrangler.local.toml
   npx wrangler secret put COON_GITHUB_CLIENT_SECRET --env production -c wrangler.local.toml
   ```

   Each `secret put` prompts for the value; paste it and it is stored encrypted on
   Cloudflare's side. The master key must decode to **exactly 32 bytes**; anything
   else fails at boot. Generate it once and store it — see [Secrets](#secrets).

   `wrangler.toml` defines `[env.production]`, so `--env production` targets the
   same `coon` worker with production vars (see `plans/16-release.md`).

4. **Apply migrations**

   ```bash
   npx wrangler d1 migrations apply coon --remote -c wrangler.local.toml
   ```

5. **Deploy**

   ```bash
   npx wrangler deploy --env production -c wrangler.local.toml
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
npx wrangler d1 migrations apply coon --remote -c wrangler.local.toml   # only when migrations were added
npx wrangler deploy --env production -c wrangler.local.toml
```

- Migrations run **before** the deploy, never after.
- Secrets do not need re-uploading unless they changed.
- Release checklist: `scripts/check.sh` green, `docs/QA.md` passed against the real
  deploy (including a real second-account GitHub login),
  `npx wrangler secret list --env production -c wrangler.local.toml` shows all four, cron observed running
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
- **`/admin` UI (owner only).** `GET /admin/login` starts the GitHub web flow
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
  `githubClientId` — never a secret.

## Secrets

| Name                        | Format                                                 | Purpose                                                     |
| --------------------------- | ------------------------------------------------------ | ----------------------------------------------------------- |
| `COON_OWNER_EMAIL`          | email address                                          | bootstraps the immutable owner account                      |
| `COON_MASTER_KEY`           | base64 of exactly 32 bytes (`openssl rand -base64 32`) | AES-256-GCM key for every env document                      |
| `COON_GITHUB_CLIENT_ID`     | string                                                 | OAuth client id (also served publicly via `/api/v1/config`) |
| `COON_GITHUB_CLIENT_SECRET` | string                                                 | OAuth client secret (server-side only)                      |

> **Losing `COON_MASTER_KEY` means every stored env value is unrecoverable.** Values
> are encrypted at rest with that key and nothing keeps a copy. Generate it once,
> store it offline in a password manager, and treat it as the single most important
> artifact of this deployment. v1 has **no recovery path and no key rotation**.

- Never put secrets in `wrangler.toml`, in repo files, or in GitHub secrets for
  deployment — deploys run from the owner's machine.
- The GitHub client secret is rotatable: generate a new one in the OAuth app settings,
  `wrangler secret put COON_GITHUB_CLIENT_SECRET -c wrangler.local.toml`, done. Existing sessions survive
  (the secret is only used by the token exchange).
- Rotating `COON_MASTER_KEY` is **not supported in v1** (the `key_id` column exists
  to make it possible later).

## Known limitations

- Owner immutable; owner email change = fresh DB redeploy.
- CI/machine tokens not available (v1).
- One environment per directory via `.coon.<app>`; multi-env same-dir needs `--out`
  one-offs.
- CLI loopback binds an OS-chosen free port (`--port` overrides); GitHub ignores the loopback port.
- No secret rotation UI (manual re-encrypt script is a v2 item; documented as
  follow-up in `plans/17-open-questions.md`).

## Versioning

Server and CLI share one semantic version per release. The API contract has its own
`apiVersion` (`v1`, part of every `/api/v1` path) and is independent of the semver; a
breaking endpoint change means `/api/v2` mounted alongside, never a silent break. The
CLI refuses a server whose `apiVersion` differs from its own.
