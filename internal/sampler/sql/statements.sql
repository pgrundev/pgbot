-- Counters of this database's statements. showtext is off: the text file is read
-- only when an unknown statement appears (statement_text.sql).
SELECT clock_timestamp()  AS at,
       s.dbid, s.userid, %[2]s AS toplevel, s.queryid,
       s.calls, s.total_exec_time AS total_ms, s.rows,
       s.shared_blks_hit, s.shared_blks_read,
       s.temp_blks_read + s.temp_blks_written AS temp_blks,
       s.wal_bytes::float8 AS wal_bytes,
       %[3]s AS since
FROM %[1]s(false) s
WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND s.queryid IS NOT NULL
