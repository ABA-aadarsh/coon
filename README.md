<p align="center">
  <img src="docs/assets/logo.png" alt="coon — a raccoon dozing over the edge of a wall" width="280">
</p>

<h1 align="center">coon</h1>

<p align="center">
  <strong>CLI-first environment (secrets / env vars) manager for personal and small-team projects.</strong><br>
  Your <code>.env</code> files live on a server you own. One small Go binary keeps them honest.
</p>

<p align="center">
  <a href="https://github.com/ABA-aadarsh/coon/releases"><img src="https://img.shields.io/badge/version-1.2.0-6e5f6f" alt="version 1.2.0"></a>
  <a href="https://go.dev"><img src="https://img.shields.io/badge/Go-1.24-00ADD8?logo=go&logoColor=white" alt="Go 1.24"></a>
  <img src="https://img.shields.io/badge/platforms-linux%20%C2%B7%20macOS%20%C2%B7%20windows-lightgrey" alt="linux, macOS, windows">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license"></a>
</p>

<p align="center"><a href="https://aba-aadarsh.github.io/coon/">aba-aadarsh.github.io/coon</a></p>

---

**coon** is a sync engine for env files. The source of truth for
`.env` / `.dev.vars` values is a server you host yourself — values stored
AES-GCM-encrypted at rest under a deploy-time master key — and one static Go
binary materialises them per `(app, environment)` and uploads your edits back.

Integrity is a compare-and-swap, not a lock: every push carries the document
revision it was derived from, and the server accepts it only while that
revision is current. A stale push is rejected with both revisions reported,
and reconciled deliberately via `coon resolve` — a silent overwrite is not an
available outcome. Access is GitHub OAuth gated by *slots*: an admin pre-allots
a slot to a GitHub username or email, first login binds the immutable numeric
account id to it, and there is no self-signup path at all.

## What it is — and what it is not

coon is env-file sync + encryption-at-rest + audit for a team you administer.
It is explicitly:

- Not a Vault / Infisical replacement — no per-key ACLs, no PKI, no dynamic secrets.
- Not a hosted SaaS — you deploy the server for your own team.
- Not an auth provider, password manager, or general secret store.
- Not a web product — the CLI is the product; the owner gets a minimal `/admin` UI.

If you need any of those four, coon will disappoint you on purpose; pick the
right tool. If you want env files that are encrypted in one place you control,
typed to your repo, and impossible to overwrite by accident — this is it.

## Features

- **One binary, no runtime** — static Go, < 10 MiB, windows / macOS / linux.
- **Encrypted at rest** — AES-GCM on the server; values never appear in the audit log.
- **No silent clobbering** — pushes are compare-and-swap on a document revision; a
  diverged push produces a conflict file you settle with `coon resolve`.
- **Every access audited** — who read/wrote which app-env, when, from where (metadata only).
- **Slot-based access** — admins pre-allot GitHub accounts, then scope them per project.
- **Local-only keys** — anything below a `# coon:local` marker is yours: never pushed,
  survives `sync`, can shadow a server value without touching it.
- **Adopt-first init** — `coon init` creates a project for admins, adopts one for users.
- **Self-diagnosing CLI** - every failure logs a privacy-safe line locally;
  `coon errors --top` shows what fails most.
- **Ephemeral credential chat** - `coon chat` opens a short-lived, end-to-end
  encrypted room over the terminal to hand a secret to a teammate. Messages and
  keys are never stored; rooms expire in 10 minutes by default (up to 60).
- **Common `.env` parser compatibility** - values with quotes, backslashes, or
  tabs are written in a form plain `dotenv` and Wrangler both read back intact;
  literal dollar signs stay escaped for expansion safety.

## Install

One command on Linux or macOS:

```bash
curl -fsSL https://raw.githubusercontent.com/ABA-aadarsh/coon/main/scripts/install.sh | sh
```

On Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/ABA-aadarsh/coon/main/scripts/install.ps1 | iex
```

The installer detects OS and architecture, downloads the release binary, verifies
its SHA256 checksum and GPG signature, installs to `~/.local/bin`
(`%USERPROFILE%\.local\bin` on Windows; override with `COON_INSTALL_DIR`), and
prints PATH instructions without touching your shell config. If `coon` is
already installed it points you at `coon update` instead. By default `gpg` is
required for verification; set `COON_SKIP_GPG=1` to explicitly skip the
signature check and install with checksum verification only (not recommended;
the installer prints a warning). The pinned release-signing
public key lives at
[`cli/internal/update/release-key.asc`](cli/internal/update/release-key.asc) and
is attached to every release as `coon-release-key.asc`.

Pin a version with `sh -s -- 1.2.0` (or `COON_VERSION=1.2.0`) on Unix, or
`.\install.ps1 1.2.0` on Windows.

Update an installed binary:

```bash
coon version                              # version + commit + build date
coon update --check                       # check only, change nothing
coon update                               # show release notes, confirm, verify, replace
coon update --force --yes                 # reinstall even when up to date
```

Or build it yourself:

```bash
cd cli && go build ./cmd/coon     # dev build
bash scripts/build.sh 1.0.0       # release build, all 5 targets + size gate + checksums.txt
```

Release builds are also automated by `.github/workflows/release.yml` on `v*`
tags (or manual dispatch): it builds all five targets, generates
`checksums.txt`, GPG-signs every binary and the checksums file, and publishes
them with the public key.

A running coon **server** is required — see
[Deploying the server](#deploying-the-server) if you're the one hosting it.

## Quickstart

An admin registers you and your project on the server first (there is no signup).
Then, in your repo:

```bash
coon server add work https://coon.example.com
coon login --server work            # browser opens 127.0.0.1:<free port>

# admins: creates the project + environments on the server.
# users:  adopts a project an admin already scoped to you.
coon init --server work --project acme --envs dev=.dev.vars,prod=.env
coon app add api                    # creates/declares the app + writes .coon.api
coon sync                           # writes .dev.vars (gitignored)
```

Edit `.dev.vars`, then `coon push` (revision-checked). A diverged push writes
`.coon.api.conflict-resolve`; settle it with `coon resolve api --take local`.
A hand-written `.env`/`.dev.vars` is not destroyed on the first sync — its lines
are kept under the `# coon:local` marker.

| file | commit? | role |
|---|---|---|
| `.coon` | ✅ | project root: server name, project id, environments |
| `.coon.<app>` | ✅ | app ↔ environment ↔ env-file mapping |
| `.env` / `.dev.vars` | ❌ | generated; edit freely, `push` uploads the managed section |
| `.coon.<app>.conflict-resolve` | ❌ | temporary conflict state |

## Temporary credential chat

Hand a secret to a teammate without it becoming a stored object on the server.
Both people use the terminal CLI; there is no browser chat page.

```bash
coon chat create                   # 10-minute room; --ttl 30m to start longer (max 60m)
coon chat add <roomId> alice       # creator only; GitHub login or email
coon chat extend <roomId> 30m      # creator only; never past 60m from creation
coon chat join <roomId>            # both people run this; type a line to send
coon chat list                     # rooms you are a member of
coon chat close <roomId>           # creator, admin, or owner
```

Messages are encrypted on each sender's machine to every connected member
(HPKE with X25519, HKDF-SHA256, AES-256-GCM) and signed with Ed25519. Private
keys live only in client memory for that room session. The server relays sealed
envelopes and sees room metadata (who is in the room, timestamps, ciphertext
size) but cannot read message content, and stores neither messages nor keys.
Rooms have no history and no offline delivery: someone who joins later only sees
new messages. The server is trusted for key distribution; there is no
out-of-band safety-code check. Admins and the owner can list and force-close
rooms, but cannot join unless the creator adds them.

## Admin

Admin commands live under `coon admin`: slots, admins, projects, apps,
environments, scopes, audit and chat rooms (`coon admin chat list|close`) —
`--json` on every list command. The owner also gets a minimal `/admin` web UI,
including a chat room list with force-close only. `coon <cmd> --help` is the
reference for flags.

## Deploying the server

The server is a Cloudflare Worker (Hono + D1) with its own guide:
[`server/README.md`](server/README.md) covers GitHub OAuth app setup, secrets,
migrations, first boot and rollback. Roughly:

```bash
cd server && npm install
wrangler secret put COON_MASTER_KEY    # + GitHub client id/secret, owner email
npx wrangler d1 migrations apply coon --remote -c wrangler.local.toml
npx wrangler deploy
```

## Repository layout

```
server/   Cloudflare Worker — Hono + D1 (Drizzle), Durable Object chat relay, /api/v1 JSON API, owner /admin UI, daily cron
cli/      Go CLI — single binary, one command tree, no shell injection
site/     one-page landing site deployed to GitHub Pages
docs/     assets/ — logo
scripts/  check.sh (full local gate), build.sh (release builds), e2e.sh / e2e.ps1 (integration harness)
```

## Documentation

- [`server/README.md`](server/README.md) — deploy the server: GitHub OAuth setup,
  secrets, migrations, first boot, rollback, known limitations.

## Contributing

`bash scripts/check.sh` is the whole local gate (lint, typecheck, tests with a
zero-skip policy, CLI gofmt/vet/test, 5-target build + size gate) — same commands
as CI. The detailed engineering plans are kept off-repo; open an issue before a
behavior change so we can align on intent first.

## Status

v1.2.0 — env-file sync plus ephemeral terminal credential chat. Planned
non-goals for now: machine tokens / CI auth, `coon exec`, secret rotation,
browser chat, chat history/offline delivery.

## License

Released under the [MIT License](LICENSE) — use it however you like, just keep
the copyright notice.
