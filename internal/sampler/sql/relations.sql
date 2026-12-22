-- Size, dead rows and freeze age of this database.
SELECT clock_timestamp()                                 AS at,
       pg_database_size(d.oid)::float8                   AS size,
       age(d.datfrozenxid)::float8                       AS xid_age,
       mxid_age(d.datminmxid)::float8                    AS mxid_age,
       (SELECT coalesce(sum(n_dead_tup), 0)::float8 FROM pg_stat_user_tables) AS dead,
       (SELECT coalesce(sum(n_live_tup), 0)::float8 FROM pg_stat_user_tables) AS live
FROM pg_database d WHERE d.datname = current_database()
