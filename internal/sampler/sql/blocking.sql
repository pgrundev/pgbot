-- Who waits for whom, run only when the activity poll saw a lock wait. Waiters
-- are this database's. A blocker in another database (or a prepared transaction,
-- pid 0) is reported only as existing: its state, query and age stay NULL here,
-- so they never reach the client.
WITH w AS MATERIALIZED (
  SELECT pid, backend_start, coalesce(wait_event, '') AS lock_type, query_start,
         pg_blocking_pids(pid) AS blockers
  FROM pg_stat_activity
  WHERE pid <> pg_backend_pid()
    AND datname = current_database()
    AND wait_event_type = 'Lock'
  LIMIT 500
), l AS MATERIALIZED (
  SELECT pid, %[1]s AS since FROM pg_locks WHERE NOT granted GROUP BY pid
), e AS (
  SELECT DISTINCT w.pid, w.backend_start, w.lock_type,
         coalesce(l.since, w.query_start) AS since, b.pid AS blocker_pid
  FROM w CROSS JOIN LATERAL unnest(w.blockers) AS b(pid)
  LEFT JOIN l ON l.pid = w.pid
)
SELECT statement_timestamp()                                       AS at,
       e.pid                                                   AS waiter_pid,
       e.backend_start                                         AS waiter_start,
       e.lock_type,
       coalesce(extract(epoch FROM clock_timestamp() - e.since), 0)::float8 AS wait_s,
       e.blocker_pid,
       h.backend_start                                         AS blocker_start,
       (h.datname IS DISTINCT FROM current_database())         AS is_foreign,
       CASE WHEN h.datname = current_database() THEN h.state END AS state,
       CASE WHEN h.datname = current_database() THEN %[2]s END   AS query_id,
       CASE WHEN h.datname = current_database() THEN left(h.query, 1000) END AS query,
       CASE WHEN h.datname = current_database()
            THEN extract(epoch FROM clock_timestamp() - h.xact_start)::float8 END AS xact_s,
       CASE WHEN h.datname = current_database()
            THEN extract(epoch FROM clock_timestamp() - h.query_start)::float8 END AS query_s
FROM e LEFT JOIN pg_stat_activity h ON h.pid = e.blocker_pid
WHERE coalesce(position('/* pgbot:' IN h.query), 0) = 0
LIMIT 2000
