-- Top of pg_stat_statements by total execution time. Cumulative since stats
-- reset — the temporal view comes from the baseline diff, not a short sample.
-- %[1]s is the version-appropriate total-time column (total_exec_time / total_time),
-- substituted from a fixed allowlist in Go (never user input). %[2]s is the
-- schema-qualified, quoted pg_stat_statements view (the extension's namespace,
-- discovered from pg_extension — Supabase installs it in "extensions", not
-- public, so an unqualified name fails for a read-only role). query text is
-- normalized ($1) for DML — but pgss stores UTILITY statements verbatim (with
-- literals), so the collector runs it through conn.ScrubQueryText, not verbatim.
-- %%[3]s and %%[4]s are the I/O-time and entry-age expressions for this extension
-- version, also from a fixed allowlist.
SELECT queryid,
       left(query, 4000)   AS query,
       calls,
       %[1]s               AS total_ms,
       %[1]s / nullif(calls, 0) AS mean_ms,
       max_exec_time       AS max_ms,
       rows,
       shared_blks_hit,
       shared_blks_read,
       temp_blks_read + temp_blks_written AS temp_blks,
       %[3]s               AS io_ms,
       %[4]s               AS stats_since,
       wal_bytes,
       -- window sum runs before LIMIT, so this is total exec time across ALL
       -- statements (not just the top 20) — the denominator for prop_exec_time.
       sum(%[1]s) OVER ()  AS total_exec_all
FROM %[2]s
WHERE queryid IS NOT NULL AND calls > 0
  -- pg_stat_statements is cluster-wide: keep this database's statements only, so a
  -- report (and anything built from it) never carries another database's SQL.
  AND dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND query NOT ILIKE '%%pg_stat_statements%%'
  -- PGBot's own statements (this engine, the macOS collector, another PGBot) carry a
  -- "/* pgbot:" marker after their first keyword (conn.Tag): monitoring is never
  -- ranked as the application's workload. Judged on the full text, before left().
  AND position('/* pgbot:' IN query) = 0
  -- Drop transaction-control and session GUC statements. They dominate a quiet
  -- database's counters (SET/BEGIN/COMMIT run on every connection) but are never
  -- "the query eating your database" — the question this view answers. \M is an
  -- end-of-word boundary so SET matches but SELECT/SETseq-named tables do not.
  AND query !~* '^\s*(set|show|reset|begin|commit|rollback|discard|deallocate|start)\M'
ORDER BY %[1]s DESC
LIMIT 20;
