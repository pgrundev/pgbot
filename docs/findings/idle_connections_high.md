---
id: idle_connections_high
severity: info
critical_when: ""
dimension: cost
object: cluster
scope: workload
requires: []
thresholds: []
related: [connection_saturation, connections_overprovisioned, connections_growing]
---

# idle_connections_high

**Severity:** info · **Dimension:** cost · **Object identity:** `cluster` (see [configuration](../configuration.md)) · **Requires:** —

## What pgbot observed

One application holds at least **20** sessions in state `idle`, and they take at least
**30%** of the connection slots that ordinary roles can use. The sessions of an
application count together, whichever role they use. The confidence is `0.6`.

Sessions that are `idle in transaction` are another matter:
[idle_in_transaction](idle_in_transaction.md).

## Why it matters

An idle session keeps a backend process and its memory, and a slot nobody else can have.
Nothing is failing. But a burst has less room, and
[connection_saturation](connection_saturation.md) comes sooner.

## How to verify it yourself

```sql
SELECT application_name,
       count(*) AS idle,
       round(100.0 * count(*) / current_setting('max_connections')::int, 1) AS pct_of_max,
       max(now() - state_change) AS longest_unused
FROM pg_stat_activity
WHERE backend_type = 'client backend' AND state = 'idle'
GROUP BY 1
ORDER BY 2 DESC;
```

Run it a few times under normal load. Sessions that stay idle for a long time are not
needed.

## How to fix it

1. Make the application's pool smaller. Remember that every instance has its own pool.
2. Set an idle timeout in the pool, so that it shrinks after a burst.
3. With many instances, put a pooler such as PgBouncer in `transaction` mode in front.

## When to ignore it

A pooler or a pool keeps these sessions open on purpose and the remaining slots are
enough. The finding is about the whole server, so there is no object to name:

```toml
[[ignore]]
finding = "idle_connections_high"
reason  = "PgBouncer keeps 60 server connections by design"
expires = "2027-01-01"
```

## What pgbot cannot see

- Whether the sessions are used between two runs: it reads one moment.
- Applications that set no `application_name`. They count as one.
- Groups outside the largest ones in the report.

## Related

- [connection_saturation](connection_saturation.md): when the slots run out.
- [connections_overprovisioned](connections_overprovisioned.md): the limit itself is too high.
- [connections_growing](connections_growing.md): the number only goes up.
