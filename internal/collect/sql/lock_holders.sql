-- The sessions with the given pids. query is RAW SQL and MUST be scrubbed in Go.
-- Another database's statement, user and application are not this report's to show.
SELECT a.pid,
       coalesce(a.state, '')                                          AS state,
       coalesce(extract(epoch FROM now() - a.xact_start), 0)::float8  AS xact_s,
       a.datname IS DISTINCT FROM current_database()                  AS other_db,
       CASE WHEN a.datname = current_database() THEN left(coalesce(a.query, ''), 300) ELSE '' END       AS query,
       CASE WHEN a.datname = current_database() THEN coalesce(a.usename::text, '') ELSE '' END          AS usename,
       CASE WHEN a.datname = current_database() THEN coalesce(a.application_name, '') ELSE '' END       AS app_name
FROM pg_stat_activity a
WHERE a.pid = ANY ($1)
