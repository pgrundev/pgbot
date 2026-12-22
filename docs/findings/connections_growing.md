---
id: connections_growing
severity: info
critical_when: ""
dimension: risk
object: cluster
scope: history
requires: []
thresholds: []
related: [connection_saturation, idle_connections_high]
---

# connections_growing

**Severity:** info · **Dimension:** risk · **Object identity:** `cluster` (see [configuration](../configuration.md)) · **Requires:** a day of earlier runs

## What pgbot observed

The connections to this database rose through a whole day and a night and never fell
back. pgbot takes the last 48 hours of earlier runs, divides the time into quarters and
compares their averages. The finding needs all of this:

- at least **12 runs** that span at least **24 hours**, with some in every quarter;
- each quarter's average **above the one before**;
- the last quarter at least **1.5 times** the first, and at least **10 connections** more.

The numbers are in `outlook.connections` in `--json`. The confidence is `0.4`: this is
the shape of a leak, not proof of one, so it costs one point of the health score.

## Why it matters

Connections normally follow the traffic and fall back at night. When something opens
connections and does not close them, the number only goes up until `max_connections` is
reached, and then every new client is refused. It is much easier to fix days before that.

## How to verify it yourself

```sql
SELECT application_name, usename, state, count(*),
       min(backend_start) AS oldest,
       max(now() - state_change) AS longest_unused
FROM pg_stat_activity
WHERE backend_type = 'client backend'
GROUP BY 1, 2, 3
ORDER BY 4 DESC;
```

A leak is one application with many `idle` sessions, some of them unused for hours.
Compare the growth with the number of requests or of application instances.

## How to fix it

1. Find the application whose idle sessions keep adding up, and the code path that takes
   a connection without giving it back: usually an error path that skips the release.
2. Give its pool a maximum size and an idle timeout.
3. On PostgreSQL 14 and newer, `idle_session_timeout` for that role closes what is left
   over. Leave out roles behind a pooler, which keeps idle sessions on purpose.

## When to ignore it

Traffic or the number of application instances grew in the same way, or a pool is
filling up to a size you chose. The finding is about the whole server, so there is no
object to name:

```toml
[[ignore]]
finding = "connections_growing"
reason  = "rollout of 20 more instances this week"
expires = "2027-01-01"
```

## What pgbot cannot see

- The traffic. It cannot tell growth in use from a leak, and says "may".
- What happened between two runs. Few runs a day can miss a drop.
- Runs older than the local store keeps, or made on another machine.

## Related

- [connection_saturation](connection_saturation.md): the limit this leads to.
- [idle_connections_high](idle_connections_high.md): who holds slots without using them.
