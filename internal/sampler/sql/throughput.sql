-- Cumulative counters. Database counters are this database's; WAL, checkpoint,
-- archive and replication figures belong to the whole instance.
-- %[1]s and %[2]s are the version's checkpoint counters.
WITH pos AS (
  SELECT CASE WHEN pg_is_in_recovery() THEN pg_last_wal_receive_lsn() ELSE pg_current_wal_lsn() END AS lsn,
         pg_is_in_recovery() AS standby
)
SELECT clock_timestamp()            AS at,
       pg_postmaster_start_time()   AS started,
       d.stats_reset,
       d.xact_commit, d.xact_rollback, d.blks_hit, d.blks_read,
       d.temp_bytes, d.temp_files, d.deadlocks,
       pos.standby,
       coalesce(pg_wal_lsn_diff(pos.lsn, '0/0'), 0)::float8 AS wal_pos,
       ck.timed                     AS ckpt_timed,
       ck.requested                 AS ckpt_requested,
       coalesce(ar.failed_count, 0) AS archive_failed,
       ar.stats_reset               AS archive_reset,
       -- A running base backup is no replica, and it is gone when it is done.
       (SELECT count(*)::int FROM pg_stat_replication
          WHERE coalesce(application_name, '') <> 'pg_basebackup') AS replicas,
       CASE WHEN pos.standby
            THEN coalesce(pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn()), 0)
            ELSE (SELECT coalesce(max(pg_wal_lsn_diff(pos.lsn, replay_lsn)), 0) FROM pg_stat_replication)
       END::float8                  AS replica_lag,
       (SELECT coalesce(max(pg_wal_lsn_diff(pos.lsn, restart_lsn)), 0)::float8
          FROM pg_replication_slots WHERE active)           AS slot_active,
       (SELECT coalesce(max(pg_wal_lsn_diff(pos.lsn, restart_lsn)), 0)::float8
          FROM pg_replication_slots WHERE NOT active)       AS slot_inactive,
       (SELECT count(*)::int FROM pg_replication_slots)     AS slots
FROM pos, pg_stat_database d, pg_stat_archiver ar, (SELECT %[1]s AS timed, %[2]s AS requested FROM %[3]s) ck
WHERE d.datname = current_database()
