# Everything pgbot has

Written by a test from the code itself; do not edit.

## Commands (71)

`pgbot <command> --help` explains each. `help` and `completion` come on top.

| Command | What it does |
|---|---|
| `pgbot activity` | Live sessions right now — PIDs, ages, waits, and what each is running |
| `pgbot advise` | Suggest indexes, each validated by the planner with hypopg (nothing is built) |
| `pgbot advise dismiss` | Set a recommendation aside until it gets more severe |
| `pgbot advise list` | List stored recommendations and their state |
| `pgbot advise reopen` | Bring a dismissed recommendation back |
| `pgbot advise show` | Show one stored recommendation in full |
| `pgbot ai check` | Send a one-word test prompt to verify the AI key, model and endpoint |
| `pgbot ai title` | Name SQL statements in a few words (statements as JSON on stdin) |
| `pgbot analyze` | Run the analyzers on an evidence document (no database, no local store) |
| `pgbot ask` | Ask an AI about your database, grounded on pgbot's findings |
| `pgbot baselines export` | Write all stored snapshots for one database as JSON to stdout |
| `pgbot baselines list` | List stored databases and snapshot counts |
| `pgbot baselines prune` | Delete all snapshots for one database |
| `pgbot config check` | Validate the config and print the resolved settings (non-zero on any warning) |
| `pgbot config explain` | Show how the config would treat a finding (which rule fires, and why) |
| `pgbot config init` | Scaffold a commented .pgbot.toml seeded from a live run's findings |
| `pgbot diff` | Compare the latest baseline snapshot against an earlier one (offline) |
| `pgbot erd` | Draw the schema as an ER diagram in the terminal (--mermaid for GitHub/mermaid.live) |
| `pgbot evaluate` | Judge evidence from standard input: findings, incidents, history, verdicts (for programs) |
| `pgbot explain` | Inspect, then have an AI explain the findings in plain language |
| `pgbot explain-finding` | Print the catalogue page for a finding (offline; every report line references one) |
| `pgbot fix add` | Record a fix, proposed or already applied |
| `pgbot fix list` | List fixes with their state and newest verdict |
| `pgbot fix mark` | Say that a fix was applied, and when, or that it was tested on a branch |
| `pgbot fix show` | Show one fix: every check with its numbers, reasons and what else changed |
| `pgbot history` | Look back at a period collected by `pgbot monitor run` |
| `pgbot indexes` | List indexes with zero scans in the observed window (and what NOT to drop) |
| `pgbot init` | Generate the read-only role setup SQL (nothing is executed) |
| `pgbot inspect` | Collect a full in-database health report |
| `pgbot lint` | Schema-only health check (safe on an empty CI database) |
| `pgbot logs` | Read the server log — last N entries, or follow live (experimental) |
| `pgbot logs import` | Classify server log files offline and add them to the local history |
| `pgbot mcp` | Run as an MCP server over stdio (for AI agents like Claude) |
| `pgbot monitor` | Scheduled health checks with native macOS notifications (macOS only) |
| `pgbot monitor check-config` | Validate `monitor run` options, the connection and its permissions, then exit |
| `pgbot monitor edit` | Change the database, schedule or notifications |
| `pgbot monitor health` | Show whether `pgbot monitor run` is collecting (exit 3 if it is not) |
| `pgbot monitor now` | Run a health check immediately |
| `pgbot monitor pause` | Pause scheduled checks (settings are kept) |
| `pgbot monitor resume` | Resume scheduled checks (also repairs a moved pgbot binary) |
| `pgbot monitor run` | Collect continuously in the foreground and keep local history (Linux and macOS) |
| `pgbot monitor status` | Show monitor status, last result and next check |
| `pgbot monitor stop` | Unregister scheduled monitoring (asks whether to delete saved settings) |
| `pgbot monitor test` | Send a test notification |
| `pgbot plan diff` | Compare two plans: structure, estimates, work and time |
| `pgbot plan import` | Sanitize and store one plan |
| `pgbot plan list` | List stored plans, newest first |
| `pgbot plan show` | Show one plan as a tree |
| `pgbot prompt` | Write a review brief for a recommendation, finding or incident (no AI involved) |
| `pgbot queries` | Top queries by total execution time (or --by-calls), from pg_stat_statements |
| `pgbot report` | Full inspection as one self-contained HTML page: pgbot report > report.html |
| `pgbot schema compare` | Structural differences between two servers' snapshots of the same schema (offline) |
| `pgbot schema diff` | What a migration did, from snapshots before and after it (offline) |
| `pgbot schema snapshot` | Print the schema structure as JSON (catalog only, no table data) |
| `pgbot sql explain` | Show a SELECT's query plan and read it in plain English |
| `pgbot sql run` | Run your own SQL read-only (psql-style), as a table or JSON |
| `pgbot tables` | Largest tables by total size, with row counts and scan patterns |
| `pgbot tune` | Config-tuning recommendations from the observed workload (read-only) |
| `pgbot vacuum` | Autovacuum health per table — dead tuples, last run, and whether it's due |
| `pgbot verify request` | Export a request to test one reviewed change |
| `pgbot verify result` | Check and show a runner's result |
| `pgbot waits` | Sample where database time goes — waits, blockers, contention (experimental) |
| `pgbot why` | Explain a regression from baseline history: symptom ← mechanism ← antecedent (offline) |
| `pgbot workbook add-variant` | Add a variant, or extend it (the name "baseline" is the reference) |
| `pgbot workbook compare` | Judge every variant against the baseline |
| `pgbot workbook create` | Start a workbook |
| `pgbot workbook export` | Write a checked copy as Markdown or JSON |
| `pgbot workbook import` | Check a workbook and keep a copy in the local store (for `list` and MCP) |
| `pgbot workbook list` | List workbooks kept in the local store |
| `pgbot workbook note` | Add a note or a link |
| `pgbot workbook show` | Print a workbook as Markdown |

## MCP tools (24)

Served by `pgbot mcp`.

| Tool | What it does |
|---|---|
| `inspect` | Run a read-only health inspection of a PostgreSQL database and return the findings (critical/warning/note), a health score, wait-event profile, unused indexes, and key stats as JSON |
| `unused_indexes` | List indexes with zero scans in the observed window (schema, table, name, bytes), plus whether replication is active — because on a primary these counts are per-node and a replica may still use an index that looks unused here |
| `top_queries` | Top statements from pg_stat_statements ranked by cumulative total execution time, each with its share of total DB exec time (share_pct), call count, and mean ms |
| `analyze_queries` | Explain the 5 queries that take the most time, each in four steps with facts and a rule-based comment: load (share, calls, mean), waits (the query's own wait classes and sample count, from recorded history or a live sample of a few seconds), plan (its largest step, table size, rows read and returned) and fix (what the advisors propose) |
| `vacuum_health` | Autovacuum health per table, ranked by dead tuples: live/dead tuple counts, dead ratio, last autovacuum time, the trigger PostgreSQL computes from this server's settings and per-table overrides, and a 'due' flag |
| `suggest_indexes` | Suggest missing indexes, each VALIDATED by the planner with hypopg — the candidate is created hypothetically (nothing is built), the slow query re-planned, and only surfaced if the planner switches to it with a real cost drop (cost_before/cost_after) |
| `explain_plan` | Return the PLANNER'S plan for a SELECT (plain EXPLAIN, FORMAT JSON) — the query is planned, never executed, in a read-only transaction |
| `compare_to_baseline` | Diff a database's latest baseline snapshot against the one nearest `since_seconds` ago, from the local store (no connection) |
| `why` | Explain a regression from stored baseline history: causal chains — symptom ← mechanism ← antecedent (e.g |
| `schema_of` | Return a table's structure — columns (name/type/nullability), indexes, constraints, and the planner's row estimate |
| `explain_finding` | Return pgbot's catalogue page for a finding id (what it observed, why it matters, how to verify, how to fix, when to ignore, what pgbot cannot see) — so you explain a recommendation with pgbot's words instead of inventing them |
| `index_code_correlation` | For each unused / redundant / invalid index, return a confidence level (catalog_proven = safe to drop from the catalog alone; needs_code_check = actionable only with a code search; inconclusive = do NOT drop on this evidence) and, for needs_code_check, the exact identifiers to grep — camelCase, snake_case, PascalCase, CONSTANT_CASE — plus how to read the result: search FILTER positions only (WHERE/JOIN/ORDER BY/GROUP BY), never SELECT lists |
| `record_index_verdict` | Record an agent's code-search verdict for one index (found_in_code \| not_found_in_code \| inconclusive), keyed by the fingerprint from index_code_correlation |
| `advise` | Run the deterministic advisors and return recommendations with evidence, confidence, basis (workload_evidence = statistics only, planner_validated = hypothetical estimate), risks, SQL to review and rollback |
| `list_advice` | Stored recommendations and their state (new, changed, open, dismissed, reopened, resolved) from the local store |
| `review_brief` | A Markdown review brief for one stored recommendation (adv_…), finding or incident: evidence, inferred cause, plan, existing indexes, missing context, investigation, safety boundaries, how the fix will be confirmed, acceptance tests, rollback |
| `list_plans` | Captured query plans in the local store, newest first |
| `show_plan` | One stored plan as a tree with remarks |
| `diff_plans` | Compare two stored plans: structure change, time change, or evidence missing to tell |
| `workbook` | Optimization workbooks in the local store |
| `evaluate` | Judge evidence you already have, by the same rules as every other PGBot interface: the answer of `pgbot evaluate` |
| `incidents` | Open and recent incidents that `pgbot monitor run` recorded on this machine, the open ones first: severity, times, evidence (measured), role and links (inferred: what explains it, with evidence for and against), message and next step |
| `history` | What `pgbot monitor run` recorded over a time range: database load, waits, statements, blocking trees and metrics, compared with the period before |
| `fix_outcome` | The fixes on record in the local history, with every check of whether they helped in production (after 1h, 24h, 7d): confirmed, no_change, worse or inconclusive, the reasons, and which checks are still to come |

## Kinds of evaluation (11)

Asked with `pgbot evaluate` or the MCP tool of that name; see [evaluate.md](evaluate.md).

| Kind | Version | What it judges |
|---|---|---|
| `analysis` | 1.1.0 | findings and advice from an inspection; the document of `pgbot analyze --stdin` |
| `brief` | 1.0.0 | the text to give to a colleague or a coding agent about a finding, a recommendation or an incident, the parts it was made of, and what was missing; no model is called |
| `fix_outcome` | 1.0.0 | whether an applied fix helped in production: first the periods and statements to read, then from their rows the verdict, the reasons and what else changed |
| `history` | 1.0.0 | a past period from a store's grouped rows: coverage and gaps, load, waits, queries, one statement, blocking, logs, plans, metrics, host |
| `incident_rules` | 1.3.0 | the incident rules in effect after overrides, and which overrides cannot be used |
| `incidents` | 1.3.0 | one step of following a database: a telemetry batch, or the news that none came, and the state of the step before |
| `query_windows` | 1.0.0 | the two periods of a store's history to compare statements over, then from their rows the query_windows of an analysis |
| `verify` | 1.0.0 | verdict and performance outcome of one tested change, from a runner's recorded timings and checks |
| `verify_plan` | 1.0.0 | policy and sample sizes of a test, to be fixed before anything is measured |
| `verify_request` | 1.0.0 | request document that asks a runner to test a recommendation, with its digest |
| `wait_events` | 1.0.0 | what sessions wait for and what to look at next, for the wait events of pg_stat_activity |

## Findings (70)

Reported by `pgbot inspect`, and by `lint` for those that need only the schema.

| Finding | Severity | Critical when | Health category |
|---|---|---|---|
| [`archiving_disabled`](findings/archiving_disabled.md) | warn | downgraded to info on a managed provider | reliability |
| [`archiving_failing`](findings/archiving_failing.md) | critical | downgraded to info on a managed provider | reliability |
| [`archiving_stalled`](findings/archiving_stalled.md) | critical | downgraded to info on a managed provider | reliability |
| [`autovacuum_disabled_on_table`](findings/autovacuum_disabled_on_table.md) | critical |  | reliability |
| [`autovacuum_long_running`](findings/autovacuum_long_running.md) | info |  | reliability |
| [`autovacuum_off`](findings/autovacuum_off.md) | critical |  | reliability |
| [`autovacuum_saturated`](findings/autovacuum_saturated.md) | warn | point-in-time; confirm it holds across runs | reliability |
| [`autovacuum_starved`](findings/autovacuum_starved.md) | warn |  | reliability |
| [`blocking_chains`](findings/blocking_chains.md) | warn | the longest wait reaches 5 minutes | performance |
| [`checkpoints_forced`](findings/checkpoints_forced.md) | warn |  | performance |
| [`checksum_failures`](findings/checksum_failures.md) | critical |  | reliability |
| [`checksums_disabled`](findings/checksums_disabled.md) | info |  | reliability |
| [`collation_version_mismatch`](findings/collation_version_mismatch.md) | warn | the database's default collation is the one that changed | reliability |
| [`connection_saturation`](findings/connection_saturation.md) | warn | at/near max_connections | capacity |
| [`connections_growing`](findings/connections_growing.md) | info |  | capacity |
| [`connections_overprovisioned`](findings/connections_overprovisioned.md) | info |  | capacity |
| [`deadlocks`](findings/deadlocks.md) | info |  | performance |
| [`fk_unindexed`](findings/fk_unindexed.md) | warn |  | indexing |
| [`fsync_off`](findings/fsync_off.md) | critical |  | reliability |
| [`full_page_writes_off`](findings/full_page_writes_off.md) | critical |  | reliability |
| [`high_rollback_ratio`](findings/high_rollback_ratio.md) | warn |  | reliability |
| [`idle_connections_high`](findings/idle_connections_high.md) | info |  | capacity |
| [`idle_in_transaction`](findings/idle_in_transaction.md) | warn | escalates with the number and age of idle-in-transaction sessions | performance |
| [`ignore_checksum_failure_on`](findings/ignore_checksum_failure_on.md) | critical |  | reliability |
| [`index_invalid`](findings/index_invalid.md) | critical | an invalid index is still indisready (maintained on every write); failed-build debris (indisready = false, typically 0 bytes) is warn, and any state is warn while a CREATE INDEX CONCURRENTLY is still building | indexing |
| [`int4_identity_column`](findings/int4_identity_column.md) | warn | the column is int2 (wraps at 32767) | capacity |
| [`io_timing_off`](findings/io_timing_off.md) | info |  | performance |
| [`long_running_transaction`](findings/long_running_transaction.md) | warn |  | performance |
| [`low_cache_hit`](findings/low_cache_hit.md) | warn |  | performance |
| [`low_hot_update_ratio`](findings/low_hot_update_ratio.md) | warn |  | performance |
| [`mxid_wraparound`](findings/mxid_wraparound.md) | warn | multixact age past the critical threshold | capacity |
| [`never_analyzed`](findings/never_analyzed.md) | warn |  | performance |
| [`partition_seq_scan_heavy`](findings/partition_seq_scan_heavy.md) | warn |  | indexing |
| [`pg_stat_statements_missing`](findings/pg_stat_statements_missing.md) | info |  | performance |
| [`pgaudit_double_logging`](findings/pgaudit_double_logging.md) | info |  | security |
| [`pgaudit_logs_parameters`](findings/pgaudit_logs_parameters.md) | warn |  | security |
| [`pgaudit_silent`](findings/pgaudit_silent.md) | warn |  | security |
| [`pgss_entries_evicted`](findings/pgss_entries_evicted.md) | warn |  | performance |
| [`prepared_xact_abandoned`](findings/prepared_xact_abandoned.md) | warn | a prepared (2PC) transaction open over an hour | reliability |
| [`query_slowdown`](findings/query_slowdown.md) | warn |  | performance |
| [`random_page_cost_high`](findings/random_page_cost_high.md) | warn |  | performance |
| [`recovery_conflicts`](findings/recovery_conflicts.md) | warn |  | reliability |
| [`redundant_indexes`](findings/redundant_indexes.md) | info |  | indexing |
| [`replica_behind`](findings/replica_behind.md) | warn |  | reliability |
| [`replica_disconnected`](findings/replica_disconnected.md) | warn |  | reliability |
| [`replica_identity_missing`](findings/replica_identity_missing.md) | critical |  | reliability |
| [`replica_lag_time`](findings/replica_lag_time.md) | warn | replay lag past the critical threshold | reliability |
| [`replication_slot_inactive`](findings/replication_slot_inactive.md) | warn | retained WAL past the critical size, or WAL the slot needs is gone or about to go | reliability |
| [`rls_without_policy`](findings/rls_without_policy.md) | info |  | security |
| [`security_definer_search_path`](findings/security_definer_search_path.md) | warn |  | security |
| [`seq_scan_heavy`](findings/seq_scan_heavy.md) | warn |  | indexing |
| [`sequence_exhaustion`](findings/sequence_exhaustion.md) | warn | recorded position is ≥90% toward the effective terminal bound, or it is past half and the bound is less than 30 days away | capacity |
| [`stale_statistics`](findings/stale_statistics.md) | warn |  | performance |
| [`stale_stats_window`](findings/stale_stats_window.md) | info |  | performance |
| [`statement_timeout_unset`](findings/statement_timeout_unset.md) | info |  | reliability |
| [`subscription_errors`](findings/subscription_errors.md) | warn |  | reliability |
| [`subscription_worker_down`](findings/subscription_worker_down.md) | warn |  | reliability |
| [`sync_rep_degraded`](findings/sync_rep_degraded.md) | critical |  | reliability |
| [`table_bloat`](findings/table_bloat.md) | warn |  | capacity |
| [`table_exposed_without_rls`](findings/table_exposed_without_rls.md) | warn | anon can write to one of the tables | security |
| [`table_never_vacuumed`](findings/table_never_vacuumed.md) | warn |  | reliability |
| [`txid_wraparound`](findings/txid_wraparound.md) | warn | XID age past the critical threshold (approaching the 2.1B wall) | capacity |
| [`unused_indexes`](findings/unused_indexes.md) | warn |  | indexing |
| [`vacuum_horizon_blocked`](findings/vacuum_horizon_blocked.md) | warn | the pinned XID age grows large (dimension escalates from storage to risk) | reliability |
| [`view_bypasses_rls`](findings/view_bypasses_rls.md) | warn |  | security |
| [`wait_io_bound`](findings/wait_io_bound.md) | warn |  | performance |
| [`wait_lock_contention`](findings/wait_lock_contention.md) | warn |  | performance |
| [`wait_lwlock_pressure`](findings/wait_lwlock_pressure.md) | warn |  | performance |
| [`work_mem_low`](findings/work_mem_low.md) | warn |  | performance |
| [`work_mem_overcommit`](findings/work_mem_overcommit.md) | warn |  | capacity |

## Schema changes (18)

Reported by `pgbot schema diff` and `schema compare`; `<object>` is table, view, matview or sequence.

| Change |
|---|
| `<object>_created` |
| `<object>_dropped` |
| `column_added` |
| `column_dropped` |
| `column_renamed` |
| `column_type_changed` |
| `constraint_validated` |
| `constraint_validated_on_existing_table` |
| `extension_created` |
| `extension_dropped` |
| `extension_updated` |
| `index_created_on_existing_table` |
| `index_dropped` |
| `index_invalid` |
| `not_null_added` |
| `table_dropped` |
| `table_renamed` |
| `table_rewritten` |

## Advice (21)

Given by the four advisors, `pgbot advise --kind index`, `query`, `vacuum` and `plan`.

| Advice | What it says |
|---|---|
| `index.duplicate` | Two indexes with the same definition. |
| `index.foreign_key` | A foreign key without an index on the referencing side. |
| `index.invalid` | An index left invalid by a failed concurrent build. |
| `index.low_use` | An index with very few scans for what it costs. |
| `index.missing` | An index that a query filtering or sorting this way would use; planner-checked where HypoPG is installed. |
| `index.overlapping` | An index whose work another one already does. |
| `index.unused` | An index without a scan in a long enough window. |
| `plan.estimate_miss` | A step whose row estimate is far off, where the error starts. |
| `plan.filter_discard` | A scan that reads many rows only to discard them. |
| `plan.repeated_step` | A step that runs very many times. |
| `plan.spill` | A sort or hash that did not fit in work_mem. |
| `query.more_calls` | A statement that costs more because it runs more often. |
| `query.new_load` | A statement that was not there before and takes a noticeable share. |
| `query.slower_per_call` | A statement that takes longer per call than in the period before, with the likely cause. |
| `query.spills_every_call` | A statement that writes temporary files at every call. |
| `vacuum.analyze_overdue` | Planner statistics older than the table's changes allow. |
| `vacuum.autovacuum_disabled` | Autovacuum turned off, for a table or everywhere. |
| `vacuum.freeze_overdue` | A table close to a forced anti-wraparound vacuum. |
| `vacuum.horizon_blocked` | Something old keeps vacuum from removing dead rows. |
| `vacuum.overdue` | A table past its autovacuum threshold. |
| `vacuum.trigger_too_late` | A table whose settings start autovacuum late for its size. |

## Incident rules (20)

Evaluated by `pgbot monitor run`; the limits can be changed, see [configuration.md](configuration.md#incident-rules).

| Incident rule | Title | Severity | Opens at | Critical at | For | What it watches |
|---|---|---|---|---|---|---|
| `signal_loss` | No data from the collector | critical | 180 seconds | – | 0 s | No live batch arrived for this long. |
| `source_unreachable` | Database unreachable | critical | 1 seconds | – | 30 s | The collector runs but cannot connect to the database. |
| `connection_saturation` | Connections near the limit | warn | 0.85 ratio | 0.95 | 60 s | Client connections as a share of the slots open to ordinary roles. |
| `sustained_blocking` | Sessions blocked | warn | 30 seconds | 300 | 0 s | The longest wait behind one root blocker. |
| `long_idle_transaction` | Transaction left idle | warn | 300 seconds | 3600 | 0 s | The longest time a session has been idle inside a transaction. |
| `long_transaction` | Transaction open for long | warn | 300 seconds | – | 0 s | The oldest client transaction. One that is mostly idle counts as left idle instead. |
| `query_regression` | Query slower than usual | warn | 2 times baseline | 10 | 120 s | Time per call against the query's own baseline. |
| `slow_query` | Slow query | warn | 500 milliseconds | 5000 | 300 s | Time per call of a statement that runs often. |
| `query_call_spike` | Query called far more often than usual | info | 5 times usual rate | – | 300 s | Calls per second against the query's own baseline, after the growth of the other statements is taken out. |
| `low_cache_hit` | Low cache hit ratio | warn | 0.1 miss ratio | – | 600 s | Share of block reads that shared_buffers did not serve. |
| `temp_file_spill` | Queries spill to disk | warn | 10485760 bytes per second | – | 600 s | Temporary files written by sorts and hashes. |
| `wal_spike` | Unusual amount of WAL | info | 3 times usual rate | – | 300 s | WAL written against its own average of about a day. |
| `deadlocks` | Deadlocks detected | warn | 1 deadlocks | – | 0 s | Deadlocks the server counted in one interval. |
| `replication_lag` | Replica behind | warn | 268435456 bytes | 4294967296 | 120 s | WAL that the furthest-behind replica has not replayed. |
| `freeze_risk` | Transaction ID age high | warn | 1000000000 transactions | 1600000000 | 0 s | Age of the oldest unfrozen transaction or multixact ID. |
| `low_disk_space` | Disk nearly full | warn | 0.9 ratio | 0.95 | 60 s | Used share of the file system with the data directory, and of the one with WAL. Needs host metrics. |
| `wal_archiving_failed` | WAL archiving fails | critical | 1 failed attempts | – | 90 s | Failed attempts to archive a WAL file. |
| `slot_retains_wal` | Unused slot keeps WAL | warn | 536870912 bytes | 8589934592 | 120 s | WAL that the furthest-behind inactive replication slot keeps on disk. |
| `replica_disconnected` | Replica disconnected | warn | 1 replicas | – | 300 s | Connected replicas fewer than usual. Usual is a number that held for an hour. |
| `critical_finding` | Critical finding | critical | 1 findings | – | 0 s | A critical finding of the periodic inspection that no other rule covers, one incident for each finding and object. |

## Metrics (44)

Collected over time by `pgbot monitor run`. Statements, waits, blocking, log events, plans and host values are kept as records beside them.

| Metric | Unit | Kind | Split by |
|---|---|---|---|
| `collector_polls` | polls | delta | result |
| `collector_sql_time` | milliseconds | delta |  |
| `host_cpu_busy` | ratio | gauge |  |
| `host_cpu_iowait` | ratio | gauge |  |
| `host_disk_read` | bytes per second | gauge | device |
| `host_disk_read_ops` | operations per second | gauge | device |
| `host_disk_write` | bytes per second | gauge | device |
| `host_disk_write_ops` | operations per second | gauge | device |
| `host_fs_available` | bytes | gauge | fs |
| `host_fs_total` | bytes | gauge | fs |
| `host_memory_available` | bytes | gauge |  |
| `host_memory_total` | bytes | gauge |  |
| `host_swap_used` | bytes | gauge |  |
| `pg_archive_failures` | failures | delta |  |
| `pg_blocked_sessions` | sessions | gauge |  |
| `pg_blocks_hit` | blocks | delta |  |
| `pg_blocks_read` | blocks | delta |  |
| `pg_checkpoints` | checkpoints | delta | type |
| `pg_commits` | transactions | delta |  |
| `pg_connections_max` | connections | gauge |  |
| `pg_connections_usable` | connections | gauge |  |
| `pg_connections_used` | connections | gauge |  |
| `pg_covered` | seconds | delta |  |
| `pg_database_size` | bytes | gauge |  |
| `pg_dead_tuples` | tuples | gauge |  |
| `pg_deadlocks` | deadlocks | delta |  |
| `pg_live_tuples` | tuples | gauge |  |
| `pg_load` | seconds | delta | wait_class |
| `pg_longest_idle_in_transaction` | seconds | gauge |  |
| `pg_longest_transaction` | seconds | gauge |  |
| `pg_mxid_age` | multixacts | gauge |  |
| `pg_replicas` | replicas | gauge |  |
| `pg_replication_lag` | bytes | gauge |  |
| `pg_rollbacks` | transactions | delta |  |
| `pg_sessions` | sessions | gauge | state |
| `pg_sessions_waiting` | sessions | gauge |  |
| `pg_slot_retained_wal` | bytes | gauge | active |
| `pg_statement_calls` | calls | delta |  |
| `pg_statement_time` | milliseconds | delta |  |
| `pg_temp_bytes` | bytes | delta |  |
| `pg_temp_files` | files | delta |  |
| `pg_up` | bool | gauge |  |
| `pg_wal_bytes` | bytes | delta |  |
| `pg_xid_age` | transactions | gauge |  |
