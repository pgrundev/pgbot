---
id: deadlocks
severity: info
critical_when: ""
dimension: risk
object: db
scope: history
requires: [a baseline snapshot]
thresholds: []
related: [blocking_chains, wait_lock_contention, high_rollback_ratio]
---

# deadlocks

**Severity:** info · **Dimension:** risk · **Object identity:** `db:<name>` (see [configuration](../configuration.md)) · **Requires:** a baseline snapshot

## What pgbot observed

`pg_stat_database.deadlocks` rose since the previous run. The counter is
cumulative, so pgbot reports only the increase, and only when the statistics were
not reset in between. One is enough for a note. From 5 (`deadlocksWarnCount`), at
one per hour or more, it is a warning.

## Why it matters

Each deadlock ended with PostgreSQL cancelling one transaction, so an application
got an error (SQLSTATE `40P01`) and that work was rolled back. Every session
involved first waited for `deadlock_timeout`, one second by default. A rising
number means two code paths lock the same rows in a different order.

## How to verify it yourself

```sql
SELECT datname, deadlocks, stats_reset
FROM   pg_stat_database
WHERE  datname = current_database();
```

The server log has both statements and the rows, under `deadlock detected`.

## How to fix it

1. Take the two statements from the log and find the code that runs them.
2. Make both lock rows in the same order, for example by sorting the ids before
   updating them, or with `SELECT … ORDER BY id FOR UPDATE`.
3. Keep transactions short, and retry on `40P01`: a retry is safe because
   everything was rolled back.

Raising `deadlock_timeout` does not prevent deadlocks. It only finds them later.

## When to ignore it

When the application retries and the rate is low and steady:

```toml
[[ignore]]
finding = "deadlocks"
object  = "db:app"
reason  = "known, tracked in OPS-1234"
expires = "2027-01-01"
```

## What pgbot cannot see

- Which statements were involved. The counter has no details; the log does.
- Whether the application retried.
- When in the interval they happened.

## Related

- [blocking_chains](blocking_chains.md)
- [wait_lock_contention](wait_lock_contention.md)
- [high_rollback_ratio](high_rollback_ratio.md)
