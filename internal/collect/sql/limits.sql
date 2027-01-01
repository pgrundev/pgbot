-- Cluster-wide saturation gauges: current vs configured connections, and the
-- oldest transaction-id age across all databases (transaction-ID wraparound
-- risk). age(datfrozenxid) climbs toward the ~2.1-billion wall past which
-- Postgres refuses writes; a healthy cluster stays well under autovacuum's
-- 200M freeze trigger.
-- max_mxid_age tracks multixact-ID wraparound (mxid_age(datminmxid)); multixacts
-- are consumed by SELECT ... FOR SHARE / FOR UPDATE and FK-check workloads and
-- exhaust toward the same ~2.1B wall as regular transaction ids.
-- conn_used counts what max_connections actually limits: client backends.
-- Background workers, autovacuum, checkpointer/bgwriter/walwriter and PG18's IO
-- workers appear in pg_stat_activity but draw on other limits. pgbot's own pool
-- connections are excluded too (pid <> pg_backend_pid() is rewritten by
-- Target.ExcludeSelf to drop all of them) so the monitor doesn't inflate the very
-- connection-saturation percentage it reports.
-- Without pg_read_all_stats the backend_type of other roles' sessions reads as
-- NULL. Those with a user and a database are still client sessions using a slot;
-- they are counted, and reported separately so the reader knows.
SELECT (SELECT count(*) FROM pg_stat_activity
          WHERE (backend_type = 'client backend'
                 OR (backend_type IS NULL AND datid IS NOT NULL AND usesysid IS NOT NULL))
            AND pid <> pg_backend_pid())::int                       AS conn_used,
       (SELECT count(*) FROM pg_stat_activity
          WHERE backend_type IS NULL AND datid IS NOT NULL AND usesysid IS NOT NULL
            AND pid <> pg_backend_pid())::int                       AS conn_unclassified,
       (coalesce(current_setting('superuser_reserved_connections', true), '0')::int
        + coalesce(current_setting('reserved_connections', true), '0')::int) AS conn_reserved,
       current_setting('max_connections')::int                    AS conn_max,
       (SELECT max(age(datfrozenxid)) FROM pg_database)::bigint    AS max_xid_age,
       (SELECT max(mxid_age(datminmxid)) FROM pg_database)::bigint AS max_mxid_age;
