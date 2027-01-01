---
id: work_mem_overcommit
severity: warn
critical_when: ""
dimension: risk
object: setting
scope: infra
requires: [memory of the host (pgbot monitor run --host)]
thresholds: []
related: [work_mem_low, connections_overprovisioned]
---

# work_mem_overcommit

**Severity:** warn · **Dimension:** risk · **Object identity:** `setting:work_mem` (see [configuration](../configuration.md)) · **Requires:** the measured memory of the host

## What pgbot observed

At the most active sessions pgbot saw at the same time, sorts and hashes could take more
memory than the server has beside `shared_buffers`:

```text
active sessions × work_mem × (1 + hash_mem_multiplier)  >  memory of the host − shared_buffers
```

Three of these are **observed**:

- **Active sessions**: the highest of what this inspection saw (all databases at one moment,
  and its own database ten times a second while it ran) and of what `pgbot monitor run` kept
  in the last 7 days (one reading a minute). The evidence names the one that was used.
- **Memory of the host**: from `pgbot monitor run --host`. A connection string cannot tell it.
- **Settings**: `work_mem`, `hash_mem_multiplier`, `shared_buffers`.

One is **assumed**: that each of these sessions fills one sort and one hash at the same time.
Nobody can see from outside how many steps really run at once.

Without the host's memory there is no finding. The report then lists the question under
"not checked", with the estimate, so that you can compare it yourself.

## Why it matters

`work_mem` is a limit for **each sort or hash step**, not for the server or the session. A
hash may use `hash_mem_multiplier` times as much (2 by default since PostgreSQL 15). When
many sessions sort at once, the server can run out of memory. Linux then may kill a
PostgreSQL process, and PostgreSQL restarts all sessions to protect its shared memory.

## How to verify it yourself

```sql
-- READ-ONLY. The same arithmetic for the sessions that are active right now.
-- Compare the result with the server's memory minus shared_buffers. Run it at a busy time.
SELECT count(*) AS active_sessions,
       current_setting('work_mem') AS work_mem,
       current_setting('hash_mem_multiplier') AS hash_mem_multiplier,
       current_setting('shared_buffers') AS shared_buffers,
       pg_size_pretty((count(*) * pg_size_bytes(current_setting('work_mem'))
         * (1 + current_setting('hash_mem_multiplier')::numeric))::bigint) AS sorts_and_hashes
FROM pg_stat_activity
WHERE state = 'active' AND backend_type = 'client backend' AND pid <> pg_backend_pid();
```

On the server, `free -b` shows the memory. Many managed databases show it as part of the
instance type.

## How to fix it

Lower the limit for everybody and raise it for the few who need it:

```sql
ALTER SYSTEM SET work_mem = '8MB';    -- choose the value for your workload
SELECT pg_reload_conf();
ALTER ROLE reporting SET work_mem = '256MB';
```

No restart is needed. Queries whose sorts no longer fit write temporary files and get slower;
[work_mem_low](work_mem_low.md) shows that. A pooler that limits how many sessions run at the
same time lowers the need without changing `work_mem`, and so does more memory.

## When to ignore it

Your sessions run simple statements that rarely sort or hash, or the peak was a one-off:

```toml
[[ignore]]
finding = "work_mem_overcommit"
object  = "setting:work_mem"
reason  = "OLTP only; no statement of ours sorts more than a few rows"
expires = "2027-01-01"
```

## What pgbot cannot see

- **How many sort and hash steps run at once.** Simple statements use none, so the real need
  can be far lower. Complex or parallel ones use several, so it can also be higher.
- **The real peak.** A short inspection sees one moment of the day. Collect with
  `pgbot monitor run` for a better one; also that can miss a burst between two readings.
- **What else uses memory:** sessions themselves, `maintenance_work_mem`, other programs and
  the file cache of the system. The finding leaves them out, so it warns late, not early.
- A `work_mem` set for a role, a database or in a session.

## Related

- [work_mem_low](work_mem_low.md) — the opposite problem: sorts and hashes that do not fit
  are written to disk.
- [connections_overprovisioned](connections_overprovisioned.md) — far more slots than are used.
