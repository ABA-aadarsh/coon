# coon

CLI-first environment (secrets / env vars) manager for personal and small-team
projects. Env values live on a **self-hosted server you trust**; one lightweight Go
binary pulls them into `.env` / `.dev.vars` files. GitHub OAuth only, and only
accounts an admin has pre-allotted a slot to — no self-signup. Written values are
encrypted at rest, every access is audited, and writes are revision-checked so two
people never silently overwrite each other.

## What it is not

- Not a Vault / Infisical replacement — no per-key ACLs, no PKI, no dynamic secrets.
- Not a hosted SaaS — you deploy the server for your own team.
- Not an auth provider, password manager, or general secret store.
- Not a web product — the CLI is the product; the owner gets a minimal `/admin` UI.

## Quickstart (user)

`coon` needs an admin to register the project on the server first.

```bash
coon server add work https://coon.example.com
coon login --server work            # browser opens 127.0.0.1:<free port>

# admins: creates the project + environments on the server.
# users: adopts a project an admin already scoped to you.
coon init --server work --project acme --envs dev=.dev.vars,prod=.env
coon app add api                    # creates/declares the app + writes .coon.api
coon sync                           # writes .dev.vars (gitignored)
```

Commit `.coon` and `.coon.api`. Edit `.dev.vars`, then `coon push`
(revision-checked). A diverged push writes `.coon.api.conflict-resolve`;
settle it with `coon resolve api --take local`. Keys below a
`# coon:local` marker stay local: never pushed, they survive `sync`. A
hand-written `.env`/`.dev.vars` is not destroyed on the first sync — its lines
are kept under that local marker.

Admin commands live under `coon admin` (slots, admins, projects, apps,
environments, scopes, audit); `--json` on every list command. `coon <cmd> --help`
is the reference for flags. Failed commands append a privacy-safe line to a
local `errors.jsonl`; `coon errors --top` shows what fails most, `--since`
filters, `COON_NO_ERROR_LOG=1` disables.

## Repository layout

```
server/   Cloudflare Worker — Hono + D1 (Drizzle), /api/v1 JSON API, owner /admin UI, daily cron
cli/      Go CLI — single binary, one command tree, no shell injection
scripts/  check.sh (full local gate), build.sh (release builds), e2e.sh / e2e.ps1 (integration harness)
docs/     QA.md — first-run manual QA script
plans/    engineering specs; plans/README.md is the index
```

## Documentation

- [`server/README.md`](server/README.md) — deploy the server: GitHub OAuth setup,
  secrets, migrations, first boot, rollback, known limitations.
- [`DEVELOPMENT.md`](DEVELOPMENT.md) — local dev for both parts, scripts, gates.
- [`docs/QA.md`](docs/QA.md) — first-run manual QA against a local server or a real
  deploy (the only place the real GitHub round-trip is exercised).
- [`GOAL.md`](GOAL.md) / [`SPEC.md`](SPEC.md) — why it exists and what v1 covers.

## Release

Server and CLI share one semver (`coon --version`). CLI binaries come from
`bash scripts/build.sh <version>` → `cli/dist/` (5 targets, sha256 sums, 10 MiB size
gate); a release is a git tag plus a GitHub Release with those files. There is no
auto-update: download the new binary.

## Status

v1 — feature-complete for file generation (release version `1.0.0`). No machine
tokens / CI auth, no `coon exec`, no secret rotation (see
`plans/17-open-questions.md`). No license file has been added to this repository yet.
