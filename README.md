<p align="center">
  <img src="docs/img/pgbot-mark.png" alt="" width="82" height="82">
</p>

<h1 align="center">pgbot</h1>

<p align="center">
  <strong>In-database observability for PostgreSQL.</strong><br>
  One static binary connects read-only, reads Postgres's own statistics views,
  and prints a findings-first health report — plus what changed since last time.<br>
  No agent, no external service, no write privilege anywhere in the path.
</p>

<p align="center">
  <a href="https://github.com/pgrundev/pgbot/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/pgrundev/pgbot/actions/workflows/ci.yml/badge.svg"></a>
  <a href="https://github.com/pgrundev/pgbot/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/pgrundev/pgbot"></a>
  <a href="https://pkg.go.dev/github.com/pgrundev/pgbot"><img alt="Go Reference" src="https://pkg.go.dev/badge/github.com/pgrundev/pgbot.svg"></a>
  <a href="https://goreportcard.com/report/github.com/pgrundev/pgbot"><img alt="Go Report Card" src="https://goreportcard.com/badge/github.com/pgrundev/pgbot"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
  <img alt="PostgreSQL 14–19" src="https://img.shields.io/badge/postgres-14%E2%80%9319-336791">
</p>

<p align="center">
  <a href="#quickstart">Quickstart</a> ·
  <a href="#install">Install</a> ·
  <a href="#setup--a-read-only-role-with-pg_monitor">Setup</a> ·
  <a href="#commands-and-flags">Commands</a> ·
  <a href="#ci-integration">CI</a> ·
  <a href="#mcp--use-pgbot-as-an-agent-tool">MCP</a> ·
  <a href="#the---json-contract">JSON contract</a> ·
  <a href="#troubleshooting">Troubleshooting</a> ·
  <a href="docs/providers.md">Provider notes</a>
</p>

> **Status: beta.** The `--json` contract is versioned (currently `1.8.0`, JSON
> Schema published in [`schema/`](schema/)) and breaking changes to it are
> treated as breaking changes to the tool. The human-readable report is **not**
> a stable interface — parse `--json`, not the terminal output.

---

## Features

### `pgbot inspect` — a health report in seconds

Vital-signs gauges, the subsystems that came back clean, a health score, then findings by severity.

![pgbot inspect — a read-only vital-signs read: headline gauges with a status, then the checks that came back clean](docs/img/dashboard.png)

### `pgbot inspect --full` — every subsystem at a glance

A status board with one row per subsystem, colored ok / warn / fail, followed by the detailed section tables.

![pgbot inspect --full — a box-drawing subsystem status board](docs/img/full.png)

### `pgbot indexes` — what's unused, and what *not* to drop

Zero-scan indexes with their sizes, plus the caveat that matters: a replica may still use an index that looks unused here.

![pgbot indexes — zero-scan indexes and what not to drop](docs/img/indexes.png)

### `pgbot ask "why is it slow?"` — a plain-language answer

An AI reading of the *same* deterministic findings, with every caveat carried into the advice.

![pgbot ask — an AI reading of pgbot's findings, with caveats carried](docs/img/ask.png)

- **Read-only by role** — a `pg_monitor` login, no write grants, ever.
- **It remembers** — local baselines tell you *what changed and why it matters*.
- **Deterministic** — every finding is computed in Go from SQL; AI only explains.
- **Nothing to deploy** — one static binary, no agent, no service.
- **Built for agents** — versioned `--json`, an MCP server, a skill and a Claude Code plugin.

---

## Quickstart

**Install** — pick one:

**Script** (checksum + cosign signature)

```sh
curl -fsSL https://pgbot.dev/install | sh
```

**Homebrew**

```sh
brew install pgrundev/tap/pgbot
```

**npx** (nothing to install)

```sh
npx @pgbot/cli inspect "$DATABASE_URL"
```

**Run**

```sh
pgbot inspect "postgres://pgbot_ro@host:5432/db"
```

→ [All install options](#install): Go, Docker, AUR, pnpm, Yarn, bun, Windows
→ [Quickstart on a sample database](docs/quickstart.md): from the first report to a reviewed change, in ten minutes
→ [What pgbot answers on its own](docs/on-its-own.md): every diagnosis, with no account, AI key or other service
→ [Everything pgbot has](docs/reference.md): commands, MCP tools, findings, advice, incident rules, metrics

<sub>Click any section below to expand it.</sub>

---

## Get started

<a name="quickstart-details"></a>
<details>
<summary><b>Connection, environment &amp; sample report</b> — <code>$DATABASE_URL</code>, AI keys, what the output means</summary>

Set the connection once in the environment and drop the argument — handy for
CI and shells, and it keeps the password out of your history and `ps`:

```sh
export DATABASE_URL="postgres://pgbot_ro@host:5432/db"
pgbot inspect
```

pgbot reads the argument first, then `$DATABASE_URL`, then `$PGBOT_DATABASE_URL`,
then `$PGSERVICE` (if you keep your connections in a
[connection service file](https://www.postgresql.org/docs/current/libpq-pgservice.html),
just `export PGSERVICE=mydb` and drop the argument too).
(Shell note: `export DATABASE_URL="…"` — no `$` on the left, no spaces around `=`.)

Everything pgbot takes from the environment fits in one block — the connection,
and (only if you want the optional `ask`/`explain` AI layer) one model key:

```sh
export DATABASE_URL="postgres://pgbot_ro:…@host:5432/db?sslmode=require"

# optional, for `pgbot ask` / `pgbot explain` — one of:
export OPENAI_API_KEY=sk-…        # → OpenAI (gpt-5.6-terra by default)
export GEMINI_API_KEY=…           # → Google Gemini (AI Studio key)
export ANTHROPIC_API_KEY=…        # → Anthropic (claude-opus-5 by default)
export XAI_API_KEY=…              # → xAI (grok-4.6 by default)
# …or any OpenAI-compatible endpoint, local ones included — see "explain — optional AI layer"
```

Everything else — `inspect`, `queries`, `indexes`, MCP, CI — is fully
deterministic and needs **no key**; nothing leaves your machine. Provider
pinning and model/endpoint overrides: [the AI layer](#explain--optional-ai-layer).

```
connected · db.example.com · postgres 17.4 · read-only · 6h20m window

  cache hit  [████████████████████]  99.4%     ok
  lock wait  [████████████░░░░░░░░]  61.0%     query 4711
  rollbacks  [██░░░░░░░░░░░░░░░░░░]  12.0%     watch
  idle idx   [██████░░░░░░░░░░░░░░]  18.0 GiB  review

checked · queries · vacuum · replication · checkpoints
        · connections · settings · deadlocks

Database health: 82/100

CRITICAL
● transaction-id age 1.8B — 84% toward wraparound

WARNING
● orders queries 3.2× slower (8 → 26 ms mean)
● 3 unused indexes consume 18 GB
● connection usage reached 87%

Details: pgbot inspect --full   ·   Machine-readable: --json
Ask it: pgbot ask "why is it slow?"
```

The default report is a **graded read**: a four-row gauge strip of vital signs
(cache hit, lock wait with the culprit query, rollbacks, idle index bytes as a
share of the database), a `checked` line naming the subsystems that came back
clean (a tool that names what it verified reads like a colleague who looked,
not an alarm), a health score, then findings bucketed CRITICAL / WARNING /
NOTE. `pgbot inspect --full` adds a subsystem status board plus
the section tables and per-finding caveats; focused commands (`indexes`,
`queries`, `tables`, `vacuum`) each drill into one signal; `pgbot ask "…"` and
`pgbot explain` put a plain-language AI reading on top of the same findings.
`--json` is the complete, versioned contract for agents and scripts.

```
$ pgbot ask "what's wrong?"

Your database is mostly healthy.

1 critical issue:
orders queries became 3.2× slower in the last 6 hours.

Likely cause:
sequential scans increased after the orders table grew 18%.

Recommended:
review an index on customer_id + created_at.
```

</details>

<a name="why-pgbot"></a>
<details>
<summary><b>Why pgbot</b> — and how it compares to pganalyze, PMM, pgwatch</summary>

| | |
|---|---|
| **Read-only by role, not by flag** | The guarantee is a `pg_monitor` login role with no write grants. Session pinning (`default_transaction_read_only`, `statement_timeout=15s`, `lock_timeout=2s`) and `BEGIN READ ONLY` are defence in depth on top of it. |
| **It remembers** | Every run writes a local baseline, so from the third run on it tells you *what changed and why it matters* — a query that got slower, a table that started sequential-scanning, an index that stopped being used. |
| **Findings are deterministic** | Every finding is computed in Go from SQL. The optional AI layer explains findings; it never generates them. |
| **Nothing to deploy** | One static binary. No collector, no time-series database, no service to run. |
| **Built for agents** | `--json` is a versioned, PII-free contract; `pgbot mcp` exposes the same findings over the Model Context Protocol, with a skill and a Claude Code plugin on top. |

pgbot is a **point-in-time diagnostic you run**, not a monitoring platform you
operate. If you want dashboards, alerting, long retention, and multi-host
rollups, run pganalyze / Percona PMM / pgwatch — pgbot doesn't replace them.
Reach for pgbot when you want an answer in ten seconds without deploying
anything, when you're triaging a database you don't own, or when an AI agent
needs structured Postgres findings it can reason over.

</details>

<a name="requirements"></a>
<details>
<summary><b>Requirements</b> — PostgreSQL 14–19, pg_monitor, Linux / macOS / Windows</summary>

- PostgreSQL 14–19 (16–19 fully supported, 14–15 best-effort); collectors
  degrade rather than fail on older feature sets — see
  [Version support](#version-support).
- A login role holding `pg_monitor` — see
  [Setup](#setup--a-read-only-role-with-pg_monitor).
- `pg_stat_statements` for the queries section (optional; pgbot prints the
  provider-specific install steps when it's missing).
- `advise` additionally needs the [hypopg](https://github.com/HypoPG/hypopg)
  extension and PostgreSQL 16+.
- Linux, macOS, Windows — amd64 and arm64.

</details>

<a name="install"></a>
<details>
<summary><b>Install</b> — npm, Homebrew, AUR, Go, Docker, signed script</summary>

| Method | Command |
|---|---|
| npx / bunx / pnpm dlx (no install) | `npx @pgbot/cli inspect "$DATABASE_URL"` |
| Script (cosign signature + checksum) | `curl -fsSL https://pgbot.dev/install \| sh` |
| Homebrew | `brew install pgrundev/tap/pgbot` |
| Arch User Repository | `yay -S pgbot-bin` |
| Go | `go install github.com/pgrundev/pgbot/cmd/pgbot@latest` |
| Docker | `docker run --rm ghcr.io/pgrundev/pgbot inspect "$DATABASE_URL"` |
| Windows / manual | download the archive for your OS/arch from [Releases](https://github.com/pgrundev/pgbot/releases) (Linux/macOS `.tar.gz`, Windows `.zip`) |

`npx @pgbot/cli` fetches the prebuilt binary for your platform from npm (shipped as
an `optionalDependency`, so only the matching one installs) and runs it — nothing to
install, works with `npm ci --ignore-scripts`. It installs the `pgbot` command
(`npm i -g @pgbot/cli`). The package is **scoped**: the bare name `pgbot` is
blocked by npm's package-name-similarity rule (too close to `got`), so
`npx pgbot` returns `E404` — use `npx @pgbot/cli`.

**Any Node package manager works.** npm, pnpm, Yarn (Classic and Berry) and bun
all install it, and each downloads only your platform's binary — the other five
are skipped by the packages' `os`/`cpu` fields:

| | no install | project | global |
|---|---|---|---|
| npm | `npx @pgbot/cli` | `npm i @pgbot/cli` | `npm i -g @pgbot/cli` |
| pnpm | `pnpm dlx @pgbot/cli` | `pnpm add @pgbot/cli` | `pnpm add -g @pgbot/cli` |
| Yarn | `yarn dlx @pgbot/cli` | `yarn add @pgbot/cli` | `yarn global add @pgbot/cli` |
| bun | `bunx @pgbot/cli` | `bun add @pgbot/cli` | `bun add -g @pgbot/cli` |

The wrapper locates the binary at run time and pgbot ships **no install scripts**,
so it works wherever lifecycle scripts are disabled — `npm ci --ignore-scripts`,
pnpm's blocked-by-default builds, bun. Two Yarn notes: `yarn dlx` is Berry-only
(Classic uses `yarn global add`), and under Berry's default Plug'n'Play linker
there is no `node_modules/.bin`, so invoke it as `yarn pgbot`.

Homebrew installs from the [`pgrundev/homebrew-tap`](https://github.com/pgrundev/homebrew-tap)
tap; the formula is regenerated by every release and pins the SHA-256 of each
platform's release archive. macOS (Intel/Apple Silicon) and Linux (x86_64/arm64).

Against a **remote/managed database** (RDS, Neon, Supabase, …) the container needs
no special networking — it reaches the host directly. Pass the DSN by
**environment**, not as an argument, so the password stays out of `ps` and your
shell history:

```bash
export DATABASE_URL="postgres://pgbot_ro:…@yourdb.example.com:5432/db?sslmode=require"
docker run --rm -e DATABASE_URL ghcr.io/pgrundev/pgbot inspect
```

Use a `pg_monitor` role, not a superuser. (For a database in a local container,
see [Postgres in Docker](#postgres-in-docker) — the networking differs.)

**What each path verifies.** npm is the *convenient* path: the packages carry
registry integrity hashes and npm **provenance**, a verifiable link to the GitHub
Actions workflow that built them — that attests *where* the package came from, not
that the artifact was signed. `install.sh` is the *verified* path: releases ship
SHA256 checksums signed with **cosign** (keyless, via GitHub Actions OIDC), and the
script verifies that signature when `cosign` is on your `PATH` and always verifies
the checksum. For the strongest guarantee, require the signature:

```bash
PGBOT_REQUIRE_SIGNATURE=1 curl -fsSL https://pgbot.dev/install | sh
```

`PGBOT_REQUIRE_SIGNATURE=1` hard-fails if `cosign` is missing or the check doesn't
pass. To verify a release by hand:

```bash
cosign verify-blob --bundle checksums.txt.cosign.bundle \
  --certificate-identity-regexp '^https://github.com/pgrundev/pgbot/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
```

<details>
<summary><strong>Uninstalling</strong></summary>

```bash
rm "$(command -v pgbot)"
rm -rf "${XDG_STATE_HOME:-$HOME/.local/state}/pgbot"   # local baseline store
```

pgbot writes nothing else on your machine — no daemons, no launch agents — and
nothing in the database: no extensions, no tables, no roles.

</details>

</details>

<a name="setup--a-read-only-role-with-pg_monitor"></a>
<details>
<summary><b>Setup — a read-only role</b> — <code>pg_monitor</code>, <code>pgbot init</code>, what it costs your database</summary>

The read-only guarantee is **the role**, not a flag. Create a login role that
holds `pg_monitor` (so it can see the full statistics views) and has no write
grants:

```sql
CREATE ROLE pgbot_ro LOGIN PASSWORD '...';
GRANT pg_monitor TO pgbot_ro;
GRANT CONNECT ON DATABASE yourdb TO pgbot_ro;
```

Or have `pgbot init` write exactly this for you — tailored to your provider and
database name, including the provider-specific `pg_stat_statements` step.
pgbot itself executes none of it (pgbot never writes); you review and run it:

```sh
pgbot init "postgres://admin@host:5432/db" | psql "postgres://admin@host:5432/db"
pgbot init --verify "postgres://pgbot_ro:…@host:5432/db"   # confirm the role works
```

Without `pg_monitor`, a non-superuser sees only its own sessions in
`pg_stat_activity` and can't read several views fully — pgbot detects this at
connect time and tells you exactly which GRANT to run rather than silently
reporting partial data.

pgbot additionally pins every session read-only (`default_transaction_read_only`,
`statement_timeout=15s`, `lock_timeout=2s`) and wraps each query in its own
`BEGIN READ ONLY … COMMIT`. It **commits** those read-only probes rather than
rolling them back — a read-only transaction writes nothing either way, but a
rollback would inflate the `xact_rollback` counter pgbot itself reports. Those
are defence in depth; the role is the boundary.

#### What it costs your database

A run opens **one connection pool capped at 4 connections**, holds no long
transactions (every probe is its own `BEGIN READ ONLY … COMMIT` under the
pinned `statement_timeout=15s` / `lock_timeout=2s`), and takes no locks beyond
the shared catalog access any `SELECT` takes. Counters are sampled twice across
the `--interval` gap (default 1s), so a full `inspect` finishes in a few
seconds of wall clock. It is safe to run against a busy primary — pgbot even
excludes its own sessions, transactions, and temp usage from what it reports,
so it never measures its own footprint as the database's. Run it against a
replica if you prefer, noting the per-node index-scan caveat in
[`pgbot indexes`](#see-it).

</details>

<a name="point-pgbot-at-your-database"></a>
<details>
<summary><b>Connect</b> — URL / DSN, <code>$DATABASE_URL</code>, SSH tunnel to a private database</summary>

Pass the connection string as an argument — a URL or a libpq DSN:

```bash
pgbot inspect "postgres://pgbot_ro:secret@host:5432/db?sslmode=require"

# the libpq keyword/value DSN form works too:
pgbot inspect "host=host port=5432 dbname=db user=pgbot_ro sslmode=require"
```

Or set it once in the environment and omit the argument — convenient for a shell
session or CI, and it keeps the password out of your shell history and `ps`
output:

```bash
export DATABASE_URL="postgres://pgbot_ro:secret@host:5432/db?sslmode=require"

pgbot inspect
pgbot queries     # every command takes the connection the same way
pgbot diff --since 24h
```

pgbot resolves the connection in this order: the argument first, then
`$DATABASE_URL`, then `$PGBOT_DATABASE_URL`. Add `?sslmode=require` (or stricter)
for any database reached over a network.

#### Reaching a private database

A database on a private network — RDS/Aurora inside a VPC, or a Postgres behind a
bastion — is reached through an SSH jump host:

```sh
pgbot inspect "postgres://pgbot_ro@db.internal:5432/appdb?sslmode=verify-full" \
  --ssh-tunnel bastion.example.com    # or user@host:port, or a ~/.ssh/config alias
```

`--ssh-tunnel` is global — every command that opens a connection takes it — and
`$PGBOT_SSH_TUNNEL` sets it for a whole session.

The tunnel is a dialer, not an `ssh -L` forward, so **the DSN keeps naming the real
host**: `sslmode=verify-full` still validates against that hostname, `.pgpass` still
matches on it, and no local port is left open to everyone else on your machine.

How the jump host is reached comes from your own `ssh_config` — `HostName`, `Port`,
`User`, `IdentityFile`, `IdentitiesOnly`, `IdentityAgent`, `StrictHostKeyChecking`,
`UserKnownHostsFile` — so a bare alias works and the host key is verified exactly
the way your `ssh` verifies it: a host seen for the first time is accepted under
your `StrictHostKeyChecking` setting and recorded in your known_hosts, and a key
that later changes is refused. Your agent is offered before any key on disk, and
one SSH connection serves the whole run. Raise `--timeout` if the link is slow.

</details>

<a name="connecting-to-managed-providers"></a>
<details>
<summary><b>Managed providers &amp; Docker</b> — RDS / Aurora, Neon, Supabase, Postgres in Docker</summary>

pgbot is a **client** — it connects over the Postgres wire protocol like `psql`.
You never install anything on the database; run pgbot from your laptop, a bastion,
CI, or an instance in the same network. Grant `pg_monitor` to your role (above)
and connect. Provider-specific notes:

#### AWS RDS / Aurora

You can't install on the RDS/Aurora instance itself — it's managed, no OS access.
Run pgbot from a **client that can reach it**:

- **Private RDS (recommended for prod):** run pgbot from a small **EC2 in the same
  VPC**. It reaches the private endpoint over AWS's internal network — no public
  access, no SSH tunnel, no IP allow-listing. The only rule is the RDS security
  group allowing `5432` from the EC2's security group.
- **Publicly accessible RDS:** allow your IP in the RDS security group and connect
  straight from your laptop.

```bash
# on the EC2 (or your laptop for a public instance):
curl -fsSL https://pgbot.dev/install | sh
pgbot inspect "postgres://pgbot_ro@mydb.abc123.us-east-1.rds.amazonaws.com:5432/appdb?sslmode=require"
```
Grant `pg_monitor` as the master (`rds_superuser`) role. **Caveat:** host metrics
(CPU / memory / disk IOPS) live in CloudWatch, not Postgres, so they're out of
reach over a connection string — everything else works.

#### Neon

```bash
pgbot inspect "postgres://user:pass@ep-xxx.region.aws.neon.tech/dbname?sslmode=require"
```
- The **pooled** endpoint has a `-pooler` host suffix (transaction mode). pgbot
  detects it and proceeds — rates stay correct — or use the direct (non-pooler)
  host for session-scoped certainty.
- Neon's default string ships `channel_binding=require`; pgbot **ignores it
  automatically** (the driver can't do channel binding; TLS from `sslmode` still
  applies) instead of erroring.
- `pg_stat_statements` is preloaded — just `CREATE EXTENSION pg_stat_statements;`.
- **Scale-to-zero:** after idle, Neon suspends the compute and discards stats. The
  first run after a wake is a *cold window* — pgbot suppresses counter-based
  findings until the window is old enough, so a reset never reads as a −99% regression.

#### Supabase

```bash
# direct endpoint (session-scoped, best for pgbot):
pgbot inspect "postgres://postgres:pass@db.<ref>.supabase.co:5432/postgres?sslmode=require"
# or the pooled endpoint (:6543, transaction mode) — pgbot notes it and proceeds:
pgbot inspect "postgres://postgres.<ref>:pass@aws-0-<region>.pooler.supabase.com:6543/postgres?sslmode=require"
```
- The default pooled connection string uses port **`:6543`** (Supavisor, transaction
  mode). pgbot detects the pooler and proceeds with a note; prefer the direct
  `:5432` endpoint when you can.
- `pg_stat_statements` is preloaded — `CREATE EXTENSION pg_stat_statements;`.
- Supabase doesn't hand out superuser; the built-in `postgres` role already has
  broad read access, or grant `pg_monitor` to a dedicated role where allowed.

#### Postgres in Docker

The connection string depends on **where pgbot runs relative to the container.**

**pgbot on the host, container with a published port.** Read the `PORTS` column of
`docker ps` — `0.0.0.0:6433->5432/tcp` means host port `6433` maps to the
container's `5432`. Connect to the **host** port:

```bash
docker port mypg 5432                    # → 0.0.0.0:6433  (find the host port)
pgbot inspect "postgres://postgres:pw@127.0.0.1:6433/postgres?sslmode=disable"
```

Use `127.0.0.1`, not `localhost`: `localhost` resolves to IPv6 (`::1`) first, which
Docker Desktop doesn't forward, so the connect stalls ~10s before falling back to
IPv4. Local containers usually have no TLS → `sslmode=disable`. Find the
credentials with `docker exec mypg env | grep POSTGRES`.

**pgbot as a container reaching a DB container.** `localhost` would mean pgbot's
own container — join the DB's network and use the **container name** + internal
port `5432`:

```bash
docker run --rm --network <that-network> ghcr.io/pgrundev/pgbot \
  inspect "postgres://postgres:pw@mypg:5432/postgres?sslmode=disable"
```

The image is multi-arch (amd64/arm64) and public — no login needed. Prefer passing
the DSN by environment so it stays out of the container's argument list:

```bash
docker run --rm --network <that-network> -e DATABASE_URL ghcr.io/pgrundev/pgbot inspect
```

**pgbot as a container reaching a DB on the host.** Use `host.docker.internal`
(add `--add-host=host.docker.internal:host-gateway` on Linux).

> Rule of thumb: same-network containers address each other by **container name +
> internal port `5432`**; the host reaches a container by **`127.0.0.1` + the
> published host port**. A container with no `->` mapping in `docker ps` isn't
> reachable from the host at all — publish it with `-p`, or connect from inside
> its network.

</details>

## Use

<a name="commands-and-flags"></a>
<details>
<summary><b>Commands &amp; flags</b> — every command, key <code>inspect</code> flags, exit codes</summary>

Every command takes the connection the same way — an argument, `$DATABASE_URL`,
`$PGBOT_DATABASE_URL`, or `$PGSERVICE`.

| Command | What it does |
|---|---|
| `inspect` | the full findings-first health report (`--full` for the section tables) |
| `lint` | schema-only check, safe on an empty CI database (`inspect --profile=schema --no-store`) |
| `init` | generate the read-only role setup SQL — nothing is executed (`--verify` checks an existing role) |
| `diff` | compare two baseline snapshots offline |
| `why` | explain a regression from baseline history: symptom ← mechanism ← antecedent, with numbers and onset times (offline; `--duration 10s` adds a live wait diagnosis) |
| `indexes` · `queries` · `tables` · `vacuum` | drill into one signal |
| `logs` | the server log over SQL — newest entries or `--live` follow (experimental) |
| `waits` | sample where database time goes — wait classes, blockers, contention (experimental) |
| `schema snapshot` · `schema diff` · `schema compare` | catalog-only schema snapshots; `diff` reviews what a migration did on the same database (table rewrites, blocking index builds, validating scans, drops, renames), `compare` lists structural differences between two servers (for example PGX and PostgreSQL); diff/compare are offline |
| `erd` | the schema as an ER diagram, drawn in the terminal (`--mermaid` for GitHub) |
| `activity` | live sessions right now — PIDs, ages, waits, and what each is running |
| `report` | the full inspection as one self-contained HTML page (`pgbot report > report.html`) |
| `advise` | planner-validated missing-index suggestions (needs hypopg) |
| `advise --kind index\|query\|vacuum\|plan\|all` | the wider advisors, with evidence, risk, SQL and rollback; `advise list` · `show` · `dismiss` · `reopen` keep track |
| `analyze --stdin` | the same analyzers on an evidence document: no database, no local store |
| `evaluate` | the judgement behind every command, for programs: evidence in, findings and verdicts out — see [docs/evaluate.md](docs/evaluate.md) |
| `plan import` · `list` · `show` · `diff` | keep and compare captured query plans, constants removed (offline) |
| `workbook` | one query's optimization in one file: baseline, variants, plans, evidence (offline) |
| `verify request` · `verify result` | exchange files with an external runner that tests a change on copies (offline) |
| `prompt <advice-id\|finding-id\|incident>` | a review brief in Markdown, written without AI |
| `sql explain "<SELECT …>"` | one query's plan, read in plain English — plan-only EXPLAIN, never executed (`--ai` for a prose reading) |
| `ask "…"` · `explain` | a plain-language AI reading of the same deterministic findings |
| `explain-finding <id>` | the catalogue page for a finding, offline |
| `mcp` | serve the findings to an AI agent over MCP |
| `monitor` | scheduled checks with native notifications on your Mac (macOS only) — see [PgBot Monitor](#pgbot-monitor--macos-notifications) |
| `config` · `baselines` | manage `.pgbot.toml` and the local baseline store |

Key `inspect` flags:

| Flag | |
|---|---|
| `--json` · `--format=text\|json\|sarif\|junit\|prometheus` | output format; SARIF uploads to the GitHub Security tab |
| `--fail-on=critical\|warn\|info\|none` | the severity that makes the exit code non-zero (the CI gate) |
| `--profile=full\|schema` | `schema` runs only catalog-derived findings — safe on an empty CI database |
| `--fail-on-new <base.json>` | act only on findings not already in a base report (migration PRs) |
| `--all-databases` | inspect every database in the cluster; cluster-wide findings reported once |
| `--all-instances` | Aurora (experimental): discover every writer and reader instance behind the cluster endpoint and inspect each; composes with `--all-databases` |
| `--config <path>` | a `.pgbot.toml` for thresholds, severity remaps, and `[[ignore]]` rules |

Exit codes are a scriptable contract: `0` clean · `1` warn · `2` critical · `3`
connection/execution failure · `64` usage error. Suppressed and pre-existing
findings never move them.

#### Cheat sheet

```
pgbot inspect <connection-string>   # URL or libpq DSN, or set $DATABASE_URL
  --json                 emit the versioned, PII-free Context (the agent/script contract)
  --interval 1s          gap between the two counter samples (min 500ms)
  --no-store             don't read or write the local baseline
  --no-color             disable ANSI (also honors NO_COLOR and non-TTY)
  --ssh-tunnel <host>    reach the database through an SSH jump host — global, so
                         every command that connects takes it (also $PGBOT_SSH_TUNNEL)

pgbot baselines list                # what's stored locally, per database
pgbot baselines prune <fingerprint> # delete a database's snapshots
pgbot baselines export <fingerprint># dump stored snapshots as JSON

pgbot indexes <connection-string>   # zero-scan indexes + what NOT to drop
  --correlate            grade each index (catalog_proven/needs_code_check/inconclusive) + what to grep in code
pgbot queries <connection-string>   # top pg_stat_statements by total time (--by-calls to re-rank)
pgbot tables  <connection-string>   # largest tables + row counts + seq-vs-index scan pattern
pgbot vacuum <connection-string>    # autovacuum health per table — dead tuples + whether it's due
pgbot tune <connection-string>      # config-tuning recommendations from the workload
pgbot explain <connection-string>   # inspect, then have an AI explain the findings
pgbot sql explain "SELECT …"        # one query's plan as a tree + plain English ($DATABASE_URL)
  --json                 the raw EXPLAIN (FORMAT JSON) instead
  --ai                   append a model's prose reading of the plan
pgbot ask "why is it slow?"         # AI answer grounded on the findings ($DATABASE_URL)
  --yes                  skip the data-disclosure confirmation prompt
pgbot mcp                           # run as an MCP server over stdio (for AI agents)
```

</details>

<a name="see-it"></a>
<details>
<summary><b>See it</b> — <code>inspect --full</code>, <code>indexes</code>, <code>queries</code>, <code>vacuum</code>, <code>tables</code>, <code>ask</code></summary>

**`pgbot inspect --full`** — a subsystem status board (one row per subsystem,
colored ok / warn / fail), followed by the detailed section tables.

![pgbot inspect --full — a box-drawing subsystem status board](docs/img/full.png)

**`pgbot indexes`** — zero-scan indexes with sizes, and the caveat that matters:
on a primary those scan counts are per-node, so a replica may still be using an
index that looks unused here. It tells you what *not* to drop.

![pgbot indexes — zero-scan indexes and what not to drop](docs/img/indexes.png)

**`pgbot queries`** — the top statements from `pg_stat_statements`, ranked by
total execution time (the query quietly eating your database) with a `share`
column for each query's slice of total time. Add `--by-calls` to rank by call
count instead — a cheap query run a million times can outweigh an expensive one
run twice. Transaction-control and session-`SET` noise is filtered out.
An enabled extension whose statistics could not be read is reported as unavailable,
not as an empty workload. The MCP `top_queries` response preserves `enabled` and
adds `available` to distinguish those states; a successful empty workload has
`enabled: true`, `available: true`, and an empty `queries` array.

```
$ pgbot queries "$DATABASE_URL"
  total  share  calls  mean       query
  4h11m  61.0%  812.4k 18.55 ms   SELECT * FROM orders WHERE user_id = $1 AND …
  22m3s  17.8%  1.3k   1.02 s     SELECT count(*) FROM events WHERE created_at …
  15m2s  12.0%  99.8k  9.04 ms    INSERT INTO audit_log (actor, action, …) VAL …
```

`pgbot queries --analyze` explains the five queries with the most time in four steps:
what each costs, what it waits for, the largest step of its plan, and what to do.
Every comment follows from a rule; no AI is involved and no query is executed. Waits
come from the history of `pgbot monitor run`, or from a live sample of a few seconds,
and too few samples are called that. A blocked query gets its root blocker named
instead of an index. `--json` and the MCP tool `analyze_queries` give the same result.

```
$ pgbot queries --analyze "$DATABASE_URL"
The top 5 queries take 83% of all execution time.

1. SELECT id, status FROM orders WHERE customer_id = $1
  load   61.0% of the time · 812.4k calls · 29 ms mean
         Both the time per call and the number of calls matter.
  waits  No reported wait 75% · IO 25% (DataFileRead) · 165 samples, live
         It mostly runs without a reported wait: neither locks nor the disk hold it up.
  plan   Seq Scan on public.orders · 86% of the estimated cost · table 36.1 MiB, 300.0K rows ·
         reads 300.0K · returns 14
         It reads the whole table, 300.0K rows, to keep 14.
  fix    Index on public.orders (customer_id): the planner would use it, estimated cost 99% lower.
         CREATE INDEX CONCURRENTLY orders_customer_id_idx ON public.orders (customer_id);
```

**`pgbot vacuum`** — autovacuum health per table: dead tuples, dead-tuple ratio,
when autovacuum last ran, and a computed `due?` — whether the table's dead tuples
have passed Postgres' default autovacuum trigger (`50 + 20%` of live rows). Rising
dead tuples with `due? yes` and no recent run is autovacuum falling behind, the
early signal for bloat and, eventually, wraparound risk.

```
$ pgbot vacuum "$DATABASE_URL"
  table               live   dead   dead%  last autovacuum  due?
  public.demo_events  42.9k  33.8k  44.1%  4m ago           yes
  public.churny       5.0k   10.0k  66.7%  never            yes
```

**`pgbot tables`** — the largest tables by total size (heap + indexes + TOAST),
each with row count, dead-tuple ratio, and sequential-vs-index scan counts. It's
storage accounting *and* a missing-index radar: a large table with heavy `seq
scans` and few `idx scans` is a likely index candidate.

```
$ pgbot tables "$DATABASE_URL"
  size      rows   dead%  seq scans  idx scans  table
  38.7 GiB  19.7M  8.3%   1.5k       112.3M     public.performance_events
  20.0 GiB  1.3M   10.8%  2.5M       121.6M     public.events        ← 2.5M seq scans
  7.1 GiB   5.6M   0.0%   5.0k       46.6M      public.log_entries
```

**`pgbot ask "why is it slow?"`** — a plain-language reading of the *same*
deterministic findings. It leads with the lock contention and refuses to
recommend dropping the indexes because replication is active — the caveat is
carried into the advice, not lost.

![pgbot ask — an AI reading of pgbot's findings, with caveats carried](docs/img/ask.png)

</details>

<a name="sql-explain"></a>
<details>
<summary><b><code>sql explain</code></b> — read a query plan in plain English</summary>

```sh
pgbot sql explain "SELECT c.name, count(*) FROM orders o JOIN customers c ON c.id = o.customer_id
                   WHERE o.status = $1 GROUP BY c.name ORDER BY 2 DESC"
cat slow.sql | pgbot sql explain            # the query on stdin
pgbot sql explain "$DATABASE_URL" "SELECT …" # connection first, then the query
```

`pgbot sql explain` runs the **plan-only** form of EXPLAIN for one SELECT —
inside a `READ ONLY` transaction, the query is planned and never executed — and
renders the plan the way you'd want a colleague to read it to you:

```
Query plan  ·  estimates only — the query was planned, not executed
  SELECT c.name, count(*) FROM orders o JOIN customers c ON c.id = o.customer_id …

Sort  cost=562.48..567.48  rows≈2.0K
    sorts about 2.0K rows by (count(*)) DESC
  └─ Aggregate (hashed)  cost=432.82..452.82  rows≈2.0K
         groups by c.name using a hash table; expects about 2.0K rows
       └─ Hash Join (inner)  cost=135.96..399.49  rows≈6.7K
              inner join: builds a hash table from one side and probes it with the other
              Hash Cond: (o.customer_id = c.id)
            ├─ Bitmap Heap Scan on orders (as o)  cost=79.96..325.96  rows≈6.7K
            │      fetches the pages of orders marked in a bitmap by the index scan below
            │      Filter: (amount > '0'::numeric)
            │    └─ Bitmap Index Scan using orders_status_idx  cost=0.00..78.29  rows≈6.7K
            │           Index Cond: (status = $1)
            └─ Hash  cost=31.00..31.00  rows≈2.0K
                 └─ Seq Scan on customers (as c)  cost=0.00..31.00  rows≈2.0K
                        reads every row of customers, planner expects about 2.0K rows

What stands out
  · The scan via orders_status_idx on orders applies (amount > '0'::numeric) after the
    index lookup, so some rows are fetched and then discarded. …

Costs and row counts are the planner's estimates, not measurements.
Planned as a generic plan: parameter values ($1, …) were unknown …
```

Each node gets one plain-English line; **What stands out** lists the shapes
worth a look — a sequential scan the planner expects to return many rows, a
nested loop that repeats a scan per outer row, a sort an index could avoid, a
filter applied after an index lookup — all derived from the planner's estimates,
offline, with no model involved. `pgbot SQL EXPLAIN …` works too (command names
are case-insensitive).

- On PostgreSQL 16+ the plan is generic (`EXPLAIN (GENERIC_PLAN)`), so `$1`-style
  placeholders need no values; older servers plan queries with literal values.
- Only a **single plain SELECT** is accepted — no writes, no `WITH`, no multiple
  statements (exit 64 otherwise). pgbot never uses the executing form of EXPLAIN.
- A query that calls one of your own functions with constant arguments is refused:
  [planning alone would run it](SECURITY.md#planning-can-run-functions). On PostgreSQL 16+
  you can write `$1` in place of the constant.
- `--json` prints the raw `EXPLAIN (FORMAT JSON)` output; it cannot be combined
  with `--ai` (exit 64).
- `--ai` appends a model's prose reading of the same rendered plan, behind the
  disclosure prompt below. Unlike the findings, **your SQL text can carry literal
  values**, so the prompt names exactly what is sent: the query and its plan.

</details>

<a name="advise"></a>
<details>
<summary><b><code>advise</code></b> — index suggestions the planner validates (hypopg)</summary>

`pgbot advise` finds missing indexes without guessing. It reads the slowest
queries from `pg_stat_statements`, derives candidate indexes from the planner's
own sequential-scan filters (deterministically, in Go — never an LLM), and then
**validates each one**: it creates the index *hypothetically* with
[hypopg](https://github.com/HypoPG/hypopg), re-plans the query, and only reports
it if the planner actually switches to it and the estimated cost drops.

```
$ pgbot advise "$DATABASE_URL"
index advisor · app · postgres 17 · hypopg validation — nothing was built

1 validated recommendation(s):

⚑ public.orders
  CREATE INDEX ON public.orders (customer_id, status);
  helps: SELECT count(*) FROM orders WHERE customer_id = $1 AND status = $2
         60 calls · 68% of DB time
  planner confirmed: cost 4653 → 4.1 (−99.9%)
  ↳ nothing was created. Review, then build off-peak: add CONCURRENTLY.
```

Nothing is ever built — the hypothetical indexes live in backend memory and are
discarded. Everything runs in a READ ONLY transaction; pgbot only *plans* your
query (`EXPLAIN (GENERIC_PLAN)`), it never executes it and never uses the
executing form of EXPLAIN. A query for which
[planning alone would run one of your functions](SECURITY.md#planning-can-run-functions)
is left out and named in `not_planned`. Requires **hypopg**, **pg_stat_statements**, and
**PostgreSQL 16+**; when any is missing it prints exactly what to enable and does
nothing else. `--json` gives structured recommendations for agents (also exposed
as the MCP `suggest_indexes` tool).

Planning a query needs `SELECT` on its tables, which a role with only
`pg_monitor` does not have. `advise` then says how many queries it could not
check, their share of SELECT time and why (`not_planned` in `--json`); it never
reads that silence as good news. Granting `SELECT` also lets the role read those
rows, so decide it table by table. Without a grant, `pgbot advise --kind index`
proposes indexes from workload statistics, labelled `workload_evidence`; have one
tested on a separate copy before you build it.

> **Local Docker gotcha:** with a database in Docker Desktop, connect via
> `127.0.0.1`, not `localhost`. `localhost` resolves to IPv6 (`::1`) first, which
> Docker Desktop doesn't forward, so the connect stalls for ~10s before falling
> back to IPv4. Managed hosts (RDS, Supabase, Neon…) aren't affected.

The baseline store lives at `$XDG_STATE_HOME/pgbot/baselines.db` (7 days at full
resolution, hourly rollups to 90 days, 100 MB cap). It's yours — inspect and
delete it with `pgbot baselines`.

</details>

<a name="advise-kind"></a>
<details>
<summary><b><code>advise --kind</code></b> — index, query, vacuum and plan advice, with the evidence</summary>

```
$ pgbot advise --kind all "$DATABASE_URL"
● Index on public.orders (customer_id, created_at DESC): the planner would use it, estimated cost
  100% lower
  adv_8e965ae7d12cf4ce · index.missing · checked by the planner, not measured · confidence 60% · new
    planner cost: 2662.33 cost units → 12.5 cost units (estimate)
    index size: 23.2 MiB (estimate)
  sql       CREATE INDEX CONCURRENTLY orders_customer_id_created_at_idx ON public.orders (customer_id, created_at DESC);
  risk      every insert and every non-HOT update must also maintain it, beside the 3 index(es) …
  undo      DROP INDEX CONCURRENTLY IF EXISTS public.orders_customer_id_created_at_idx;
```

- **index**: missing, duplicate, overlapping, invalid and little-used indexes, and
  foreign keys without one. With hypopg the planner checks a proposal
  (`planner_validated`). Without it the proposal rests on statistics
  (`workload_evidence`) and says so. An index behind a constraint is never proposed
  for removal, and none is called unused before 7 days of counters.
- **query**: compares the recent period (`--since`, 15 minutes by default) with the
  one before it, from the [`monitor run`](docs/monitor-run.md) history or else from
  stored inspect runs, and says which. It separates slower calls from more calls,
  rows, I/O, spills and lock waits, links the plans captured on both sides, and
  names the reason when a comparison is weak.
- **vacuum**: applies PostgreSQL's own trigger rules, with per-table settings and
  the PostgreSQL 18 cap, and names what holds cleanup back. Dead rows are an
  estimate, not a measure of bloat.
- **plan**: reads the plans you imported with `pgbot plan import`.

Everything that could not be checked is listed with the missing privilege or
extension. Recommendations keep one id across runs: `pgbot advise list`,
`show <id>`, `dismiss <id> --reason "…"`, `reopen <id>`. `--no-store` runs without
any history. pgbot never runs the SQL it prints.

</details>

<a name="plans-and-workbooks"></a>
<details>
<summary><b><code>plan</code>, <code>workbook</code>, <code>verify</code>, <code>prompt</code></b> — from a slow query to a reviewed change</summary>

```sh
pgbot plan import before.json --query-id 4711   # EXPLAIN (FORMAT JSON) output or an auto_explain record
pgbot plan diff plan_e2ea… plan_b98d…            # structure changed, only the time changed, or not enough evidence

pgbot workbook create orders.json --title "Order lookup" --query-id 4711
pgbot workbook add-variant orders.json baseline --median-ms 34 --stddev-ms 2 --runs 20
pgbot workbook add-variant orders.json index --median-ms 3 --stddev-ms 0.3 --runs 20 \
  --correctness equivalent --correctness-basis "same rows on 1000 samples"
pgbot workbook compare orders.json

pgbot prompt adv_8e96…                           # evidence, gaps, acceptance tests, rollback; no AI involved
pgbot verify request adv_8e96… --target-alias shop --reviewed-by dana --out request.json
pgbot verify result result.json --request request.json
```

Constants, parameter values and comments are removed from a plan before it is
stored. A workbook variant that returns other rows never wins, however fast, and one
nobody checked is not a winner. Neither is one whose lead is within the variation of
its runs: without `--stddev-ms` on both sides, or with fewer than 5 runs, the answer
is "not decided". `verify` moves files only: a separate runner tests the
change on copies, and pgbot refuses a result that was edited, is incomplete or
answers another request. Its exit code is 0 for pass, 2 for fail, 1 for anything
undecided and 3 for a refused file. None of these commands connects to a database.

</details>

<a name="diff"></a>
<details>
<summary><b><code>diff</code></b> — what changed since last time</summary>

`pgbot diff [--since 24h]` compares the two most relevant baseline snapshots from
the local store — no connection needed. It's honest about what it compared:

```
$ pgbot diff --since 24h
diff · prod · a1b2c3d4e5f6
2026-08-16 09:00 → 2026-08-17 16:00  ·  31h elapsed
note: you asked for ~24h back, but the nearest older snapshot is 31h back — comparing that.
```

It prints the interval it *actually* used (the nearest snapshot to `--since`, not
a silent substitution), warns up front when a **stats reset** or
**pg_stat_statements eviction** between the snapshots makes specific deltas
untrustworthy, and refuses to compare two different databases (pass
`--fingerprint` when the store holds more than one).

</details>

<a name="why"></a>
<details>
<summary><b><code>why --duration</code></b> — live diagnosis: executing, or waiting?</summary>

```sh
pgbot why --duration 10s          # sample the live database, then diagnose
```

`why` stays fully offline by default. With `--duration` it also runs a wait
study (the same engine as `pgbot waits`) and classifies the result through a
deterministic, first-match cause table: **transaction lock contention** (only
with a sustained, named blocker), **storage/WAL wait** (IO alone never claims
a missing index), **client/application wait** (explicitly not a PostgreSQL
problem), **busy without a reported wait** (usually computing, but the CPU is not measured), **not significant** (waits on
near-zero activity are noise), or **insufficient evidence** — refusing to
conclude beats a confident guess. When the local store holds wait history, a
labeled ratio corroborates: *"Lock waits 8× vs the previous 24h."* Shares are
sampled; the only exact numbers are ages read from the server.

</details>

<a name="erd"></a>
<details>
<summary><b><code>erd</code></b> — the schema as a diagram, in your terminal</summary>

```sh
pgbot erd                # box-drawn tables + a crow's-foot relationship forest
pgbot erd --schema app   # one schema only
pgbot erd --layout row   # left-to-right, dashed ascii edges
pgbot erd --mermaid      # erDiagram text — pasteable into GitHub or mermaid.live
pgbot erd --html > schema.html   # self-contained interactive SVG: pan, zoom, share
```

Structure only — tables, columns, keys, foreign-key edges from `pg_catalog` —
never data, and the connection string never leaves your machine (unlike
paste-your-DSN diagram websites). Needs nothing beyond CONNECT. The `--html`
file is fully self-contained — inline SVG and inline script, zero external
requests — so the schema never leaves the file either.

</details>

<a name="waits"></a>
<details>
<summary><b><code>waits</code></b> — where database time goes (experimental)</summary>

```sh
pgbot waits                         # sample 10s: wait classes, top events, blockers
pgbot waits --duration 30s --group query
pgbot waits --pid 18442             # one backend's story
pgbot waits --json                  # versioned pgbot-waits document (scrubbed)
```

Samples `pg_stat_activity` at 10 Hz and the lock graph (`pg_blocking_pids`)
at 1 Hz for a bounded window — no extension, no eBPF, no daemon, plain
`pg_monitor`. Reports average active sessions, DB time by wait class, top wait
events, waiting sessions, and **blockers with evidence**: a holder is named
only when seen across several lock snapshots (one glimpse is listed as
transient, never blamed). Active time without a wait event is shown as "No reported wait"; the CPU
is not measured (in `--json` its type is still `CPU`). Every share is labeled *sampled* — the only exact
numbers are ages read from the server — and lock contention is explicitly
called out as *not* evidence of a missing index. Aggregated wait counts fold
into the local baseline store (`--no-store` skips), so `diff` and `why` gain
wait history over time.

</details>

<a name="logs"></a>
<details>
<summary><b><code>logs</code></b> — the server log, over SQL (experimental)</summary>

```sh
pgbot logs               # the newest 100 entries, typed: query / info / warn / error
pgbot logs --last 20     # fewer (or more)
pgbot logs --live        # keep following — Ctrl+C to stop (--follow / -f works too)
pgbot logs --level warn,error --json   # scrubbed NDJSON for scripts and agents
```

No agent and no file access: pgbot reads the server's own logfile through
`pg_current_logfile()` and `pg_read_binary_file()`, whichever format it writes
(jsonlog, csvlog, or stderr with any `log_line_prefix`), and follows rotation.
pgbot's own footprint — its probe, its polling reads — is filtered out of the
stream, so a live tail never reads its own reads, and `--last 100` means 100
entries of *your* activity. The human output shows log lines verbatim; `--json`
passes every message through the same literal scrubber as the rest of pgbot.

Reading log content is the one thing `pg_monitor` cannot do, so this command
needs a single extra grant, printed exactly when it's missing:

```sql
GRANT EXECUTE ON FUNCTION pg_read_binary_file(text, bigint, bigint, boolean) TO pgbot_ro;
```

Before PostgreSQL 17, `pg_monitor` may not call `pg_current_logfile()` either;
pgbot then prints all the grants it needs.

(`pgbot init` includes it commented out; `pgbot init --logs` emits it active.)

A server without a log collector (`logging_collector=off` — the Docker image
default) has no file to read; pgbot says so and points you at `docker logs`.
Managed providers that keep logs behind their own APIs (Neon, Supabase) are out
of reach over SQL — that's their boundary, not a pgbot flag away.

> **Whole cluster:** `pgbot inspect "$DATABASE_URL" --all-databases` inspects every
> connectable database on the server. Cluster-wide findings (settings, replication,
> archiving, wraparound) are reported once; per-database findings appear per
> database. Serial by default (`--parallel N` to fan out).

</details>

<a name="pgbot-monitor--macos-notifications"></a>
<details>
<summary><b>PgBot Monitor</b> — scheduled checks with native macOS notifications</summary>

One command turns pgbot into a personal health assistant for one database:

```
pgbot monitor
```

It walks you through setup — pick up `$DATABASE_URL` (or paste a URL, input
hidden), choose how often to check, choose what's worth a notification — then
checks on a schedule and tells you in Notification Center when something
changes. No daemon, no cloud, no account, no API key, nothing installed in your
database.

```
🐘 PgBot Monitor
─────────────────────────────────
✓ Database connection found
  Host            db.example.com
  Database        production
Use this database? [Y/n]
✓ Connected successfully!   PostgreSQL 18.1 · Read-only sessions · pg_monitor ✓

How often should I check your database?
    1. Every hour
    2. Every 6 hours
  ❯ 3. Every day (Recommended)
    4. Every week
…
🐘 PgBot is watching your Postgres!
Health score: 98/100 · Next check: Tomorrow at 9:00 AM
You can safely close this terminal.
```

A notification looks like:

> **⚠️ PgBot · Production needs attention**
> Health 82/100. Connection usage reached 87%. Queries are 3.2× slower.

**What you're told about.** By default (*Important changes only*): a new warning
or critical, a warning that becomes critical, issues that resolve, and the
database becoming unreachable or reachable again — once each, never the same
unchanged problem on every run. *Critical issues only* narrows that to
criticals and connectivity; *Every health check* sends a summary after each
run. Findings are compared by finding id + object, the same identity
`.pgbot.toml` `[[ignore]]` rules use, and suppressed findings never notify. Every
number in a notification comes from the same deterministic findings and health
score `pgbot inspect` prints; a check that couldn't see everything (for example
a role without `pg_monitor`) never claims "healthy".

| Command | |
|---|---|
| `pgbot monitor status` | state, last result, next check, recent activity |
| `pgbot monitor now` | run a check immediately |
| `pgbot monitor test` | send a test notification |
| `pgbot monitor edit` | change database, schedule or notifications |
| `pgbot monitor pause` · `resume` | stop / restart the schedule, keeping settings (`resume` also repairs a moved pgbot binary) |
| `pgbot monitor stop` | remove the schedule; asks whether to delete settings and the saved connection (`--purge` to do so non-interactively) |

**How scheduling works.** Setup installs a per-user launchd LaunchAgent,
`~/Library/LaunchAgents/dev.pgbot.monitor.plist`, which starts
`pgbot monitor _run`; it runs one inspection, compares it with the previous one,
notifies if needed, and exits. Hourly and 6-hourly checks use `StartInterval`;
daily and weekly use `StartCalendarInterval` in your Mac's time zone (9:00 AM
stays 9:00 AM across daylight saving). No `sudo`, no background process between
checks. The schedule points at a durable pgbot path — running from an `npx`
cache is refused with install instructions (`brew install pgrundev/tap/pgbot`
or `npm i -g @pgbot/cli`).

**When your Mac is asleep or off.** Checks only run while the Mac is awake and
you're logged in. A daily or weekly check missed during sleep runs once on
wake; hourly and 6-hourly checks skip the missed interval and continue on the
next one. Nothing runs while the Mac is off or you're logged out. This is a scheduled check-up from your
laptop, **not** 24/7 server monitoring — for paging on production, use a
server-side monitoring system (pgbot's `--format=prometheus` can feed one).

**Enabling notifications.** Banners come from **PgBot** — with the elephant
icon — via a tiny helper app pgbot builds on first use at
`~/Library/Application Support/PgBot/PgBot.app` (an AppleScript applet made with
the tools that ship with macOS; nothing is downloaded). The first banner makes
macOS ask whether PgBot may send notifications: click **Allow**. If
`pgbot monitor test` shows nothing: System Settings → Notifications → PgBot →
Allow Notifications, and check that a Focus mode isn't silencing it. (If the
helper can't be built, pgbot falls back to `osascript`, and banners appear under
**Script Editor** instead.) pgbot can tell that macOS *accepted* a notification,
never that you *saw* it — setup asks you.

**Credentials.** The connection string is stored only in your login Keychain
(service `dev.pgbot.monitor`), with your explicit consent during setup. It is
never written to the plist, config, state, logs or a command line. Non-secret
settings live in `~/Library/Application Support/PgBot/monitor/` (`config.json`,
`state.json`, mode 0600); the log is `~/Library/Logs/PgBot/monitor.log` (kept
small, secrets redacted). `~/.pgpass` and `PGSERVICE` connections keep working:
their file locations are remembered, not their contents. Access stays read-only
— the same role and read-only sessions as `pgbot inspect`.

**Uninstall.** `pgbot monitor stop --purge` removes the LaunchAgent, the
Keychain item, the PgBot.app notifier and the monitor's settings. Your baseline history (used by
`inspect`, `diff`, `why`) is left alone.

</details>

## Agents &amp; AI

<a name="mcp--use-pgbot-as-an-agent-tool"></a>
<details>
<summary><b>MCP server</b> — use pgbot as a read-only agent tool, plus the skill</summary>

`pgbot mcp` speaks the [Model Context Protocol](https://modelcontextprotocol.io)
on stdio, so an AI agent can call pgbot as a read-only tool. It exposes
**deterministic** tools only and lets the *connected model* do the explaining:

- `inspect` — full findings as JSON
- `unused_indexes`, `top_queries`, `vacuum_health` — the CLI's focused views
- `analyze_queries` — the five queries with the most time: load, waits, plan and fix
- `suggest_indexes` — planner-validated index recommendations (hypopg)
- `advise` — the index, query, vacuum and plan advisors, and what they could not check
- `list_advice`, `review_brief` — stored recommendations with their state, and a brief for one,
  or for a finding or an incident
- `list_plans`, `show_plan`, `diff_plans`, `workbook` — plans and optimization evidence
  from the local store. They take ids only, never a file path
- `incidents`, `history`, `fix_outcome` — what `pgbot monitor run` recorded on this machine:
  problems and their causes, load over a time range, and whether a fix helped. No connection
- `evaluate` — judge evidence you already have, by the same rules
- `index_code_correlation` — grades each unused/redundant/invalid index
  (`catalog_proven` / `needs_code_check` / `inconclusive`) and, for the actionable
  ones, the exact identifiers to grep (all case conventions) with the instruction
  to search *filters* (WHERE/JOIN/ORDER BY), never SELECT lists. pgbot never reads
  your repo; it says what to search for. Also `pgbot indexes --correlate [--json]`.
- `record_index_verdict` — store what the repo search found, so a later run over a
  longer window carries strengthening evidence (no DB connection needed)
- `explain_plan` — the planner's plan for a SELECT (plain EXPLAIN, never executed),
  with the same deterministic `observations` that `pgbot sql explain` prints
- `schema_of` — a table's columns/indexes/constraints + row estimate, **no data**
- `compare_to_baseline` — the `diff`, with its interval-honesty and reset caveats
- `why` — the causal chains from stored history (symptom ← mechanism ←
  antecedent), computed offline from the local store; at least four stored snapshots
  are needed to produce the three interval observations required for a sustained change
- `explain_finding` — pgbot's catalogue page for a finding, so the agent explains
  a recommendation in pgbot's words instead of inventing them

Every tool is read-only, returns a stable JSON shape carrying its `exactness`
label, honors `.pgbot.toml` suppression, and never exposes a raw connection
string or query literals to the model. The agent reasons over the same findings
the CLI computes.

In Claude Code it's one line:

```sh
claude mcp add pgbot --env DATABASE_URL="postgres://pgbot_ro:…@host:5432/db?sslmode=require" -- pgbot mcp
```

Or add it to any MCP client's config (Claude Desktop, Cursor, …):

```json
{
  "mcpServers": {
    "pgbot": {
      "command": "pgbot",
      "args": ["mcp"],
      "env": { "DATABASE_URL": "postgres://pgbot_ro@host:5432/db" }
    }
  }
}
```

With `DATABASE_URL` set, the agent calls `inspect` with no arguments; or it can
pass `connection_string` per call to reach several databases. pgbot never writes,
so there's nothing an agent can break through it.

It also exposes a **`diagnose` prompt** (a one-click "inspect and give me a
prioritized diagnosis" workflow) and a **`pgbot://baselines` resource** (the
databases pgbot has local history for) — so tools, prompts, and resources are all
available to the agent.

**Pair it with the skill.** MCP gives the agent the *tools*; the
[`postgres-diagnostics` skill](skills/postgres-diagnostics/SKILL.md) gives it the
*playbook* — respect caveats, never `EXPLAIN ANALYZE`, prioritize by impact,
never write. One command installs it into Claude Code, Cursor, or Codex:

```bash
npx skills add pgrundev/pgbot
```

(or `curl -fsSL https://pgbot.dev/skill | sh` — see [`skills/`](skills/)), and
your agent asks the right pgbot command and reads the results the way pgbot
intends.

</details>

<a name="claude-code-plugin"></a>
<details>
<summary><b>Claude Code plugin</b> — tools, skill and <code>/pg-health</code> · <code>/pg-slow</code> · <code>/pg-indexes</code></summary>

[Claude Code](https://claude.com/claude-code) users can install the tools, the
skill, and the commands in one shot — the repo is its own plugin marketplace:

```bash
claude plugin marketplace add pgrundev/pgbot
claude plugin install pgbot@pgbot
```

That registers the pgbot **MCP tools**, the **`postgres-diagnostics` skill**, and
three slash commands — **`/pg-health`**, **`/pg-slow`**, **`/pg-indexes`** — each
of which carries the pgbot judgment (caveats intact, impact-first, never writes).
The plugin drives the `pgbot` binary, so install that first (`curl -fsSL
https://pgbot.dev/install | sh`); set `DATABASE_URL` or pass a connection string
per call, then ask *"is my Postgres healthy?"*

</details>

<a name="explain--optional-ai-layer"></a>
<details>
<summary><b><code>ask</code> / <code>explain</code> — optional AI layer</b> — OpenAI, Anthropic, Gemini, xAI, Bedrock, local models</summary>

`pgbot explain` runs the exact same read-only inspection, prints the
deterministic report unchanged, then asks a model to **explain and prioritize**
the findings in plain language. The findings are still computed locally in Go —
the model only interprets them, it never invents them, and it's instructed to
carry every caveat into any recommendation. The AI text is printed below a
labeled rule (`🤖 generated by … — verify before acting`); if the model errors
or the key is unset, the deterministic report still stands.

With a remote model, this sends the same PII-free Context shown by
`inspect --json`. Before sending it, pgbot identifies the provider, host, and
model and asks for confirmation. When stdin is not a terminal (CI, a pipe, a
container) there is no one to ask, so pgbot refuses to send unless `--yes` is
given. Local endpoints are identified as local and do not require confirmation.

| Provider | Key | Default model | API |
|---|---|---|---|
| Gemini | `GEMINI_API_KEY` / `GOOGLE_API_KEY` | `gemini-flash-latest` | `generateContent` |
| Anthropic | `ANTHROPIC_API_KEY` | `claude-opus-5` | `/v1/messages` |
| OpenAI | `OPENAI_API_KEY` | `gpt-5.6-terra` | `/chat/completions` |
| xAI | `XAI_API_KEY` / `GROK_API_KEY` | `grok-4.6` | `/responses` |
| Bedrock Mantle | `AWS_BEARER_TOKEN_BEDROCK`, or `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | `openai.gpt-5.6-terra` | Responses (GPT) / Messages (Claude) |

The OpenAI provider also supports compatible services such as OpenRouter,
Requesty, Opper, AI/ML API, Groq, Together, DeepSeek, Mistral, Ollama, vLLM, and LM Studio.
`PGBOT_AI_PROVIDER=requesty` with `REQUESTY_API_KEY` points it at
`https://router.requesty.ai/v1`; set `PGBOT_AI_MODEL` to any Requesty model id
(for example `openai/gpt-4o-mini`), and `PGBOT_AI_BASE_URL` to
`https://router.eu.requesty.ai/v1` to keep requests in the EU.
`PGBOT_AI_PROVIDER=opper` with `OPPER_API_KEY` points it at
`https://api.opper.ai/v3/compat`, an EU-hosted gateway. The default
`gpt-5.6-terra` works there as is; set `PGBOT_AI_MODEL` to any Opper model id
(for example `claude-sonnet-4-6`).
`PGBOT_AI_PROVIDER=aimlapi` with `AIMLAPI_API_KEY` points it at
`https://api.aimlapi.com/v1`. The default `gpt-5.6-terra` works there as is;
set `PGBOT_AI_MODEL` to any AI/ML API chat model id (for example
`anthropic/claude-sonnet-4.6`). This alias only sends to that endpoint: a
`PGBOT_AI_BASE_URL` or `PGBOT_OPENAI_URL` pointing elsewhere is an error.

```
export OPENAI_API_KEY=…
pgbot explain "$DATABASE_URL"
```

Use `PGBOT_AI_PROVIDER` to select a provider explicitly. `PGBOT_AI_MODEL`,
`PGBOT_AI_BASE_URL`, `PGBOT_AI_API_KEY`, and `PGBOT_AI_REASONING_EFFORT`
override its defaults. Existing `PGBOT_GEMINI_MODEL` and `PGBOT_GEMINI_URL`
and `PGBOT_OPENAI_MODEL` and `PGBOT_OPENAI_URL` settings remain supported. Keys
are read only from environment variables.

For AWS Bedrock Mantle, select `bedrock` (or its alias `mantle`) and give pgbot
AWS credentials the same way you give it any other key — through the environment.
No AWS SDK, no config files read, no calls to STS or instance metadata: pgbot
mints Bedrock's bearer token itself from the standard three variables.

```sh
export PGBOT_AI_PROVIDER=bedrock
export AWS_REGION=us-east-1
# a profile, an SSO login, or an assumed role becomes the three variables:
eval "$(aws configure export-credentials --profile your-profile --format env)"
pgbot ask "What needs attention?" "$DATABASE_URL"

# Claude uses the Anthropic Messages API automatically:
export PGBOT_AI_MODEL=anthropic.claude-sonnet-5
pgbot ask "What needs attention?" "$DATABASE_URL"
```

Authentication precedence is `PGBOT_AI_API_KEY`, then `AWS_BEARER_TOKEN_BEDROCK`
(a Bedrock API key from the console), then `AWS_ACCESS_KEY_ID` /
`AWS_SECRET_ACCESS_KEY` (plus `AWS_SESSION_TOKEN` for temporary credentials).
An explicit token is sent as-is. From access keys pgbot mints a fresh bearer
token per request, valid for at most 15 minutes and never past
`AWS_CREDENTIAL_EXPIRATION` when that is set (the export command sets it).
`AWS_PROFILE` on its own does not authenticate — export it as above.

Region precedence is `AWS_REGION`, `AWS_DEFAULT_REGION`, then `us-east-1`. The
default model is `openai.gpt-5.6-terra`. OpenAI GPT models use
`https://bedrock-mantle.<region>.api.aws/openai/v1` and the Responses API, as
documented by
[AWS for OpenAI GPT models](https://aws.amazon.com/blogs/machine-learning/get-started-with-openai-gpt-5-6-sol-terra-and-luna-on-amazon-bedrock/);
models beginning with `anthropic.` use
`https://bedrock-mantle.<region>.api.aws/anthropic` and the Messages API. Set
`PGBOT_AI_MODEL` to the exact Bedrock model ID available to your account and
region, including for GPT-6 models. `PGBOT_AI_BASE_URL` overrides the base URL,
without the final `/responses` or `/v1/messages`. Access keys are only ever sent
to the Mantle HTTPS host for the configured region, and Bedrock requests never
follow redirects.

Responses requests set `store=false`, omit sampling temperature for GPT-5/6
reasoning models, and allow at least 32,000 output tokens (including hidden
reasoning). `PGBOT_AI_REASONING_EFFORT` is optional for Responses; when unset,
the service chooses its default. Claude keeps the existing Messages request
shape. Neither protocol retries inference automatically.

**Exit codes** (a stable contract for CI): `0` clean · `1` warnings · `2` critical
findings · `3` connection/execution failure · `64` usage error (bad flags/args).
Suppressed findings never contribute to the exit code.

</details>

## Automate

<a name="ci-integration"></a>
<details>
<summary><b>CI integration</b> — <code>--fail-on</code>, SARIF, JUnit</summary>

pgbot is built to run in a pipeline. `--fail-on` decouples the exit code from the
default severity map, and `--format` emits machine-readable reports:

```bash
pgbot inspect "$DATABASE_URL" --fail-on=critical --format=sarif > pgbot.sarif
```

`--format=sarif` produces [SARIF 2.1.0](https://sarifweb.azurewebsites.net/);
upload it with `github/codeql-action/upload-sarif` and every finding lands in your
repo's **Security** tab, linked to its catalogue page. `--format=junit` feeds
Jenkins/GitLab test panes. GitHub wants every alert to point to a file: that is
`.pgbot.toml` at the root of the repository, or the one you name with
`--sarif-file db/schema.sql`. Keep it the same, since another file makes another alert. Suppressed findings stay visible (a SARIF suppression /
a JUnit `skipped`) and never affect the exit code.

</details>

<a name="github-action"></a>
<details>
<summary><b>GitHub Action</b> — <code>pgrundev/pgbot@v1</code></summary>

```yaml
- uses: pgrundev/pgbot@v1
  with:
    dsn: ${{ secrets.PGBOT_DSN }}
    fail-on: critical
```

That runs the check and uploads SARIF to the Security tab. **The DSN must be a
`pg_monitor` role with no data access — never a superuser.** Create one:

```sql
CREATE ROLE pgbot_ci LOGIN PASSWORD '…';
GRANT pg_monitor TO pgbot_ci;
GRANT CONNECT ON DATABASE yourdb TO pgbot_ci;
```

`pg_monitor` grants read access to the statistics views pgbot needs and nothing
else — no table data. The job that uploads SARIF needs `security-events: write`.

</details>

<a name="reviewing-a-migration-pr-schema-profile--fail-on-new"></a>
<details>
<summary><b>Reviewing a migration PR</b> — <code>--profile=schema</code> + <code>--fail-on-new</code></summary>

An empty CI database has never been queried, so the full profile fires
`unused_indexes` and `stale_statistics` on everything and buries the one change
that matters. `--profile=schema` runs only the findings derivable from the catalog
(invalid/redundant indexes, unindexed FKs, a narrow `int4`/`serial` identity
column, autovacuum disabled on a table) — valid on an empty, freshly-migrated
database. Pair it with `--fail-on-new` so the check fails **only on what the PR
introduced**, not pre-existing findings:

```yaml
# .github/workflows/pr.yml — runs on every pull request
- run: |                      # 1. base branch, migrated → base report
    git checkout ${{ github.base_ref }} && ./migrate.sh
- uses: pgrundev/pgbot@v1
  with: { dsn: "${{ env.CI_DSN }}", profile: schema, format: json }
- run: mv pgbot-report.json base.json
- run: |                      # 2. PR branch, migrated
    git checkout ${{ github.sha }} && ./migrate.sh
- uses: pgrundev/pgbot@v1     # fails only on findings new vs base
  with: { dsn: "${{ env.CI_DSN }}", profile: schema, base-report: base.json, fail-on: warn }
```

(Or skip step 1 and download a `base.json` artifact your `main` CI already
produced.) This is deliberately **quiet when correct** — no PR comment, SARIF
annotations for new findings only, and the exit code carries the verdict. A check
that speaks on every PR is a check nobody reads.

The two profiles answer different questions and you want both: the schema check on
`pull_request` above, and the **full profile against production on a schedule** —

```yaml
# .github/workflows/nightly.yml
on: { schedule: [{ cron: "0 7 * * *" }] }
# ... uses: pgrundev/pgbot@v1 with a read-only DSN to the production replica
```

— which sees backups, replication, bloat, and wraparound that a schema check
never can. A clean `--profile=schema` report says nothing about a running
database's health; its own header says so.

</details>

<a name="prometheus"></a>
<details>
<summary><b>Prometheus</b> — node_exporter textfile output</summary>

`--format=prometheus` writes the [node_exporter textfile
format](https://github.com/prometheus/node_exporter#textfile-collector): every
finding as a `pgbot_finding{id,severity,dimension,object}` series plus the gauges
behind them (`pgbot_cache_hit_ratio`, `pgbot_xid_age`, `pgbot_connections_used`,
`pgbot_replica_lag_seconds`, …), so an alert can fire on a trend before a finding
crosses its threshold. Suppressed findings are exported with `suppressed="true"`,
not dropped — a muted config stays visible in your metrics.

pgbot has **no daemon** — that is deliberate. Point it at a textfile collector on a
cron or systemd timer:

```bash
pgbot inspect "$DATABASE_URL" --format=prometheus > /var/lib/node_exporter/pgbot.prom.$$
mv /var/lib/node_exporter/pgbot.prom.$$ /var/lib/node_exporter/pgbot.prom   # atomic
```

Under `--all-databases`, each database's series carry a `database="…"` label;
under `--all-instances`, `instance="…"` and `role="writer|reader"` as well.

</details>

<a name="configuration--suppression"></a>
<details>
<summary><b>Configuration &amp; suppression</b> — <code>.pgbot.toml</code> thresholds, severities, <code>[[ignore]]</code></summary>

An optional `.pgbot.toml` (committed to your repo) overrides thresholds, remaps a
finding's severity, and suppresses specific findings so noise never trains people
to ignore the severity column:

```toml
schema = 1
[severity]
checksums_disabled = "info"        # can't change it on this managed provider
[[ignore]]
finding = "unused_indexes"
object  = "public.idx_legacy_*"    # glob; omit to mute the whole finding
reason  = "backs the quarterly export"
expires = "2026-12-31"
```

Suppression is always **visible** — suppressed findings stay in `--json` (with
`suppressed`/`suppression_reason`), never affect the exit code, and a suppressed
**critical still renders** (a config must not hide `checksum_failures`). pgbot
refuses to read any credential-shaped key from the file, flags rules that have
gone stale, and ships `pgbot config check` / `explain` / `init`. Full contract —
including the per-finding object-identity table — in
[`docs/configuration.md`](docs/configuration.md).

</details>

## Reference

<a name="the---json-contract"></a>
<details>
<summary><b>The <code>--json</code> contract</b> — versioned, PII-free, JSON Schema in <code>schema/</code></summary>

> **Status: beta.** The `--json` contract is versioned (currently `1.8.0`, JSON
> Schema published in [`schema/`](schema/)) and breaking changes to it are
> treated as breaking changes to the tool. The human-readable report is **not**
> a stable interface — parse `--json`, not the terminal output.

`--json` (and `--format=json`) is the interface to build on — a versioned,
PII-free document (`schema_version`, currently `1.8.0`) whose machine-checkable
JSON Schema is published in [`schema/`](schema/). Every section carries an
`exactness` label — `sampled`, `cumulative`, `scraped`, or `unavailable` — so a
consumer never mistakes a cumulative total for a live rate.

`health_score` is the grade every surface shows. `score` is 100 minus 10 for each open
critical finding, 3 for a warning and 1 for a note, never below 0. A warning with a
confidence under 0.5 ("possible") costs 1, and suppressed findings cost nothing. The
points are the same in `categories`, each with the ids of the findings that cost them:

| Category | Weight | What is wrong there |
|---|---|---|
| `performance` | 0.30 | statements are slower than they need to be, or wait |
| `reliability` | 0.25 | data can get lost, or the database or a copy can stop |
| `capacity` | 0.20 | something with a limit is running out: connections, ids, sequences, memory, disk |
| `security` | 0.15 | somebody can reach what they should not |
| `indexing` | 0.10 | indexes are missing, broken or of no use |

Every finding belongs to exactly one ([reference](docs/reference.md#findings)). The weight says how
much of `coverage` the category is; a finding costs the same everywhere. `other_findings` holds
only ids that this version does not know, from a document of another version.

`state` is `healthy` from 90, `good` from 75, `needs_attention` from 50, else `critical`.
An open critical finding makes it `critical` whatever the number is. What was not visible
is in `gaps`, and its category has `score: null`: that is not healthy, it is not known.
With gaps the state is at most `good`; with less than 60% of `coverage` it is `unknown`
unless there is a problem; and when neither the counters nor the sessions could be read
there is no score. The same evidence always gives the same score.

A finding's `fix` is its SQL, only where the catalog says exactly which statement it is
(today `fk_unindexed` and `index_invalid`): `sql` with one statement per line, `risk`
(`low` or `medium`) and `notes` to read first. PGBot never runs it. Without `fix`, the
`remediation` says in words what to do.

`outlook` says where the trends of earlier runs lead: the days until a sequence runs out,
the database size in 30 and 90 days, connections that only rise, and the used share of
the transaction-id limits. A part without enough history is absent.

Versioning policy: additive fields bump the minor version and are not breaking —
a `1.7.0` consumer parses `1.8.0` output unchanged; breaking changes to the
contract are treated as breaking changes to the tool. Ignore fields you do not know:
each schema file describes exactly its own version, so a strict validator needs the
one named in the document. `pgbot advise --json` has
its own schema
([`schema/pgbot-advise-1.1.0.json`](schema/pgbot-advise-1.1.0.json)).

The other documents have their own versions. A newer minor version is read; another
major version is refused.

| Document | Schema |
|---|---|
| standard input of `analyze --stdin` | [`pgbot-analyze-input-1.1.0.json`](schema/pgbot-analyze-input-1.1.0.json) |
| output of `analyze` and `advise --kind … --json` | [`pgbot-analysis-1.1.0.json`](schema/pgbot-analysis-1.1.0.json) |
| sanitized plan | [`pgbot-plan-1.0.0.json`](schema/pgbot-plan-1.0.0.json) |
| workbook | [`pgbot-workbook-1.0.0.json`](schema/pgbot-workbook-1.0.0.json) |
| verify request and result | [`request`](schema/pgbot-verify-request-1.0.0.json) · [`result`](schema/pgbot-verify-result-1.0.0.json) |

`analyze` runs the code behind `inspect`, `advise --kind` and MCP, so a program that
already holds a snapshot gets the same answer without a connection:

```sh
pgbot inspect --json --no-store "$DATABASE_URL" |
  jq '{analyze_schema_version: "1.0.0", snapshot: .}' | pgbot analyze --stdin
```

It cannot ask the planner, and it reads no `.pgbot.toml`: a finding that is
suppressed as a whole in the snapshot stays suppressed, thresholds and rules for single
objects do not apply. `history` in the input holds earlier measurements for the outlook. A document it cannot read ends with exit code 64.

</details>

<a name="the-findings-catalogue"></a>
<details>
<summary><b>Findings catalogue</b> — a reference page for every finding</summary>

Every finding pgbot emits has a reference page — what it observed, why it matters,
a **read-only query to verify it yourself**, how to fix it, when to ignore it (with
a pasteable `[[ignore]]` block), and what pgbot cannot see. Browse them by symptom
in [`docs/findings/`](docs/findings/README.md), or read one offline straight from
the binary:

```
pgbot explain-finding low_hot_update_ratio
```

Every line of a report tells you its id, so `pgbot explain-finding <id>` always
has the page.

</details>

<a name="what-it-collects"></a>
<details>
<summary><b>What it collects</b></summary>

All from SQL — connections, cache-hit ratio, TPS and rollback ratio, WAL and IO
rates, checkpoints, locks and blocking chains, replication lag, replication-slot
WAL retention and logical-subscription health, top queries
(`pg_stat_statements`), table/index sizes, dead tuples and vacuum activity,
unused and missing indexes, non-default settings, collation version drift
(PG15+), and published tables with no replica identity. Counters
(`pg_stat_database`, `pg_stat_wal`, IO) are **double-sampled** to produce live
rates; the rest are point-in-time reads trended against the baseline.

</details>

<a name="version-support"></a>
<details>
<summary><b>Version support</b> — PostgreSQL versions, fallbacks, managed providers</summary>

Collectors degrade rather than fail when a capability is absent:

| Feature | From | Fallback |
|---|---|---|
| `pg_stat_wal` (WAL rates) | PG 14 | section marked unavailable |
| `pg_stat_io` (buffers written) | PG 16 | `pg_stat_bgwriter` |
| `pg_stat_checkpointer` | PG 17 | `pg_stat_bgwriter` |
| `pg_stat_lock` (lock waits since the last reset, `locks.totals`) | PG 19 | marked unavailable |
| `stats_fetch_consistency` | PG 15 | separate per-sample transactions |
| `pg_stat_statements` | extension | queries section unavailable + install hint |

#### Supported versions

| Tier | Versions | In CI |
|---|---|---|
| **Supported** | PostgreSQL 16, 17, 18, 19 | every PR + push |
| **Best-effort** | PostgreSQL 14, 15 | every PR + push |
| Unsupported | PostgreSQL 13 and older | — (13 is [end-of-life](https://www.postgresql.org/support/versioning/)) |

New features may target 16+ without a backward path. Everything degrades rather
than errors on an older or capability-limited server (see the table above).

#### Managed providers

pgbot detects the platform (RDS, Aurora, Cloud SQL, Azure Flexible Server,
Supabase, Neon) and prints the provider-specific steps to enable
`pg_stat_statements` when it's missing. Supabase (`:6543`) and Neon (`-pooler`)
default to a pooled endpoint, which pgbot notes without degrading its rates;
Neon's scale-to-zero discards stats, which pgbot handles as a cold window. Full
per-provider notes and the live-verification checklist are in
[`docs/providers.md`](docs/providers.md).

</details>

<a name="environment-reference"></a>
<details>
<summary><b>Environment variables</b></summary>

| Variable | Purpose |
|---|---|
| `DATABASE_URL` / `PGBOT_DATABASE_URL` / `PGSERVICE` | Connection used when no connection string is passed (checked in that order, after the argument). `PGSERVICE` picks a `[section]` from your [connection service file](https://www.postgresql.org/docs/current/libpq-pgservice.html) (`PGSERVICEFILE`, or the libpq default path). |
| `NO_COLOR` | Disables ANSI output (as does a non-TTY, or `--no-color`). |
| `XDG_STATE_HOME` | Where the baseline store lives; defaults to `~/.local/state`. |
| `PGBOT_SSH_TUNNEL` | SSH jump host used when `--ssh-tunnel` isn't passed (`[user@]host[:port]`, or a `~/.ssh/config` alias). |
| `PGBOT_CONFIG` | Path to `.pgbot.toml` (otherwise discovered from cwd upward, then `$XDG_CONFIG_HOME`). |
| `OPENAI_API_KEY` / `OPENROUTER_API_KEY` | Enables `ask` / `explain` via OpenAI or OpenRouter. Keys are never accepted as flags. |
| `REQUESTY_API_KEY` | Enables `ask` / `explain` via [Requesty](https://docs.requesty.ai) with `PGBOT_AI_PROVIDER=requesty` (never auto-detected). |
| `OPPER_API_KEY` | Enables `ask` / `explain` via [Opper](https://docs.opper.ai) with `PGBOT_AI_PROVIDER=opper` (never auto-detected). |
| `AIMLAPI_API_KEY` | Enables `ask` / `explain` via [AI/ML API](https://docs.aimlapi.com) with `PGBOT_AI_PROVIDER=aimlapi` (never auto-detected). |
| `GEMINI_API_KEY` / `GOOGLE_API_KEY` | Enables `ask` / `explain` via Google Gemini. |
| `ANTHROPIC_API_KEY` | Enables `ask` / `explain` via Anthropic. |
| `XAI_API_KEY` / `GROK_API_KEY` | Enables `ask` / `explain` via xAI. |
| `AWS_BEARER_TOKEN_BEDROCK`, or `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `AWS_SESSION_TOKEN` | Enables `ask` / `explain` via AWS Bedrock Mantle with `PGBOT_AI_PROVIDER=bedrock` (never auto-detected). `AWS_REGION` picks the endpoint; `AWS_CREDENTIAL_EXPIRATION` bounds the minted token. |
| `PGBOT_AI_PROVIDER` | `gemini`, `anthropic`, `openai`, `xai`, or `bedrock` (alias `mantle`) — picks one when several keys are set (auto-detection tries OpenAI first). |
| `PGBOT_AI_MODEL` / `PGBOT_AI_BASE_URL` / `PGBOT_AI_API_KEY` | Model, endpoint, and key override for whichever provider is selected; the way to reach an OpenAI-compatible service (OpenRouter, Groq, Ollama, vLLM, …). |
| `PGBOT_AI_REASONING_EFFORT` | `none`, `low`, `medium`, `high`, `xhigh`, or `max` for reasoning models (OpenAI's default here is `xhigh`). |
| `PGBOT_OPENAI_MODEL` / `PGBOT_OPENAI_URL` | Still honored: OpenAI-scoped model/endpoint override. |
| `PGBOT_GEMINI_MODEL` / `PGBOT_GEMINI_URL` | Still honored: Gemini-scoped model/endpoint override. |
| `PGBOT_REQUIRE_SIGNATURE` | `install.sh` only: hard-fail unless the cosign signature verifies. |

</details>

<a name="serverless-postgres-neon-scale-to-zero"></a>
<details>
<summary><b>Serverless Postgres</b> — Neon and scale-to-zero</summary>

Scale-to-zero databases (Neon, Databricks Lakebase, and similar) **discard
in-memory statistics when the compute suspends** — by default after ~5 minutes
idle. After each wake, `pg_stat_statements` history, cache-hit counters and
index-scan counts all start again from zero.

pgbot detects this and **degrades rather than lies**:

- If the statistics were reset (or the server restarted) since the last run, the
  entire `deltas` section is suppressed with a reason — a counter going from 40M
  to 12k is a wake, not a −99.97% change.
- On a cold window (younger than 15 minutes), counter-based findings — unused
  indexes, cache-hit, sequential-scan-heavy — are suppressed, because they'd be
  meaningless or actively dangerous. Gauges (blocking chains, idle-in-transaction,
  replication lag, invalid indexes) are valid immediately and still reported.
- The report header states the window age plainly.

If you want continuous history, disable scale-to-zero or raise the suspend
timeout so the statistics survive between runs.

</details>

<a name="privacy"></a>
<details>
<summary><b>Privacy</b> — nothing leaves the machine unless you ask</summary>

Nothing leaves the machine unless you ask for it: every command except the AI
layer is entirely local. The only commands that make an outbound call are `pgbot
explain` and `pgbot ask`, which send the same PII-free Context to your configured
model — Gemini, Anthropic, OpenAI, xAI, AWS Bedrock Mantle, or an
OpenAI-compatible endpoint — and say so, naming the provider, host, and model,
with a confirmation prompt. Bedrock's token is minted locally from your
environment credentials; pgbot never reads AWS config files or calls STS or
instance metadata. A
local endpoint (Ollama, vLLM, LM Studio on this machine) is identified as local
and sends nothing off the box.

That Context is PII-free by construction: `pg_stat_statements` text is normalized
(`$1` placeholders), and the one raw-SQL source (`pg_stat_activity` for blocking
chains) is scrubbed of string/numeric literals, emails, and UUIDs before it can
enter the Context. Connection strings are redacted in every log, error, and
output. This holds for a reader of the source, not just as a claim.

</details>

<a name="roadmap-and-non-goals"></a>
<details>
<summary><b>Roadmap &amp; non-goals</b></summary>

- **Host OS metrics** (CPU, disk IOPS, free memory) are **not** reachable over a
  SQL connection. On managed databases they live behind the provider's own API;
  on your own hardware, a future agent-on-host will read them.
- **AI is optional and explain-only.** `pgbot explain` can put a plain-language
  explanation on top of the findings (see above), but the findings themselves are
  always computed deterministically in Go — no model ever generates one. The same
  holds for `pgbot why`: its causal chains are computed from your stored snapshot
  history, never guessed.
- **pgbot never writes.** It recommends indexes; it doesn't create them.

</details>

<a name="troubleshooting"></a>
<details>
<summary><b>Troubleshooting</b> — Docker stalls, missing queries, partial findings, E404</summary>

<details>
<summary><strong>Connecting to a local Docker database stalls for ~10 seconds</strong></summary>

Use `127.0.0.1`, not `localhost`. `localhost` resolves to IPv6 (`::1`) first,
which Docker Desktop doesn't forward, so the connect stalls before falling back
to IPv4. Managed hosts (RDS, Supabase, Neon…) aren't affected. See
[Postgres in Docker](#postgres-in-docker).

</details>

<details>
<summary><strong>"queries section unavailable"</strong></summary>

`pg_stat_statements` isn't installed or isn't in `shared_preload_libraries`.
pgbot prints the steps for your specific provider; see
[`docs/providers.md`](docs/providers.md).

</details>

<details>
<summary><strong>Findings look partial or sessions are missing</strong></summary>

The role is missing `pg_monitor`. See
[Setup](#setup--a-read-only-role-with-pg_monitor) — pgbot names the exact GRANT
at connect time.

</details>

<details>
<summary><strong>Deltas are missing on a database I've inspected before</strong></summary>

Statistics were reset or the server restarted; pgbot suppresses deltas rather
than reporting a fake −99% change. On serverless Postgres this is expected —
see [Serverless Postgres](#serverless-postgres-neon-scale-to-zero).

</details>

<details>
<summary><strong><code>npx pgbot</code> returns E404</strong></summary>

The bare npm name `pgbot` is blocked by npm's package-name-similarity rule; the
package is scoped. Use `npx @pgbot/cli`.

</details>

</details>

---

## Star History

<a href="https://star-history.com/#pgrundev/pgbot&Date">
  <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=pgrundev/pgbot&type=Date">
</a>

## Contributing

Issues and PRs welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) for the
invariants that are load-bearing (read-only, deterministic findings, PII-free
output) and the dev loop: `go build ./cmd/pgbot`, `go test ./...`
(DB-dependent tests self-skip), and `scripts/gate.sh` before pushing.
`make matrix` runs the suite against the PostgreSQL matrix in
`docker-compose.test.yml`.

## Security

pgbot handles connection strings and reads production statistics. To report a
vulnerability, use GitHub's **private vulnerability reporting** (Security →
Report a vulnerability) — please don't open a public issue. Scope and response
expectations are in [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE).
