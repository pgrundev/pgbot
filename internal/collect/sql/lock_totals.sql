-- pg_stat_lock (PG19+): lock waits of the whole server since the last reset. All
-- rows share one reset time. wait_time is in milliseconds.
SELECT locktype, waits, wait_time, fastpath_exceeded, stats_reset
FROM pg_stat_lock
ORDER BY waits DESC, locktype;
