-- Heads of the blocking chains: sessions that block someone and are not blocked
-- themselves. pid 0 stands for a prepared transaction, which has no session. A
-- blocker in another database is reported as existing and nothing more.
WITH edges AS (
  SELECT a.pid AS waiter, b.pid AS blocker
  FROM pg_stat_activity a
  CROSS JOIN LATERAL unnest(pg_blocking_pids(a.pid)) AS b(pid)
  WHERE a.wait_event_type = 'Lock'
)
SELECT e.blocker AS pid,
       count(DISTINCT e.waiter)::int AS blocks,
       (s.pid IS NOT NULL AND s.datname IS DISTINCT FROM current_database()) AS other_db,
       CASE WHEN s.datname = current_database() THEN coalesce(s.state, '') ELSE '' END AS state,
       CASE WHEN s.datname = current_database() THEN coalesce(s.application_name, '') ELSE '' END AS app_name,
       CASE WHEN s.datname = current_database()
            THEN coalesce(extract(epoch FROM now() - s.xact_start), 0) ELSE 0 END::float8 AS xact_s
FROM edges e
LEFT JOIN pg_stat_activity s ON s.pid = e.blocker
WHERE e.blocker NOT IN (SELECT waiter FROM edges)
GROUP BY e.blocker, s.pid, s.datname, s.state, s.application_name, s.xact_start
ORDER BY blocks DESC, 1
LIMIT 20;
