-- One look at sessions: server-wide connection count, this database's session
-- states, and one row per process of this database that is active or holds a
-- transaction open. No rows about another database are ever returned. Query text
-- is RAW and must go through conn.ScrubQueryText before it leaves the package.
-- A left join from the counts guarantees at least one row on an idle database.
WITH s AS MATERIALIZED (
  SELECT pid, %[1]s AS leader_pid, state, wait_event_type, wait_event, %[2]s AS query_id,
         backend_type, backend_start, xact_start, query_start, state_change,
         left(coalesce(query, ''), 1000) AS query
  FROM pg_stat_activity
  WHERE pid <> pg_backend_pid()
    AND datname = current_database()
    AND backend_type IS DISTINCT FROM 'walsender' -- NULL when masked
), c AS (
  SELECT count(*) FILTER (WHERE state IN ('active', 'fastpath function call'))::int AS n_active,
         count(*) FILTER (WHERE state = 'idle')::int                               AS n_idle,
         count(*) FILTER (WHERE state = 'idle in transaction')::int                AS n_idle_xact,
         count(*) FILTER (WHERE state = 'idle in transaction (aborted)')::int      AS n_idle_aborted,
         count(*) FILTER (WHERE state IS NULL OR state = 'disabled')::int          AS n_other,
         -- Without pg_read_all_stats other roles' sessions are masked. Then an
         -- empty active list proves nothing.
         (SELECT count(*)::int FROM s WHERE query = '<insufficient privilege>')    AS n_masked
  FROM s WHERE backend_type = 'client backend'
), p AS (
  SELECT * FROM s
  WHERE state IN ('active', 'fastpath function call') OR xact_start IS NOT NULL
  ORDER BY xact_start NULLS LAST
  LIMIT 2000
)
SELECT statement_timestamp()                              AS at,
       pg_postmaster_start_time()                     AS started,
       pg_is_in_recovery()                            AS in_recovery,
       current_setting('max_connections')::int        AS max_connections,
       coalesce(current_setting('superuser_reserved_connections', true), '0')::int
         + coalesce(current_setting('reserved_connections', true), '0')::int AS reserved,
       (SELECT count(*)::int FROM pg_stat_activity WHERE backend_type = 'client backend') AS used,
       pg_has_role('pg_read_all_stats', 'USAGE')      AS sees_all,
       c.*,
       coalesce(p.pid, 0)                             AS pid,
       coalesce(p.leader_pid, 0)                      AS leader_pid,
       coalesce(p.state, '')                          AS state,
       coalesce(p.wait_event_type, '')                AS wait_event_type,
       coalesce(p.wait_event, '')                     AS wait_event,
       coalesce(p.query_id, 0)                        AS query_id,
       coalesce(p.backend_type, '')                   AS backend_type,
       p.backend_start,
       coalesce(extract(epoch FROM clock_timestamp() - p.xact_start), 0)::float8   AS xact_s,
       coalesce(extract(epoch FROM clock_timestamp() - p.query_start), 0)::float8  AS query_s,
       coalesce(extract(epoch FROM clock_timestamp() - p.state_change), 0)::float8 AS state_s,
       coalesce(p.query, '')                          AS query
FROM c LEFT JOIN p ON true
