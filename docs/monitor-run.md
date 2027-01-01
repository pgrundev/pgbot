# Continuous collection: `pgbot monitor run`

`pgbot monitor run` samples one database until you stop it and keeps the result in a
local file. `pgbot history` reads that file. Nothing leaves the machine unless you set
`--push`, and no account, AI key or Docker is needed. It is separate from `pgbot monitor` on macOS,
which schedules checks and notifications.

```bash
export DATABASE_URL='postgres://pgbot_ro:…@db.example/app'
pgbot monitor check-config      # connection, permissions, options; changes nothing
pgbot monitor run               # foreground; Ctrl+C or SIGTERM saves the open minute
pgbot monitor health            # from another shell; exit 3 when it is not collecting
pgbot history --last 1h
pgbot history blocking --from '2026-03-01 02:00' --to '2026-03-01 03:00'
pgbot history incidents --last 7d
pgbot history queries --last 24h --json
```

The role needs `pg_monitor` and `CONNECT`. Without `pg_monitor` other sessions are
hidden, and load is reported as unknown rather than as zero.

## Pace

| Mode | Activity, waits, blocking | Throughput, WAL, replication | Statements | Relations | Inspection |
|---|---|---|---|---|---|
| `eco` (default) | 10 s | 30 s | 60 s | 5 min | 30 min |
| `balanced` | 5 s | 15 s | 60 s | 5 min | 20 min |
| `live` | 2 s | 15 s | 30 s | 5 min | 10 min |

`--every activity=15s,inspect=1h` changes single values. At most two connections are
held, every query is limited to 5 s (activity polls to 2 s), and polls of one kind never
overlap. When the server is slow or unreachable the pace drops, and the polls that were
skipped are counted. On a serverless database, regular polling keeps the compute awake.

## How the numbers are made

- An activity poll stands for the time until the next poll. If the next one is late, it
  stands for one interval only. The rest is a gap, shown as a gap.
- Average active sessions = sampled database seconds / **observed** seconds. Coverage is
  reported beside it.
- "No wait" means active with no reported wait event. It is not measured CPU.
- A parallel worker counts as a process and is attributed to its leader's statement.
- Statement figures are movements of `pg_stat_statements` between polls. The first sight
  of an entry, a restart, a reset or a long gap never counts as movement.
- In a blocking tree, "last statement seen" is what the session sent last. It is not
  proof of which statement took the lock. A blocker in another database is shown only
  as existing.
- WAL, checkpoints, archiving and replication belong to the whole instance.

## Incidents

Every stored batch is evaluated on this machine. A problem that lasts opens an incident: an
unreachable database, connections near the limit, blocking, transactions left open or idle,
queries slower or called far more often than usual, slow queries, a low cache hit ratio, temporary
files, unusual WAL volume, deadlocks, a replica behind or gone, transaction ID age, a disk nearly
full, WAL archiving that fails, WAL kept by an unused slot, and any other critical finding of the
periodic inspection. One line goes to
stderr when an incident opens, gets worse or ends; `pgbot history incidents` lists them with
their evidence.

- One problem is one message. When one open incident explains another, stderr names the cause and
  lists what follows from it; a cause found later is told as `explained`, not as a new incident.
  `pgbot history incidents` shows the reasons for and against, and what else it could be. Links
  need the same session or the same statement at the same time:
  - the root blocker is the session of the idle or long transaction, which then is the cause;
  - sessions stuck behind one root are at least half of the connections in use;
  - a slow or regressed statement spends most of its observed time waiting behind that root;
  - one regressed statement accounts for at least half of the block reads or temporary blocks, with
    what it needs more than usual.

  In doubt incidents stay independent. One that goes on for five observed minutes after its
  explanation ended becomes a problem, and a message, of its own.
- A dropped index is named as the probable cause of a statement that got slower, with the next step
  about that index. The time has to fit, and a captured plan has to show that the statement used it
  (high confidence), or at least the statement names the table (medium). It takes the inspection
  that sees the change, so the cause can come later than the incident; then it is told as
  `explained`. With `--no-store` or `--no-inspect` nobody sees such changes.
- A streak counts observed time only. A gap or missing data neither opens nor ends anything. Sessions that were seen
  waiting count, also when a later look at the locks ran into its time limit.
- Between the warning value and the recovery value nothing changes, so a value that wavers
  does not open an incident twice. One that returns within a day is a new episode.
- "Usual" is learned from calm intervals, for each query and for WAL. The first half hour opens
  no such incident. A higher rate of calls or WAL that has lasted a day becomes the usual one.
- A replica is missed only when it was there: a number of replicas becomes the usual one after an
  hour. One removed on purpose stops being missed after a day.
- A critical finding opens one incident for each finding and object (a slot, a setting, a database).
  A finding that lists tables or sequences is one incident with the list in its evidence. It ends
  when a later inspection has read what the finding is computed from and does not find it; an
  inspection that failed or could not read that part changes nothing, and without inspections
  (`--no-inspect`) the incident stays open. Where a rule measures the same thing continuously, the
  rule reports it; the finding speaks only when that rule has no data.
- A regression ends as `query not seen` when the query has not run for six observed hours.
- Limits are set in `.pgbot.toml` (`--config`), see
  [configuration.md](configuration.md#incident-rules). If evaluation fails, stderr says so
  once and collecting goes on.

## Fixes

Record what you did about a problem, and the collector says whether it helped. PGBot never
applies a change; this is a note in the local history, and `pgbot fix` opens no connection.

```bash
pgbot fix add --kind create_index --object public.orders.orders_customer_idx --query 4711
pgbot fix mark fix_0123456789ab applied --at 2026-03-01T12:00:00Z --by ci   # or let it be seen
pgbot fix list
pgbot fix show fix_0123456789ab
```

`--query` names the statements it was for (`pgbot history queries` shows the ids; `OLD=NEW` when
the statement was rewritten), `--incident` or `--recommendation` what it answers. A proposed
index or setting is marked applied when an inspection sees it change.

One hour, 24 hours and 7 days after the change `monitor run` compares these statements with the
same time before it: `confirmed`, `no_change`, `worse` or `inconclusive`, with the numbers,
whether a new index is used, its size, what writes cost, and everything else that changed. One line
goes to stderr when a verdict changes. If the problem returns after a fix was confirmed, the fix is
`reopened`. Too little data says nothing and is named. The rules are in
[evaluate.md](evaluate.md#did-a-fix-help).

- A fix does not change the state of an incident.
- Other changes are read from the inspections in the baseline store. With `--no-store` or
  `--no-inspect` they are not known, and only an index can still be confirmed.
- The 7 day check needs a week of history from before the change.

## Briefs and agents

`pgbot prompt` takes an incident as well as a finding or a recommendation: `KIND`, or `KIND/KEY` for
one of several, looking back 30 days. The brief holds what was measured, the inferred cause, a captured plan, the
existing indexes and how the fix will be confirmed.

`pgbot mcp` has three read-only tools over the same file. They open no connection and show what is
on file:

| Tool | Arguments | Default |
|---|---|---|
| `incidents` | `last`, `from`, `to`, `open_only`, `target` | 7 days |
| `history` | `section` (`load`, `waits`, `queries`, `blocking`, `metrics`), `last`, `from`, `to`, `target` | one hour, all sections |
| `fix_outcome` | `fix_id`, `target` | all fixes |

- An answer has at most 50 rows in a list and 64 KiB, and fewer rows when they would not fit.
  `left_out` says what is missing.
- Without a history the answer is `available: false` with the reason, never an empty list.
- They read the default file, `history.db`; one named with `--history` is not served.
- The history was masked when it was written, by the code that masks what `--push` sends.

## What it adds to `inspect` and `advise`

When a history exists for the target, `pgbot inspect` and `pgbot advise --kind query`
compare the last 15 minutes with up to an hour before them: calls, time per call, share
of execution time, and what each query waited for. `--since` changes the length for
`advise`; the baseline is up to four times as long.

- The output names the source (`monitor_history` or `inspect_runs`), both periods and how
  much of each was observed. Rates divide by the time in which counters were read.
- A period never begins before collection did. With too little before the recent period,
  or a history that ended long ago, stored inspect runs are compared and the reason is
  given.
- Stored inspect runs are also used when the history missed more than half of a period.
- Plans the collector captured are linked to a query that got slower or busier: the last
  one before the recent period and the first after it, whether the structure changed, and
  the `pgbot plan diff` command. With only one side captured, it says so.
- `--no-store` reads neither. `--history FILE` names another file.

## Server logs and plans

Off by default. The collector follows a log on the same machine, or reads it through the
connection:

```bash
pgbot monitor run --log-file /var/log/postgresql/postgresql-17-main.log  # or a directory
pgbot monitor run --server-log          # needs one GRANT; check-config prints it
pgbot logs import old.json --last 24h   # files that already exist, without a connection
zcat old.csv.gz | pgbot logs import - --format csv
```

Events are classified as errors (by SQLSTATE), failed logins, slow statements, deadlocks,
lock waits, temporary files, checkpoints, autovacuum, disconnects, restarts,
cancellations or `auto_explain` plans; anything else stays "unknown". Message text,
values, users and addresses are not kept: an event is a fixed sentence, numbers, the
SQLSTATE and the statement without its literals. (`pgbot logs` without `import` prints
the log verbatim to your terminal and stores nothing.)

- Records of other databases are discarded. Records that name no database are left out,
  because nobody can tell whose they are; `--cluster-logs` keeps them. With plain text
  logs, put `%d` in `log_line_prefix`. JSON and CSV logs always carry the name.
- Local time zone abbreviations need `--log-timezone`; the collector asks the server.
- Reading resumes where it stopped, across rotation, truncation and restarts. The first
  start begins at the end of the log.
- Plans need `auto_explain.log_format = json`. A plan is linked to its statement when the
  record carries a query id (JSON or CSV logs, PostgreSQL 14+), otherwise it is shown
  unlinked.

## Host metrics

Off by default, and never guessed. You say which target runs on the measured machine:

```bash
pgbot monitor run --host linux --host-target 0123456789abcdef --host-data-dir /var/lib/postgresql
pgbot monitor run --host cgroup=/sys/fs/cgroup/system.slice/postgresql.service --host-target …
pgbot monitor run --host node-exporter=http://10.0.0.5:9100/metrics --host-target …
```

CPU busy and I/O wait are separate numbers. `cgroup` measures one container or unit
against its own limits. A value the source does not have is listed as unavailable.

## Sending batches elsewhere

Off by default. `--push https://host` posts every batch to
`https://host/v1/collector/batches`. The token comes from `$PGBOT_PUSH_TOKEN` or a file
only its owner can read (`--push-token-file`), never from an argument. Plain HTTP works
for this machine only, and redirects are refused.

Batches first go to a spool on disk, so an outage never delays collection or local
history. They are sent in order, retried with growing pauses, and discarded after
`--spool-max-age` (24 h) or beyond `--spool-max-disk` (256 MB), oldest first; what was
discarded is counted. `pgbot monitor health` shows the queue and the last refusal.

What is sent is what `--ndjson` prints: no SQL literals, values, users, addresses or
connection strings, and no statement of another database. Look at it before you turn
`--push` on. The batch carries the database name, object names and SQL text without
literals.

This holds for the periodic inspection inside a batch too. Roles, applications, standbys
and prepared transactions are numbered (`[role 1]`), and so are the constants in index and
constraint definitions (`$1`). The same value has the same number within one inspection and
a new one in the next; it is a position, not a hash. Settings keep numbers, switches and
PostgreSQL's own words; every other value, such as a command, a path or `search_path`,
reads `(set)`. Where a finding needs a name, it says which query shows it. `history.db`
stores the same document. The comparison file of `pgbot inspect` (`--store`) stays on this
machine and keeps the original, because `inspect` compares its own runs with it;
`--no-store` turns that off.

## Files and limits

Everything is in `$XDG_STATE_HOME/pgbot` (default `~/.local/state/pgbot`), readable only
by you. `history.db` is separate from the inspect baselines and does not change how long
those are kept. Minute samples, sessions and blocking stay 7 days; hourly summaries, logs
plans and incidents 30 days, fixes until the file is deleted; the file is limited to 512 MB, oldest data first
(`--detail-retention`, `--retention`, `--max-disk`).

One collector runs per database and user account on a machine; a second one refuses to start.

## Keep it running

[`docs/examples/monitor`](examples/monitor) has a hardened systemd unit, a settings file
and a Compose file. `--listen 127.0.0.1:9187` adds `/livez`, `/readyz` and `/status`, on
loopback only. `--status-file PATH` writes the same status to a file from the start and at
every change, for a supervisor. `--collector-id NAME` keeps the name under which batches are
sent when a supervisor replaces the process or its state directory.

`--connect-socket PATH` sends every database connection through a Unix socket on which
your own forwarder listens. The connection string still names the real host, and
`sslmode=verify-full` still checks that name. PGBot never falls back to connecting directly.
