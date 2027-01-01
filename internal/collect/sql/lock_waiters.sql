-- Every waiting session with all its blockers. The placeholder is the query_id
-- column, or NULL below PostgreSQL 14.
SELECT a.pid,
       coalesce(%s, 0)::bigint                                 AS query_id,
       pg_blocking_pids(a.pid)                                 AS blocked_by,
       coalesce(extract(epoch FROM now() - a.query_start), 0)::float8 AS wait_s
FROM pg_stat_activity a
WHERE a.wait_event_type = 'Lock' AND a.datname = current_database() AND cardinality(pg_blocking_pids(a.pid)) > 0
