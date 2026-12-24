---
id: subscription_errors
severity: warn
critical_when: ""
dimension: risk
object: sub
scope: history
requires: [PG15+, logical replication, a baseline snapshot]
thresholds: []
related: [subscription_worker_down, replica_identity_missing]
---

# subscription_errors

**Severity:** warn · **Dimension:** risk · **Object identity:** `sub:<name>` (see [configuration](../configuration.md)) · **Requires:** PG15+, logical replication, a baseline snapshot

## What pgbot observed

`pg_stat_subscription_stats` counted more apply or table-copy errors for this
subscription than it had at the previous run. The counters are cumulative, so
pgbot reports only the increase between two runs, never the total on its own.
There is no threshold: one new error is reported.

## Why it matters

After an error the worker restarts and tries the same change again. Until the
cause is gone nothing after it is applied: this subscriber falls behind, and the
publisher keeps the WAL it still needs. The worker can look alive between two
attempts, so a check of the running worker alone misses this.

## How to verify it yourself

Run on the subscriber, twice, some seconds apart. A rising number confirms it.

```sql
SELECT *
FROM   pg_stat_subscription_stats
ORDER  BY subname;
```

Look at `apply_error_count` and `sync_error_count`. PostgreSQL 19 splits the second
into `sync_table_error_count` and `sync_seq_error_count` (sequences); pgbot adds them up.

The server log holds the message, usually a duplicate key, a missing column or a
missing privilege.

## How to fix it

1. Read the error in the subscriber's log. It names the relation and the LSN.
2. Remove the cause on the subscriber: the conflicting row, the missing column
   or the missing privilege. The worker then continues by itself.
3. `ALTER SUBSCRIPTION … SKIP (lsn = '…')` drops the **whole** transaction on this
   side. Use it only when you know what it holds and can restore it by hand.

## When to ignore it

When the errors were caused on purpose, for example while a new table was being
added:

```toml
[[ignore]]
finding = "subscription_errors"
object  = "sub:orders_sync"
reason  = "known, tracked in OPS-1234"
expires = "2027-01-01"
```

## What pgbot cannot see

- The error text and the row. Only the log has them.
- Whether the errors have already stopped: the increase covers the whole time
  since the previous run.
- PostgreSQL 14 and older do not count these errors.

## Related

- [subscription_worker_down](subscription_worker_down.md)
- [replica_identity_missing](replica_identity_missing.md)
