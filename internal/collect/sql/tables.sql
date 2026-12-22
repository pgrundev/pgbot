-- User tables with vacuum/scan/bloat signals. Sizes, ages and dead-tuple counts
-- are gauges; seq/idx scan counts are cumulative (trended via baseline). The 30
-- largest are the report's list; tables ranking worst for dead tuples or
-- transaction-id age come along as "watch" rows, so a small neglected table is
-- seen too. Version-dependent columns are read by name through to_jsonb, giving
-- NULL where the server lacks them.
WITH t AS (
  SELECT s.relid, c.reloptions, c.reltuples, c.relpages,
         pg_total_relation_size(s.relid) AS total_bytes,
         CASE WHEN c.relfrozenxid::text <> '0' THEN age(c.relfrozenxid) END::bigint   AS xid_age,
         CASE WHEN c.relminmxid::text <> '0' THEN mxid_age(c.relminmxid) END::bigint AS mxid_age,
         s.n_dead_tup
  FROM pg_stat_user_tables s
  JOIN pg_class c ON c.oid = s.relid
), ranked AS (
  SELECT t.*,
         row_number() OVER (ORDER BY total_bytes DESC, relid)          AS size_rank,
         row_number() OVER (ORDER BY n_dead_tup DESC, relid)           AS dead_rank,
         row_number() OVER (ORDER BY xid_age DESC NULLS LAST, relid)   AS xid_rank
  FROM t
)
SELECT s.schemaname                       AS schema,
       s.relname                          AS "table",
       r.total_bytes                      AS total_bytes,
       s.n_live_tup                       AS live_tuples,
       s.n_dead_tup                       AS dead_tuples,
       s.seq_scan                         AS seq_scans,
       coalesce(s.idx_scan, 0)            AS index_scans,
       s.n_mod_since_analyze              AS mods_since_analyze,
       s.n_tup_ins                        AS inserts,
       s.n_tup_upd                        AS updates,
       s.n_tup_del                        AS deletes,
       s.n_tup_hot_upd                    AS hot_updates,
       s.last_analyze,
       s.last_autoanalyze,
       s.last_vacuum,
       s.last_autovacuum,
       s.vacuum_count,
       s.autovacuum_count,
       r.reltuples::float8                AS rel_tuples,
       r.relpages::bigint                 AS rel_pages,
       r.xid_age,
       r.mxid_age,
       (to_jsonb(s) ->> 'n_ins_since_vacuum')::bigint AS inserts_since_vacuum,
       (SELECT to_jsonb(c) ->> 'relallfrozen' FROM pg_class c WHERE c.oid = r.relid)::bigint AS rel_all_frozen,
       -- Per-table reloptions override the global autovacuum knobs and are a
       -- frequent source of surprise (autovacuum_enabled=false most of all).
       coalesce((SELECT array_agg(option_name || '=' || option_value ORDER BY option_name)
                 FROM pg_options_to_table(r.reloptions)
                 WHERE option_name LIKE 'autovacuum%'), '{}')::text[] AS storage_options,
       (r.size_rank <= 30)                AS is_top
FROM ranked r
JOIN pg_stat_user_tables s ON s.relid = r.relid
WHERE r.size_rank <= 30 OR (r.dead_rank <= 10 AND r.n_dead_tup > 1000) OR r.xid_rank <= 5
ORDER BY r.total_bytes DESC;
