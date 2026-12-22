---
id: replica_behind
severity: warn
critical_when: ""
dimension: risk
object: cluster
scope: infra
requires: [replication, pg_monitor]
thresholds: []
related: [replica_lag_time, replica_disconnected]
---

# replica_behind

**Severity:** warn · **Dimension:** risk · **Object identity:** `cluster` (see [configuration](../configuration.md)) · **Requires:** replication, pg_monitor

## What pgbot observed

A connected standby has at least 1 GiB (`replicaBehindWarnBytes`) of WAL still to
receive or replay. pgbot adds the WAL not yet sent (`pg_current_wal_lsn() -
sent_lsn`) to the WAL sent but not replayed (`sent_lsn - replay_lsn`). The finding
names the larger half, and the sender's state when it is not `streaming`.

This is a distance, not an age. An idle primary produces no WAL, so a standby that
has replayed everything is at zero however long ago the last write was.

## Why it matters

Everything in that distance is lost if the primary dies now, or has to be replayed
before the standby can take over. Read queries on the standby see old data. The
primary cannot drop WAL that a slot reserves for the standby, so its disk fills.

## How to verify it yourself

Run on the primary, with `pg_monitor`:

```sql
SELECT application_name, state,
       pg_size_pretty(pg_wal_lsn_diff(pg_current_wal_lsn(), sent_lsn)) AS not_sent,
       pg_size_pretty(pg_wal_lsn_diff(sent_lsn, replay_lsn))           AS not_replayed,
       reply_time
FROM   pg_stat_replication;
```

## How to fix it

- **Mostly not sent:** the network or the sender is the limit. Check bandwidth and
  whether `state` is `catchup`: a standby that was away is still reading old WAL,
  and the number should fall by itself.
- **Mostly not replayed:** the standby is the limit. Check its disk, and long
  queries that hold replay back (`max_standby_streaming_delay`).
- Watch free space in `pg_wal` on the primary while it lasts.

## When to ignore it

During a planned bulk load, a base backup, or for a standby that is delayed on
purpose (`recovery_min_apply_delay`):

```toml
[[ignore]]
finding = "replica_behind"
reason  = "known, tracked in OPS-1234"
expires = "2027-01-01"
```

## What pgbot cannot see

- Whether the distance grows or shrinks: compare two runs.
- Standbys that are not connected. See replica_disconnected.
- Without `pg_monitor` the positions are hidden. pgbot then lists replication as
  not checked; it does not report zero.

## Related

- [replica_lag_time](replica_lag_time.md)
- [replica_disconnected](replica_disconnected.md)
