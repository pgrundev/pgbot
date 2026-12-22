# Continuous collection: `pgbot monitor run`

`pgbot monitor run` samples one database until you stop it and keeps the result in a
local file. `pgbot history` reads that file. Nothing leaves the machine, and no
account, AI key or Docker is needed. It is separate from `pgbot monitor` on macOS,
which schedules checks and notifications.

```bash
export DATABASE_URL='postgres://pgbot_ro:…@db.example/app'
pgbot monitor check-config      # connection, permissions, options; changes nothing
pgbot monitor run               # foreground; Ctrl+C or SIGTERM saves the open minute
pgbot monitor health            # from another shell; exit 3 when it is not collecting
pgbot history --last 1h
pgbot history blocking --from '2026-03-01 02:00' --to '2026-03-01 03:00'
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

## Files and limits

Everything is in `$XDG_STATE_HOME/pgbot` (default `~/.local/state/pgbot`), readable only
by you. `history.db` is separate from the inspect baselines and does not change how long
those are kept. Minute samples, sessions and blocking stay 7 days; hourly summaries, logs
and plans 30 days; the file is limited to 512 MB, oldest data first
(`--detail-retention`, `--retention`, `--max-disk`).

One collector runs per database and user account on a machine; a second one refuses to start.

## Keep it running

[`docs/examples/monitor`](examples/monitor) has a hardened systemd unit, a settings file
and a Compose file. `--listen 127.0.0.1:9187` adds `/livez`, `/readyz` and `/status`, on
loopback only.
