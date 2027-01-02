# Changelog

All notable changes to pgbot are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/), and the project aims for
[Semantic Versioning](https://semver.org/). The `--json` contract is versioned
separately by `model.SchemaVersion` (currently 1.8.0).

## [Unreleased]

### Added
- `pgbot ai title --json`: short titles (3–8 words) for SQL statements given as JSON on
  stdin, for front ends that name queries. Literals are masked again before sending, at
  most 20 statements go in one request, no database is contacted, and a remote provider
  needs `--yes`. A small model is used at the providers' own endpoints
  (`claude-haiku-5-5`, `gpt-5-mini`, `gemini-flash-latest`) with a low reasoning effort,
  falling back to the configured model if it is refused; `PGBOT_AI_TITLE_MODEL` and
  `PGBOT_AI_TITLE_REASONING_EFFORT` override. Other endpoints use the configured model.

## [0.13.1] - 2026-12-31

### Security
- Built with Go 1.27.5, which fixes GO-2026-7049, GO-2026-7051 and GO-2026-7052 in the
  standard library's `net/http`. 0.13.0 was built with Go 1.27.4. pgbot's own code is unchanged.

### Fixed
- `nix build` builds the checkout it is run in, and the packaged version is 0.13.0. It
  fetched 0.9.0 before, whose tests no longer pass.

## [0.13.0] - 2026-12-29

Security release, and everything since 0.11.1. Update if you use `pgbot sql explain`,
`pgbot advise` or the MCP server, if you connect through a pooler, or if you share, store or
send pgbot's output. The fixes were prepared as 0.11.2, which was not released on its own.

### Security (prepared as 0.11.2, released here)
- `pgbot sql explain`, `pgbot advise` and the MCP tools `explain_plan` and
  `suggest_indexes` could run functions of the inspected database. PostgreSQL evaluates
  `IMMUTABLE` and `STABLE` functions with constant arguments while it plans a query, so
  the plan-only `EXPLAIN` ran them with the rights of pgbot's role. Such a query is now
  refused and the function is named. `advise` says which queries it left out for this
  reason. `SECURITY.md` lists what the check cannot see. Connect with a `pg_monitor`
  role, not as a superuser.
- Query text could keep a literal value readable in reports, `--json`, the baseline
  store and text sent to an AI provider: after a quote inside a quoted identifier
  (`"it's"`) or inside another kind of quote, and when PostgreSQL had cut the statement
  short inside a literal. pgbot now reads quotes the way the server does and masks a cut
  literal to its end. Numbers such as `1e10`, `1_000_000` and `0xFF` are masked too.
  Baselines stored by an earlier version are not rewritten.
- Query text could show the value of a setting that was written without quotes or in
  double quotes: `SET my.token TO "abc"`, `SET my.token = abc`, `ALTER ROLE … SET …`.
  An application can keep a secret there. pgbot masks what a setting is set to, in the
  server log's messages too, and keeps its name.
- `pgbot logs --json`, and the errors of `pgbot sql explain` and of the MCP tools
  `explain_plan` and `schema_of`, could show values that the server quotes in its own
  error text, such as `Key (email)=(...) already exists` or `invalid input syntax for
  type integer: "..."`. They are masked now; column and constraint names stay. Text that
  a function raises itself (`RAISE`) has no known form: only its literals and numbers
  are masked. `pgbot logs` without `--json` prints the server's lines unchanged, as before.

### Fixed: limits stay with pgbot behind a pooler
- Through a transaction pooler such as PgBouncer or PgDog, pgbot left its 15-second
  statement timeout, and with older versions of PgBouncer its read-only mode, on server
  connections that the application got next. Long statements of the application were
  cancelled, or its writes refused. Behind a pooler pgbot now sets its limits for each of
  its own transactions only. This also holds for a pooler that refuses pgbot's test
  parameter in its own words or by closing the connection, such as Amazon RDS Proxy.

### Added: the top queries, explained
- `pgbot queries --analyze` explains the 5 queries with the most time in four steps, each with its
  facts and a comment that follows from a rule: load, the query's own waits, the largest step of
  its plan, and the fix the advisors propose. A headline says how much of the time they cover.
- Waits come from the history of `pgbot monitor run` when it has the query, else from a live sample
  of 5 seconds. Fewer than 20 samples are reported as too few.
- The plan is a captured one, or the planner's own; the query is never executed. Without a plan it
  says why. A blocked query gets its root blocker named, and no index proposed.
- `--json` emits the document (`schema/pgbot-query-analysis-1.0.0.json`); the MCP tool
  `analyze_queries` returns the same.

### Fixed: a Seq Scan is judged by the rows it reads
- `pgbot sql explain` and `explain_plan` looked at the rows a scan returns. A selective filter on a
  large table, the missing index, got no remark, and a scan that returns most of its table was
  advised to use an index. They now compare with the size of the table.

### Added: one cause, one message
- A forgotten transaction that blocks 50 clients opened three incidents, and the one about
  connections advised to look for idle ones. `monitor run` now links incidents by session,
  statement and time: each has a `role` (cause, symptom, independent) and `links` with evidence for
  and against, confidence and alternatives. The next step shown is that of the cause.
- `evaluate` answers `notices` for `incidents` (version 1.2.0): one message for each problem, which
  is updated when its cause is found later. stderr of `monitor run` follows them.
- The transaction of a root blocker opens its own incident, as the cause. Before, it was hidden
  while it blocked somebody.
- A statement that does not wait for locks is judged also while others do.

### Added: a slower query names the index it lost
- When a statement gets slower because an index was dropped, the incident names the index, with the
  evidence, the confidence and what else it could be. The next step is about that index. Before, it
  only said to compare plans. `evaluate` kind `incidents` (version 1.3.0) takes `changes`,
  `statements` and `plans` for it and answers `change` in the notice.

### Fixed: a long lock queue has one root
- Sessions that queue for one row wait for the holder and for everybody ahead, so the pairs grow
  with the square of the queue. `monitor run` stopped at its limit in the middle of a look, and a
  waiter whose blockers were cut off was reported as a second root blocker (from about 45 clients
  in a minute, or 63 in one look). A look is now kept with every waiter and every root, or left
  out whole and counted as dropped. Batches from older collectors are judged without the look
  that was cut.

### Added: did the fix help?
- `pgbot fix add`, `mark`, `list` and `show` keep what was done about a problem in the local
  history, linked to an incident or a recommendation. They open no connection.
- `pgbot monitor run` judges an applied fix after 1 hour, 24 hours and 7 days: `confirmed`,
  `no_change`, `worse` or `inconclusive`, with the numbers, whether a new index is used, its size
  and what writes cost, and everything else that changed in the period. A fix whose problem
  returns is `reopened`. A proposed index or setting is marked applied when an inspection sees it.
- `evaluate` answers the same question for other stores: the kind `fix_outcome`.

### Added: what a wait event means
- `evaluate` kind `wait_events`: a sentence on what the session waits for and what to look at next,
  for the common events of PostgreSQL 14 to 19. Others are explained by their type, and a name
  pgbot does not know is said to be unknown.

### Added: a brief for every finding and incident
- `evaluate` answers the kind `brief`: the text to paste into a coding agent, the parts it was
  made of, and in `unknown` what was missing. It takes a finding, a recommendation or an incident,
  and what else is known: the inspection, statements, a captured plan, a fix and its checks.
- The brief now has the incident with its measured evidence, the inferred cause apart from it
  (evidence for and against, confidence, other explanations), the captured plan, the existing
  indexes of the affected tables, and how the fix will be confirmed, with the `pgbot fix add`
  command that records it.
- `pgbot prompt` and the MCP tool `review_brief` give the same, with what the history of
  `pgbot monitor run` has. They also take an incident: `pgbot prompt sustained_blocking`.

### Added: an agent sees the history
- Three read-only MCP tools over what `pgbot monitor run` recorded: `incidents`, `history` (load,
  waits, queries, blocking, metrics) and `fix_outcome`. They open no connection, are limited to
  50 rows a list and 64 KiB, and name in `left_out` what did not fit. Without a history they say
  that nobody collected, not that nothing happened.

### Changed: a brief names no roles
- `pgbot prompt` and `review_brief` replace role and application names and the constants in index
  definitions, as `monitor run` does: the text is made to be handed on. SQL from which a constant
  was removed says so.

### Changed: waiting for a block is I/O
- When several sessions need the same block, one reads it and the others wait. PostgreSQL
  reports them as `IPC:BufferIO` (`BufferIo` from 17 on), and pgbot counted them as neither
  I/O nor anything else, so a server that mostly waited for reads got no finding. They are
  `IO` now in `inspect`, `waits`, `why --duration`, `monitor run` and `wait_io_bound`. The
  event keeps PostgreSQL's name (`IPC:BufferIo`).
- History written by older versions is counted the same way when it is read, so the update
  does not look like a change of the workload. `evaluate` needs `wait_event` in the rows of
  `load` for that; without it the answer has a `remark`.

### Changed: memory and CPU are not guessed
- `work_mem_overcommit` multiplied `work_mem` by `max_connections` and compared it with
  `effective_cache_size`, which is no memory. It now takes the most active sessions seen,
  `hash_mem_multiplier` and the measured memory of the host, and says what was observed and
  what is assumed. The memory comes from `pgbot monitor run --host`. Without it there is no
  finding: `inspect` and `tune` list the question as not checked, with the estimate.
- `inspect --json` has `active_peak` and `host_memory` for that.
- Active sessions without a wait event are shown as "No reported wait" in the terminal, the
  HTML report, `waits`, `why --duration` and AI prompts, no longer as CPU, which nobody
  measured. In `--json` the type is still `CPU` and the cause of `why` still `cpu_saturated`.

### Added: security findings
- `table_exposed_without_rls`: `anon` or `authenticated` can reach a table without row level
  security. Critical when `anon` can write to it, else a warning.
- `rls_without_policy` (note): row level security is on and no policy lets anybody in.
- `view_bypasses_rls` (warning, PostgreSQL 15 and later): a view without `security_invoker`, or
  a materialized view, is open to these roles.
- `security_definer_search_path` (warning): a `SECURITY DEFINER` function has no `search_path`.
- The first three need a role named `anon` or `authenticated`. Elsewhere they are
  `not_applicable` in `security.checks` of `--json`, which is not a pass.
- They need only the catalog, so `lint` reports them too. **A pipeline that passed can fail after
  this update** without a change to its migrations. The findings are real; `[[ignore]]` takes
  one table, view or function each, and `--fail-on-new` compares with a base report that was
  written again with this version.
- Each lists at most 50 objects, and `unlisted` in `--json` counts the rest. Ignoring every
  listed object does not hide the others. An `[[ignore]]` object may name an array type, as in
  `app.f(integer[])`.

### Added: incidents
- `pgbot monitor run` follows problems over time and keeps incidents in `history.db`. It
  logs one line when one opens, gets worse or ends, and `pgbot history incidents` lists
  them. Limits are set in `.pgbot.toml` (`[incidents.<kind>]`); `--config` names the file.
- Rules for a disk nearly full, failing WAL archiving, WAL kept by an inactive slot, and a replica
  that disconnected. Any other critical finding of the periodic inspection opens an incident of
  its own (`critical_finding`), which ends only when a later inspection has read the same data.
- `pgbot evaluate` has two more kinds: `incidents` and `incident_rules`. Critical findings are
  followed when the caller sends `follow_findings`, see `docs/evaluate.md`.
- The metric `pg_replicas` no longer counts a running `pg_basebackup`.
- `--json` says whether the catalog and the narrow identity columns could be read (`schema_read`,
  `sequences.narrow_identity_read`).
- Batches carry `pg_connections_usable` and `backend_type` of sessions that are no clients.
  A receiver that checks metric names must know the new one before collectors are updated.

### Changed: faster on large schemas
- pgbot's own catalog queries run with `jit = off`. On 5,000 tables PostgreSQL spent more
  time compiling them than running them: an inspection's work beyond its sampling window
  fell from 1.6 to 0.9 seconds. Statements of `pgbot sql run` keep the server's setting.
- `docs/reference.md` lists every command, MCP tool, finding, advice, incident rule and metric.

### PostgreSQL 19
- PostgreSQL 19 is supported and tested like 16 to 18. HypoPG is packaged for it, so
  `advise` works too.
- `locks.totals` in `--json` holds the server's own counters of lock waits
  (`pg_stat_lock`, 19+) per lock type, with the time of their last reset. The terminal
  shows them under the sessions blocked now. They are totals, and no finding uses them.
  Older versions give the reason why they are missing.
- Fixed on 19: logical subscriptions could not be read at all, so their errors went
  unnoticed (`sync_error_count` was split in two); `pgbot logs` did not recognize
  completed checkpoints; `wait_lwlock_pressure` missed contention on buffer content, which
  19 reports as `Buffer:*` (the load history keeps it in the class `LWLock`); a `REPACK`
  in progress was shown as `cluster`.
- On 17 and newer a subscription is listed once, also while it copies sequences or
  applies a transaction in parallel.

### Changed severity
- `blocking_chains` was `critical` for a wait of any length. It is now `info` below 30
  seconds, `warn` from there on or when the wait is not known, and `critical` from 5
  minutes. A pipeline with `--fail-on critical` passes where it failed before.
- `txid_wraparound` and `mxid_wraparound` become `critical` at 1.6 billion.

### Changed exit code: `--fail-on-new`
A pipeline that passed can fail after this update, without a change to the migration
or the base report. The new failures are real.

- `lint` and `inspect` with `--fail-on-new` exit non-zero when a table that already had
  an unindexed foreign key gets another one, also when an old one was fixed at the same
  time. Before, the finding was taken for an old one and the run passed. The same goes
  for a second narrow identity column of a table and another collation whose version
  changed.
- Rows are told apart by the columns, column or collation name (`row_keys` in `--json`),
  not by sizes or counts in the text. A base report of an older version has no
  `row_keys`: those rows are compared by count per object, and stderr says so. Write
  the base report again to compare exactly.

### Health score
- `inspect --json`, `analyze`, `advise --kind … --json`, MCP `inspect`, the terminal, the
  HTML report and `monitor` show one `health_score`: the score, a state in words, what
  could not be seen, and five categories with the findings that cost points: performance,
  indexing, reliability, capacity and security. Every finding belongs to exactly one.
  `--json` → **1.8.0**, the analysis documents → **1.1.0** (additive).
- A category whose evidence could not be read has no score and is `unknown`. An inspection
  from an older version has no evidence for security, so its state is at most `good`.
- The formula is the old one (10 / 3 / 1 per critical, warning and note) with one change:
  a warning with a confidence under 0.5 costs 1 instead of 3, so some scores rise by 2.
- An open critical finding makes the state `critical` at any score. Without the
  database's counters and sessions there is no score any more ("not graded"), where an
  empty report used to read 100/100.
- Under `--all-databases` a database's score counts the cluster-wide findings that are
  listed only once, so it is the same as when the database is inspected alone.

### Added
- `outlook` in `--json`: days until a sequence runs out, database size in 30 and 90 days,
  connections that only rise, and the used share of the transaction-id limits, from
  earlier runs in the local store or from `history` in the input of `analyze`.
- `sequence_exhaustion` also counts the date: a warning under 180 days, critical under 30
  days once half the range is used.
- `replication_slot_inactive` is critical when `wal_status` is `unreserved`.
- New notes `connections_growing` and `idle_connections_high`.
- Every finding names its `category`.
- `fk_unindexed` and `index_invalid` carry `fix`: the statement for review with every name
  quoted, its risk, and what to check first. It is in `--json`, the terminal, the HTML
  report and `pgbot prompt`. No statement is given where it cannot be stated exactly.
- `analyze` keeps the suppressions marked in the snapshot.
- `pgbot evaluate` has the kind `history`: a program that keeps collected batches in a
  store of its own sends grouped rows and gets the sections of `pgbot history` back. The
  request is described in `docs/evaluate.md`, the defaults in `--describe`.
- `pgbot history --json` (schema 1.1.0) says when a statement ran inside a function
  (`top_level`), which plan a statement had before its shape changed
  (`previous_plan_id`), and gives each gap and missing comparison a `code`.

### Query advice
- `pgbot evaluate` has the kind `query_windows`: another store gets the same comparison
  of statements, with the same remarks on gaps and dropped records.
- A statement that also runs inside a function is compared once for each, and the time
  inside the function no longer counts twice in shares. The advice says which it is.

### Changed in `pgbot history`
- `calls` and `total_ms` are null in `--json`, no longer 0, for a statement without
  `pg_stat_statements` counters; `mean_ms` is then null, no longer left out.
  `hidden_housekeeping` and `seconds_by_class` are always there.
- A statement that ran both by itself and inside a function is two rows. The time inside
  functions is part of the caller's and no longer counts twice in `total_ms` and in what
  is not listed.
- Time in the future is not a gap, and an open bucket is measured up to now only.
- A gap before the first batch says that collection had not started.
- Where only hours are kept, the period ends on a whole hour, like the one it is compared
  with. It used to be compared with hours cut in half.
- The load chart uses finer steps (up to 120 points) for periods above two hours.
- With `--category`, hidden events that name no database are counted for that category.
- The collector counts as running for 3 minutes after its last batch, not 2.5.

### Fixed
- Behind a transaction pooler (PgBouncer, PgDog, Supabase `:6543`, Neon `-pooler`) pgbot no
  longer changes the session. Its read-only mode and its 15-second statement timeout stayed
  on server connections that the application got next, whose writes could then fail. pgbot
  sets both per transaction now. `scripts/topologies.sh` tests this with real poolers.
- The "checked" line of `inspect` no longer lists a subsystem the role could not read, or
  deadlocks when the server counted some and no earlier run says when.
- The periodic inspection inside the batches of `monitor run` (`--push`, `--ndjson`, the
  spool and `history.db`) held role names, application names, standby addresses, constants
  of index and constraint definitions, and setting values such as `primary_conninfo`. They
  are now numbered or left out, as `docs/monitor-run.md` promises. Role names and unquoted
  setting values are also removed from utility statements (`GRANT`, `SET ROLE`). What an
  older collector has already written to a history file or its spool, or sent, is not
  cleaned: delete it there if it matters. `inspect` and `activity` still show everything
  to the person at the terminal, and `inspect` keeps its own comparison file unchanged.
- `pgbot analyze --stdin` applies the same rules to the document it reads, so its answer
  holds no such value even when an older collector sent it.
- `sync_rep_degraded` no longer reports missing standbys, as critical, when the list of
  standbys could not be read.
- `vacuum_horizon_blocked` no longer blames a logical slot that holds only `catalog_xmin`
  for dead rows in user tables. It names the holder that does block them; if there is
  none, it is an `info` about the system catalogs. Near the wraparound limit it stays
  `critical`. `table_bloat` points to it only when user tables are held back.
- `pgbot workbook compare` takes the spread of the runs into account. A variant wins, or
  is called slower, only when the difference is larger than its 95% margin. With no
  `--stddev-ms` on one side, or fewer than 5 runs, the answer is "not decided" with the
  reason (new standing `not_decided` in `--json`). Old workbook files still open; one
  without a recorded spread no longer has a winner.
- `pgbot logs` on PostgreSQL 16 and older names the grants that are missing for
  `pg_current_logfile()`, not only the one for reading the file.
- `monitor run` keeps reporting a missing `pg_monitor` once sessions were hidden,
  instead of turning healthy whenever nobody else is connected.
- `pgbot advise` no longer reports "a good sign" when it could not plan some of
  the slow queries. A role with only `pg_monitor` has no `SELECT` on application
  tables, and that failure used to be dropped silently. The report, `--json` and
  MCP `suggest_indexes` now count those queries, their share of SELECT time and
  the reason (`not_planned`, advise schema 1.1.0).
- `pgbot advise --json` holds `database` and `available`, as its schema always said,
  and prints a document with the reason when the advisor cannot run. It used to
  print nothing.
- Vacuum advice and `vacuum_horizon_blocked` no longer blame sessions of other
  databases, running vacuums, or (advice only) a logical slot that holds back system
  catalogs alone: none of them keeps dead rows of your tables.
- Index advice: an index that differs in NULLS order is no duplicate, one partition's
  part of a partitioned index is never proposed for dropping, a partitioned index is
  dropped without CONCURRENTLY, and an unused index is not given an age.
- Query comparison: a query that newly enters the stored list no longer looks slower,
  and a rare baseline no longer gives an infinite ratio.
- A stored plan whose statement held a line comment or two dollar-quoted texts was
  refused as edited after it was exported and read again.
- `workbook`: timings of a replaced text no longer count for the new one.
- `verify request` also asks before it exports constants in the rollback.
- Names from the server can no longer send control characters to the terminal.
- `monitor run` lost the log records of a poll, uncounted, when a later read of the same
  poll failed, for example at a timeout while working off a backlog.
- History put the load and coverage totals of each batch (`pg_load`, `pg_covered`) into
  the following minute. Average active sessions were not affected.
- A jump of the local clock no longer deletes the collected history as expired.
- Load is no longer counted twice when the database server's clock is set back.
- A correction of the collector machine's clock no longer produces a batch in the future.
- `--push`: batches of a database whose clock is minutes behind were all marked as late,
  which receivers ignore for alerts, and dropped when it was a day behind.
- `--push`: large captured plans no longer cost the whole batch.
- `monitor run` refused to start for ever after its database had been created anew at the
  same address. It now stops once and then collects it as a new target.
- Plain text server logs written with `log_error_verbosity = verbose` are classified; before,
  every record in them was of unknown kind and no plan was captured.
- A new baseline store is created readable by its owner only, as the history file was already.
  An existing file keeps its mode.
- `monitor run` on a server with more than 20,000 distinct statements could count PGBot's own
  statements as the application's.
- Plain text logs without a session id: equal records of one process in the same millisecond
  could be stored as one, after a restart or with another process's record in between.
- After the database server's clock was set back, history could claim full coverage although
  minutes were missing.
- The history's `-wal` file shrinks back to 8 MB after a large write.
- Text, SARIF and JUnit name the objects of a finding, up to ten. With
  `--fail-on-new` they name and count only the new ones: "1 new foreign key(s)
  without a supporting index, new: public.refunds" instead of "2 foreign key(s)"
  at "cluster". JSON keeps every field and adds `new_objects`. Space to reclaim is
  added up for the new indexes only.
- SARIF results point to a file (`physicalLocation`), which GitHub documents as required
  and earlier versions left out: `.pgbot.toml`, or the file given with `--sarif-file`
  (action input `sarif-file`). The object names stay in `logicalLocations`. This follows
  GitHub's documentation; an upload to GitHub was not tried.
- SARIF of a suppressed finding contained `null` members, which SARIF 2.1.0 does not allow.
- SARIF results carry `partialFingerprints.primaryLocationLineHash`, made of the
  finding and its single object. GitHub documents that it recognizes an alert by this
  value and the rule id, so an alert now stays the same when a finding gains an object.
  Earlier versions sent none, and GitHub does not document how it matches those:
  existing alerts may be closed and opened once more after the update.
- The lock wait gauge no longer says `ok` when sampled sessions waited on locks but
  none was blocked at the end of the window.
- `pgbot advise` finds the index missing behind `ORDER BY … LIMIT`, looks only at
  the connected database, and leaves out pgbot's own statements.
- `pgbot ask` answers the question that was asked. It used `explain`'s
  whole-report prompt, so every question got the same health summary. It also
  sees the top statements by total time, so questions about a query id can be
  answered.

### Added
- `pgbot evaluate` and the MCP tool `evaluate`: one versioned interface to PGBot's
  judgement for other programs. Evidence goes in as JSON, findings, advice and verdicts come
  out, with no connection, configuration or state. `--describe` lists the kinds and their
  default thresholds. See `docs/evaluate.md`; `testdata/scenarios` holds shared examples.
- The verdict on a tested change (kind `verify`) is now decided here, from the timings and
  checks a runner recorded, so any runner reaches the same one.
- `scripts/oss-only.sh` shows that pgbot alone, on a network without a way out, answers every
  diagnostic question.
- `pgbot monitor run --connect-socket PATH` connects through a local forwarder
  while TLS keeps checking the real host; `--status-file PATH` reports the
  collector's state from the start, also when the database was never reached;
  `--collector-id NAME` keeps a collector's name when it is replaced.
- `pgbot ask --markdown` formats the answer for chat front ends.
- `pgbot advise --kind index|query|vacuum|plan|all`: advisors with evidence,
  confidence, risk, SQL to review and rollback, and a list of what could not be
  checked. `advise list|show|dismiss|reopen` keep their state. Plain
  `pgbot advise` keeps its options and output.
- `pgbot analyze --stdin` runs the same analyzers on a versioned JSON document,
  without a database or the local store.
- `pgbot plan import|list|show|diff` for captured plans, with constants removed
  before anything is stored.
- `pgbot workbook` records one query's optimization in one file.
- `pgbot verify request|result` exchange files with an external test runner.
- `inspect` and `advise --kind query` compare periods of the `pgbot monitor run`
  history when there is one, say so, and state how much of each period was
  observed. `--no-store` reads no history; `--history` names another file.
- For a query that got slower or busier, the advice names the last captured plan
  before the change and the first after it, says whether the structure changed,
  and prints the `pgbot plan diff` command. `plan show` and `plan diff` also find
  the plans `monitor run` captured.
- [docs/quickstart.md](docs/quickstart.md): one slow query from the first report to a
  test request, on a sample database.
- `pgbot prompt` writes a review brief for a recommendation or finding, without AI.
- `pgbot inspect` shows the strongest recommendations its findings do not already
  tell, and a NOT CHECKED list with the missing privilege and the next command.
- MCP tools `advise`, `list_advice`, `review_brief`, `list_plans`, `show_plan`,
  `diff_plans` and `workbook`.
- Findings `deadlocks`, `replica_behind` and `subscription_errors`.
- `--json` 1.7.0 (additive): usable connection slots, root blockers, per-query
  blocks and temp use, vacuum counters and ages, the index catalogue, replication
  positions with what the role could not read, `advice` and `not_checked`.
- **`pgbot monitor run` — continuous collection on Linux and macOS.** Samples
  activity, waits, blocking, statement and throughput movement in the
  foreground and keeps it in a local file; `pgbot history` reads any past period
  back with its coverage, gaps and the previous period. No account or network
  service. `monitor check-config` and `monitor health` go with it. See
  [docs/monitor-run.md](docs/monitor-run.md).
- `pgbot logs import` classifies server log files offline, and
  `monitor run --log-file` or `--server-log` follows a live log. Only sanitized
  events are stored; `auto_explain` JSON plans become captured plans.
- `monitor run --host` adds CPU, memory, disk and filesystem figures of a
  machine that you map to the database explicitly.
- `monitor run --push` (off by default) also sends the batches to an address of
  your choice, through a bounded spool on disk.

### Changed
- Findings and gauges print the whole query id instead of four hex digits that no
  command accepted.
- `connection_saturation` counts against the slots an ordinary role can use.
- `pgbot vacuum` and MCP `vacuum_health` apply PostgreSQL's own rule: planner row
  counts, insert-triggered vacuums and the PostgreSQL 18 cap.

## [0.11.1] - 2026-11-24

### Fixed
- Release only: publishes the 0.11.0 code to npm (`@pgbot/cli`), which the
  0.11.0 release run could not do because of an expired registry token. No code
  changes; GitHub, Homebrew and ghcr users can stay on 0.11.0.

## [0.11.0] - 2026-11-23

### Added
- **`pgbot monitor` — PgBot Monitor, scheduled checks with macOS notifications
  (macOS only).** One interactive command sets up read-only health checks on a
  schedule (every hour, every 6 hours, daily or weekly at a chosen time) and
  posts Notification Center banners when something changes: new or escalated
  warnings/criticals, recoveries, and connection loss/restore — never the same
  unchanged problem twice. Scheduling is a user launchd LaunchAgent
  (`dev.pgbot.monitor`) that runs `pgbot monitor _run` and exits; no daemon. The
  connection string is kept only in the login Keychain (written via
  `/usr/bin/security` over stdin, never in argv, files, the plist or logs). Checks
  run the same inspect pipeline (collect → baseline store → findings under
  `.pgbot.toml`) and use the same health score; suppressed findings never notify.
  Banners are posted by a small `PgBot.app` notifier (built locally with
  `osacompile`, carrying the PgBot elephant icon and its own bundle id), so they
  show PgBot's name and icon and get their own entry in System Settings →
  Notifications; plain `osascript` is the fallback.
  Management: `monitor status | now | test | edit | pause | resume | stop`.
  Other platforms get "PgBot Monitor currently supports macOS only"; every other
  command is unchanged. The `--json` contract is unchanged.

### Fixed
- The `pgbot://baselines` MCP resource now reads as an empty JSON array (`[]`)
  on a store with no snapshots, instead of JSON `null` (#157).
- `pgbot why` no longer compiles a regexp for every query × table pair while
  linking queries to tables; the matcher is an allocation-free scan with
  identical results (~8× faster in the new benchmark) (#142).
- `fk_unindexed` now counts a partial index on the FK columns as covering when
  its predicate is `<fk column> IS NOT NULL` (or an `AND` of those), which the
  RI trigger's `WHERE $1 = fk_col` lookup implies. Partial indexes on any other
  predicate (e.g. `deleted_at IS NULL`) are still reported (#129).
- `pgbot sql explain` no longer treats a `$1` inside a dollar-quoted literal
  (`$$ … $$`, `$tag$ … $tag$`) as a parameter placeholder, so the generic-plan
  "parameter values unknown" caveat is no longer shown for such queries (#141).
- `pgbot sql explain --json --ai` is now refused as a usage error (exit 64)
  instead of printing the raw plan and silently dropping the requested AI
  explanation — after already asking consent to send the SQL (#139).
- `pgbot sql explain --ai` no longer labels the query plan as "the findings
  above" in the AI section's footer and fallback note; it now refers to the
  query plan that was actually printed (#140).
- **AI consent now defaults to NO when stdin is not a terminal.** `pgbot sql
  explain --ai`, `pgbot explain` and `pgbot ask` treated a non-TTY stdin (CI,
  pipes, containers, agent shells) as consent and sent data — for `sql explain`,
  your SQL text including literals — to a remote provider without asking. They
  now refuse with a message to re-run with `--yes`; local endpoints still need
  no confirmation (#143).
- `pgbot explain` with no AI key configured now runs the inspection, prints the
  deterministic report and marks the AI section unavailable, exiting on the
  findings' code — as the README documents — instead of exiting 3 with no
  report before connecting (#156).
- `inspect --all-databases` now exits 3 when any database could not be
  inspected (#98); previously only `--all-instances` reported partial coverage
  in the exit code, so a script could mistake a partial run for a full one.
- `collation_version_mismatch` no longer warns about collations nothing uses
  (#130). After an ICU upgrade it listed all ~870 built-in ICU collations in
  every database. Unused ones are now one `info` line. Mismatches in `--json`
  gain `unreferenced`; `SchemaVersion` → **1.6.0** (additive).
- `idle_in_transaction` measures the age of idle transactions only; a long
  *active* transaction no longer inflates it (#71). `--json` gains
  `activity.longest_idle_xact_sec`.
- `sequence_exhaustion` respects descending sequences and the owning column's
  bounds (#102). Sequence items gain optional `floor`, `increment`, `cycle`,
  `column_limited`.
- `compare` / baseline diffs skip sections that weren't observed on both sides,
  instead of reporting them as changes (#100, #101).
- ERD output keeps same-named tables in different schemas apart (#96, #97).
- `advise` keeps the resolved schema of non-public relations (`EXPLAIN VERBOSE`)
  instead of assuming `public` (#94, #95).
- `init` quotes role and database names in the generated SQL and URL (#124).
- **`--ssh-tunnel` honours `HashKnownHosts yes`** (#155). A jump-host key
  accepted on first sight was always recorded as plaintext `[host]:port …`,
  revealing the host to anyone reading known_hosts; it is now written in
  OpenSSH's hashed `|1|salt|hmac` form when ssh_config asks for it, and still
  verifies on the next run.
- **`schema diff` no longer blames a migration for a pre-existing invalid
  index** (#153). `index_invalid` fired as critical for every invalid index in
  the "after" snapshot, so an unrelated, already-invalid index made a no-op
  migration `dangerous` and failed `--fail-on critical`. It is now critical only
  when the index is new or became invalid in the diffed window; one that was
  already invalid before is reported as `info`, noting that it predates the
  migration.

## [0.10.0] - 2026-11-16

### Added
- **`pgbot schema snapshot | diff | compare` — migration review from the catalog.**
  `snapshot` prints the schema structure as JSON (`pgbot-schema-snapshot/1.0.0`:
  relations with OID, relfilenode and size, columns, indexes, constraints,
  extensions — never a row of data). `diff before.json after.json` classifies what
  a migration did on the same database: `table_rewritten` (relfilenode changed:
  ACCESS EXCLUSIVE for the rewrite), `index_created_on_existing_table`,
  `constraint_validated_on_existing_table`, `not_null_added`, `table_dropped`,
  `column_dropped`, `table_renamed`, `column_renamed`, `index_invalid`, … with
  critical above `--large-table-bytes` (1 GiB). `compare a.json b.json` lists the
  structural differences between two servers given the same migration (PGX vs
  PostgreSQL). diff and compare are offline; `--fail-on` / `--fail-on-difference`
  gate CI.

## [0.9.0] - 2026-10-18

### Added
- **`pgbot sql explain "<SELECT …>"` — a query plan, read in plain English.**
  Runs the plan-only form of EXPLAIN for one SELECT (`GENERIC_PLAN` on
  PostgreSQL 16+, so `$1` placeholders need no values) inside a `READ ONLY`
  transaction — the query is never executed — and renders the plan as a tree
  with a one-line plain-English gloss per node, the planner's cost and row
  estimates, and a **What stands out** list: sequential scans expected to return
  many rows, nested loops that repeat a scan per outer row, sorts an index could
  avoid, filters applied after an index lookup. All of it is deterministic and
  offline. `--json` prints the raw `EXPLAIN (FORMAT JSON)`; `--ai` appends a
  model's prose reading of the same rendered plan behind a disclosure prompt
  that names what is sent (your SQL text and its plan, which unlike findings can
  carry literal values). The query is the last argument or stdin; the connection
  is the first argument or `$DATABASE_URL`. Only a single plain SELECT is
  accepted (exit 64 otherwise). Command names are now matched
  case-insensitively, so `pgbot SQL EXPLAIN …` reads like the statement it wraps.
- The MCP `explain_plan` tool now shares the same guarded path and returns the
  same deterministic `observations` alongside the raw plan, plus `generic_plan`
  when GENERIC_PLAN was used.
- **`replica_identity_missing` finding.** A table published for `UPDATE` or
  `DELETE` with no usable replica identity — `DEFAULT` and no primary key,
  `NOTHING`, or `USING INDEX` whose index is gone — makes Postgres reject the
  write itself (`cannot update table … because it does not have a replica
  identity and publishes updates`). Reads and INSERTs keep working, so the
  failure lands on the first UPDATE after a migration rather than at deploy
  time. Read from `pg_publication` and `pg_class`, so it is `schema` scope and
  runs under `--profile=schema` / `pgbot lint` on an empty CI database.
  Insert-only publications need no identity and are not reported. New
  `replica_identity` section in `--json`; `SchemaVersion` → **1.5.0** (additive;
  a 1.4.0 consumer parses it unchanged).
- **`collation_version_mismatch` finding** (PG15+). The collation library
  (libc or ICU) that defines text sort order changed version under the data —
  an OS upgrade, a new base image, a restore onto a different host — so every
  btree over text sorted by it may be silently out of order: lookups miss rows
  and `UNIQUE` stops catching duplicates. Read from `pg_database.datcollversion`
  and `pg_collation.collversion` against the library's actual version; critical
  when it is the database default, warn for a named collation. The remediation
  is REINDEX **then** `REFRESH COLLATION VERSION`, in that order — the caveat
  says why. New `collation` section in `--json`; `SchemaVersion` → **1.3.0**
  (additive; a 1.2.0 consumer parses it unchanged).
- **`pgbot inspect --all-instances` — every Aurora writer and reader behind one
  endpoint (experimental)** (#23). An Aurora cluster endpoint stands for several
  instances; this discovers the members with `aurora_replica_status()`, derives
  each instance endpoint from the cluster endpoint's DNS name (custom domains
  are followed through their CNAME), verifies each derived endpoint reached the
  member it names with `aurora_db_instance_identifier()` before collecting, and
  inspects every one through the existing fan-out — writer first, then readers,
  composing with `--all-databases`. SQL and DNS only: no AWS credentials, CLI,
  SDK, or API. An RDS Proxy endpoint, a non-RDS name, or an unreachable member
  fails loudly rather than guessing; missing members mean partial coverage and
  exit 3. Text output banners each target, JSON carries `server.instance` and
  `server.instance_role`, SARIF/JUnit objects are prefixed `instance:<id>/`, and
  Prometheus series gain `instance` and `role` labels. `SchemaVersion` →
  **1.4.0** (additive; a 1.3.0 consumer parses it unchanged). Needs validation on a
  real cluster — please report the cluster endpoint shape if derivation fails.
- **`$PGSERVICE` as a connection fallback** (#25). When no connection string
  is passed and neither `$DATABASE_URL` nor `$PGBOT_DATABASE_URL` is set,
  pgbot now checks `$PGSERVICE` too, so a
  [connection service file](https://www.postgresql.org/docs/current/libpq-pgservice.html)
  alone is enough to pick a database. The driver's `ParseConfig` already reads
  `PGSERVICEFILE` (or the libpq default path); this just stops pgbot from
  erroring out before the driver gets a chance to.
- **AWS Bedrock Mantle as an `explain` / `ask` provider** (#35, contributed by
  @edwardsb). `PGBOT_AI_PROVIDER=bedrock` (alias `mantle`) routes `openai.*`
  models through the Responses API and `anthropic.*` models through the
  Messages API on `bedrock-mantle.<region>.api.aws`; the default is
  `openai.gpt-5.6-terra`. Authenticate with `AWS_BEARER_TOKEN_BEDROCK` or with
  `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` / `AWS_SESSION_TOKEN`, from
  which pgbot mints Bedrock's short-lived bearer token itself — a hundred lines
  of SigV4 over the standard library, pinned to AWS's reference generator by a
  golden-signature test. No AWS SDK, no config files, no STS or metadata calls:
  a profile or SSO login is exported with
  `eval "$(aws configure export-credentials --format env)"`. Access keys only
  ever go to the Mantle host for the configured region, and Bedrock requests
  never follow redirects.
- **Requesty as an `explain` / `ask` provider.** `PGBOT_AI_PROVIDER=requesty`
  sends `/chat/completions` to `https://router.requesty.ai/v1` with
  `REQUESTY_API_KEY` (or `PGBOT_AI_API_KEY`), the same way the `openrouter`
  alias works. It is never auto-detected, and it never picks up an OpenAI or
  OpenRouter key.
- **Opper as an `explain` / `ask` provider.** `PGBOT_AI_PROVIDER=opper` sends
  `/chat/completions` to `https://api.opper.ai/v3/compat` with `OPPER_API_KEY`
  (or `PGBOT_AI_API_KEY`), the same way the `requesty` alias works. It is
  never auto-detected, and it never picks up an OpenAI or OpenRouter key.

### Changed
- **PostgreSQL driver: pgx → [pgGo](https://github.com/pgrundev/pggo).** pgbot
  now talks to PostgreSQL through pgGo, a dependency-free wire-protocol client
  (standard library only). Output is unchanged apart from pgbot's own
  footprint in the counters it samples (below) — verified by running the pgx
  and pgGo builds side by side against PostgreSQL 16–19, a streaming standby,
  PgBouncer (transaction mode) and PgDog. Read-only
  guarantees are unchanged: the same session pins and `READ ONLY` transactions,
  enforced by PostgreSQL. Effects you may notice:
  - The binary is ~5 MB smaller (4 fewer modules: pgx, pgpassfile,
    pgservicefile, puddle); runs need fewer round trips (`BEGIN` is pipelined
    with each collector's first query).
  - pgbot's own traffic is less visible in `pg_stat_database` during the
    sample window, so throughput on a near-idle database is reported closer to
    the truth (pgx builds counted ~15–20 tps of pgbot's own commits; with a
    rate-limited 200 tps workload pgx reported ~220, pgGo ~200). On an idle
    database, cache hit and rollbacks now show `—` (nothing measured) where the
    pgx build graded pgbot's own reads.
  - Behind a transaction pooler no protocol fallback is needed any more: pgGo
    only uses unnamed statements, parsed and executed within one sync. The
    prepared-statement probe still runs and still counts as a pooler signal.
- **Gauge strip in the default `inspect` view.** Four vital signs sit right
  under the header — cache hit, lock wait (naming the culprit query when
  sessions are blocked), rollbacks, and idle index bytes as a share of the
  database — each a bar, a value and a one-word status driven by the finding
  that grades the same signal. Signals pgbot could not measure render dim
  with `—` and say why (`thin sample`, `window < 15m`, `not measurable`). The
  GOOD bullet list becomes a compact `checked · queries · vacuum · …` line of
  the subsystems that were collected and produced no finding. Score, the
  CRITICAL/WARNING/NOTE bullets, `--full`, `--json`, MCP, SARIF and the HTML
  report are unchanged. The footer's ask hint now reads
  `pgbot ask "why is it slow?"`.
- `model.ServerInfo` gains `instance` and `instance_role` (additive). JSON
  contract `SchemaVersion` → **1.3.0**; a 1.2.0 consumer still parses 1.3.0
  output unchanged.

### Fixed
- **Connection-string redaction now covers `?password=` in URL form.** libpq
  accepts the password as a query parameter as well as in the userinfo; the
  redactor only handled the latter, so `postgres://user@host/db?password=…`
  passed through `RedactConnString` untouched. Every caller today hands it an
  error message that pgx has already redacted, so this closes a gap in the
  privacy boundary rather than a known leak.

## [0.8.1] - 2026-09-06

### Fixed
- **Release signing under cosign v3.** The v0.8.0 tag's release run failed at
  the signing step and published nothing: cosign-installer v4 (#19) installs
  cosign v3, which ignores `--output-signature` / `--output-certificate` and
  requires a bundle path, so the transitional detached `.sig`/`.pem` signing
  entry failed. Releases now ship the `checksums.txt.cosign.bundle` only, which
  is what `install.sh`, the README, and the release smoke job already verify
  with `cosign verify-blob --bundle`. 0.8.1 is the 0.8.0 tree plus this fix.

## [0.8.0] - 2026-09-06

### Added
- **Bring your own model: Gemini, Anthropic, OpenAI, xAI, or any
  OpenAI-compatible endpoint for `explain` and `ask`** (#29, contributed by
  @edwardsb). Pick one with `PGBOT_AI_PROVIDER` or let pgbot detect it from
  whichever key is set (OpenAI first, as before); `PGBOT_AI_MODEL`,
  `PGBOT_AI_BASE_URL`, `PGBOT_AI_API_KEY`, and `PGBOT_AI_REASONING_EFFORT`
  override the rest, and the existing `PGBOT_OPENAI_*` / `PGBOT_GEMINI_*`
  settings keep working. Anthropic speaks `/v1/messages` (default
  `claude-opus-5`), xAI the Responses API (default `grok-4.6`, sent with
  `store: false`); OpenRouter, Groq, Together, DeepSeek, Mistral, Ollama, vLLM,
  and LM Studio go through `/chat/completions`. The consent prompt now names
  the provider, host, and model; a local endpoint is identified as local and
  needs no confirmation. Keys still come only from the environment, and every
  provider is plain `net/http` — no new dependencies. The model call gets its
  own three-minute budget instead of what is left of collection's.
- **`--ssh-tunnel [user@]host[:port]` — reach a database through an SSH jump
  host** (#28, contributed by @DiegoDAF). A global flag (or `$PGBOT_SSH_TUNNEL`)
  for the RDS-in-a-VPC / Postgres-behind-a-bastion case. It is installed as
  pgx's dialer rather than an `ssh -L` forward, so the DSN keeps naming the
  real host: `sslmode=verify-full` and `.pgpass` still match on it, and no
  local port is left open. How the jump host is reached comes from your own
  `ssh_config` (`HostName`, `Port`, `User`, `IdentityFile`, `IdentitiesOnly`,
  `IdentityAgent`, `StrictHostKeyChecking`, `UserKnownHostsFile`); the agent is
  offered before any key on disk; one SSH connection serves the whole run and
  is re-dialed once if the transport dies under a long-lived `mcp` process. A
  host key accepted on first sight is recorded in your known_hosts, as `ssh`
  does, so a later change is refused. Two new pure-Go dependencies:
  `github.com/kevinburke/ssh_config` and `golang.org/x/crypto`.

### Changed
- **The OpenAI default model is now `gpt-5.6-terra`** (was `gpt-4o-mini`), sent
  as a reasoning model with `reasoning_effort` `xhigh` and a 32k completion
  cap. An existing setup with only `OPENAI_API_KEY` picks this up without any
  other change — set `PGBOT_OPENAI_MODEL` (or `PGBOT_AI_MODEL`) to keep the old
  model, or `PGBOT_AI_REASONING_EFFORT=low` to keep the cost down.
- **Builds with Go 1.27.** `golang.org/x/crypto` v0.56.0 — the first release
  clearing the advisories `govulncheck` reports against the SSH package — needs
  Go 1.26 or newer, so `go.mod` moves from 1.25.13 to `go 1.27` with
  `toolchain go1.27.1`. Developers and CI get exactly 1.27.1 through the
  default `GOTOOLCHAIN=auto`; a packager with any 1.27.x can build. The release
  pipeline already reads the version from `go.mod`.

### Fixed
- **`pgbot tune --timeout`** (#26, #30, contributed by @YIKUAIBANZI). `tune` ran
  under a fixed 30s budget with no flag to raise it, so a slow or remote database
  died with `collect: context deadline exceeded`; it now takes the same
  `--timeout` (default 30s) as the other collection commands. The shared
  `gather` path also forwards that budget to the collector, which previously
  kept its own 20s+interval cap regardless — so `--timeout` above ~21s on
  `indexes`, `queries`, `tables`, and `vacuum` now actually extends the run.

## [0.7.2] - 2026-09-01

### Added
- **`pgbot logs` reads the pgAudit trail as its own level.** pgAudit writes
  its audit records into the server log at LOG severity with an `AUDIT:`
  prefix; they now classify as level `audit` — `pgbot logs --level audit`
  is the audit-trail reader, completing the pgaudit story next to the
  existing posture findings. Scrubbed in `--json` like everything else.
- **`pgbot report` — the full inspection as one self-contained HTML page.**
  The same collection pipeline as `inspect` (a baseline snapshot is stored as
  usual), rendered for a browser: health score, findings ordered by severity
  with evidence, remediation, and caveats inline, top queries with shares,
  largest tables, unused/redundant indexes and unindexed FKs, the wait
  profile, and non-default settings — with click-to-sort columns. The Context
  is PII-free by construction and the page makes zero external requests
  (pinned by test), so the report is safe to attach to a ticket.
- **`pgbot activity` — pg_stat_activity for humans.** The live client
  backends: PID, user@db, app, state (colored), current wait, transaction and
  query ages, and the scrubbed SQL. Plain idle sessions are summarized rather
  than listed (`--all` lists them); pgbot's own connections are excluded by
  PID; `--json` emits one scrubbed object per session.
- **`pgbot erd --layout row`** — left-to-right diagram: parents in the left
  column, children to the right, edges drawn as dashed ascii (`----`, `|`,
  `+`, `<` into the parent) leaving from each FK's own row.
- **`pgbot erd --html`** — a self-contained interactive diagram file: inline
  SVG (dashed edges, arrowheads, pgbot's terminal palette) with inline
  pan/zoom script, zero external requests — the schema never leaves the file.
- **`pgbot erd` shows indexes and database info.** Every renderer opens with
  the database header (name, server version, table/FK/index counts, size),
  and each table box gains an index section below a divider — non-primary
  indexes with method, columns, partial-index predicates, and UNIQUE marked.

## [0.7.1] - 2026-09-01

### Added
- **`pgbot erd` — the schema as an ER diagram, in the terminal.** Box-drawn
  tables with PK/FK markers and a crow's-foot relationship forest (multi-parent
  tables cross-linked, cycles handled), introspected from `pg_catalog` —
  structure only, never data, nothing beyond CONNECT required, and the
  connection string never leaves the machine. Every foreign key is
  ROUTED as a drawn edge — corner at the FK row, a vertical lane in the left
  gutter, crossings as ┼, an arrowhead into the parent — with lane reuse and a
  cap so huge schemas degrade to the textual markers. `--mermaid` emits an
  erDiagram pasteable into GitHub or mermaid.live; `--schema` narrows the scope.

## [0.7.0] - 2026-09-01

### Added
- **`pgbot why --duration 10s` — live wait diagnosis on top of the offline
  history engine.** `why` without the flag is unchanged (offline, no
  connection). With it, the waits study becomes a live evidence source
  classified through a deterministic first-match cause table — lock contention
  (only with a sustained named blocker), lock churn (a possibility, never a
  diagnosis), storage/WAL wait (IO alone never claims a missing index),
  client/application wait (explicitly not a PostgreSQL problem), CPU
  saturation, mixed — behind two gates that outrank every diagnosis:
  insufficient evidence (thin sample, partial visibility, poor coverage) and
  not-significant (waits on near-zero activity are noise). Wait-rollup history
  corroborates by labeled ratio ("Lock waits 8× vs the previous 24h"), never
  blended into live percentages, and adds confidence. The report gains an
  additive `live` object (`why_schema_version` 1.0.0 → 1.1.0); wait counts
  fold into the store so each run sharpens the next.

- **`pgbot waits` — sampled wait analysis with evidence-gated blockers
  (experimental).** Samples `pg_stat_activity` at up to 20 Hz and the lock
  graph at 1 Hz for a bounded window (default 10s, `--duration`, `--pid`,
  `--group event|query|session`, `--json`): average active sessions, DB time
  by wait class, top wait events, waiting sessions, and blockers — a holder is
  named only when observed across ≥3 lock snapshots (or 2 with the victim's
  own samples majority-Lock); anything less is transient, never blamed. All
  shares are labeled sampled; the only exact numbers are ages read from the
  server; lock contention is explicitly reported as NOT evidence of a missing
  index. Query text passes the literal scrubber; `--json` is a separately
  versioned document (`waits_schema_version 1.0.0`). Wait counts fold into the
  existing `wait_rollups` store by default (`--no-store` opts out). Reuses the
  hardened inspect ASH sampler — poll budgets, skip-while-in-flight,
  idle-vs-broken accounting — with an extended column set.

## [0.6.3] - 2026-08-31

### Added
- **`pgbot init` now covers the `pgbot logs` grant** — commented out by
  default (it is one privilege beyond pg_monitor, so opting in stays a
  visible act), emitted active with `pgbot init --logs`. The statement text
  is shared with the runtime's missing-grant hint, so the two can never
  drift apart.

## [0.6.2] - 2026-08-31

### Fixed
- **`install.sh` warns when an older pgbot earlier in PATH shadows the fresh
  install** (a brew or `go install` copy): the installer printed the new
  version while the shell kept running the old binary, so a just-shipped
  command looked "missing" minutes after release. The warning names the
  shadowing binary, its version, and the fix. (The script is served from
  `main`, so this was live before the tag; the release anchors it.)

## [0.6.1] - 2026-08-31

### Added
- **`pgbot logs --follow` / `-f`** — a true alias for `--live`, bound to the
  same variable, because `tail -f` muscle memory deserves to work.

## [0.6.0] - 2026-08-31

### Added
- **`pgbot logs` — the server log over SQL, typed and self-aware
  (experimental).** `pgbot logs` prints the newest 100 entries (`--last N` to
  change, `--live` to keep following), read through
  `pg_current_logfile()` + `pg_read_binary_file()` — no agent, no sidecar, no
  file access. Entries are parsed from whichever format the server writes
  (jsonlog preferred, then csvlog, then stderr with any `log_line_prefix`) and
  typed `query` / `info` / `warn` / `error` (`--level` filters). Rotation is
  followed; `--json` emits one scrubbed object per entry (the machine
  contract — literals never leave the log). pgbot filters its own footprint
  out of the stream — its probe, its polling reads, its connection lines —
  because a log tail that reads its own reads is a feedback loop, and
  `--last 100` means 100 entries you actually wanted. Needs one grant beyond
  `pg_monitor` (printed exactly when missing); without a log collector
  (`logging_collector=off`, the Docker default) it says so and points at
  `docker logs`.
- **PgDog poolers are identified behaviorally, never by hostname** (#22). The
  connect probe now sets the `pgdog.shard` routing hint session-level alongside
  a control GUC and reads both back: PgDog consumes `pgdog.*` hints instead of
  forwarding them, so a vanished hint with an intact control can only be PgDog
  — on any hostname and port (verified against PgDog v0.1.54). The control
  keeps a PgBouncer backend switch from ever reading as a false PgDog.

### Fixed
- **Hosts containing `-pooler` are no longer labeled "a Neon pooled
  endpoint" unless they are on Neon's own domain** (#22). PgDog and
  self-hosted poolers reuse the `-pooler` naming convention; those endpoints
  still count as a pooler signal but now carry the generic label.

## [0.5.1] - 2026-08-24

### Fixed
- **`pgbot why` polish from the first real-world runs.** Sub-millisecond means
  no longer render as "0ms → 0ms" on a real slowdown (precision now scales
  with magnitude: 0.04ms → 0.39ms) and tiny per-second rates keep their
  significant digits; when the store holds history older than the window,
  the too-few-snapshots message says how many more exist and names the
  `--window` widening; and the pick-one database listing carries server
  version, provider, and recency, so six databases all named "postgres"
  are tellable apart (snapshots deliberately store no host).
- **The recurring Windows npx-smoke false alarm was npx cache poisoning, not
  slow propagation.** A first attempt that runs before `@pgbot/win32-x64` has
  propagated caches the wrapper WITHOUT its platform optionalDependency, and
  every retry silently reuses that poisoned tree — which is how the
  0.4.2/0.4.3/0.5.0 Windows smokes stayed red for their whole retry budget
  while the registry was verifiably fine. The smoke job now gives each attempt
  a virgin npm cache, and the wrapper's no-binary error tells real users who
  hit the same trap how to retry with a fresh cache.

## [0.5.0] - 2026-08-24

### Added
- **`pgbot why` — deterministic root-cause chains from baseline history.** The
  correlation feature the roadmap promised: per-object time series over the
  stored snapshots (each `inspect` adds one), sustained-shift onset detection,
  and explicit mechanism rules connecting a symptom to its cause — *"query 42
  slowed 3.2× — mean 8ms → 26ms per call · because seq scans on public.orders
  surged 0.1 → 50 per second · after the table grew 18%"* — with the numbers
  and onset times on every hop. v1 ships the query-slowdown rule: interval
  mean (ΔTotalMS/ΔCalls, honest where pg_stat_statements' lifetime mean
  dilutes fresh regressions) mechanized by a seq-scan surge on a referenced
  table, with table-growth and index-dropped antecedents. Temporal discipline
  is a hard gate (a cause whose onset follows the symptom never chains);
  confidence comes from onset alignment, antecedents, and magnitude, and
  anything below 0.5 is worded as a possibility. Fully offline, like `diff`;
  needs ≥3 snapshots and says exactly what to run when it has fewer. `--json`
  emits a separately versioned report (`why_schema_version: 1.0.0`); the MCP
  server gains a matching `why` tool. Counter resets split series rather than
  fabricating rates; missing top-N entries are gaps, never interpolated. The
  output explains itself: what was analyzed ("analyzed N queries and M
  tables"), how many regressions were found vs shown ("showing the 5 worst of
  7"), and a how-to-read legend; `pgbot why 10` (or `--max-chains`) widens the
  default 5, and the JSON carries the same scope fields
  (`analyzed_queries`/`analyzed_tables`/`regressions_found`).
- **pgaudit posture findings.** When the pgaudit extension is installed, pgbot
  grades its configuration (pgbot cannot read the audit trail itself — it lives
  in the server log — but every knob that decides whether the trail exists is
  visible in pg_settings): `pgaudit_silent` (warn) — installed but
  `pgaudit.log` selects no classes, the compliance foot-gun where the audit
  trail everyone relies on does not exist; `pgaudit_logs_parameters` (warn,
  risk) — `pgaudit.log_parameter=on` writes bind parameters (passwords, PII)
  into plaintext server logs; `pgaudit_double_logging` (info) — pgaudit session
  logging alongside `log_statement=all` records every statement twice. Each
  ships with a catalogue page (`pgbot explain-finding pgaudit_silent`),
  suppression support, and cluster-wide dedupe under `--all-databases`.

## [0.4.3] - 2026-08-22

### Fixed
- **Eight audit fixes (#20, #21), contributed by @10xdev4u-alt.** The baseline
  store's 100 MB cap now actually reclaims space (DELETE never shrinks a
  WAL-mode SQLite file; the promised VACUUM never ran, so every run evicted
  another 10% of history); JUnit output no longer fails the test pane on
  `Preexisting` findings the exit code passes under `--fail-on-new`; Prometheus
  label values are escaped exactly once (a database name with a quote or
  backslash was double-escaped, changing the exposition bytes); the MCP
  `diagnose` prompt no longer renders the DSN — password included — into
  prompt text; `archiving_stalled` honors `archive_timeout` (the value is
  unit-suffixed — `5min`, `1h` — so the old `Atoi` parse was a dead branch and
  the threshold stuck at the 1h floor, firing false criticals);
  `checksum_failures` is reported once under `--all-databases` while
  `work_mem_low` correctly stays per-database; `install.sh` pins the cosign
  signing identity to the release workflow instead of accepting any workflow
  in the repo; finding text is truncated by rune, never mid-UTF-8-sequence.
- **Review follow-ups on the above.** Cluster-wide dedupe keeps the first
  occurrence of a finding instead of assuming the first database carries it
  (a permissions failure on database one could erase a live corruption
  report); the store VACUUMs before any eviction (an upgraded, free-page-bloated
  file no longer costs the snapshot just saved), evicts in one sized pass
  instead of up to twenty full-file rewrites, never deletes the last snapshot,
  and treats VACUUM contention as best-effort so a parallel `--all-databases`
  run can't lose its schema/events writes; the `diagnose` prompt drops its
  `connection_string` argument entirely (prompt arguments never reach the
  model — the rendered text was the only carrier, and that was the leak) and
  directs agents to the server's `DATABASE_URL`; the cosign identity regexes in
  `install.sh`, `release.yml`, and the README anchor the workflow filename
  (`release.yml@`) so a similarly-prefixed workflow can't satisfy them; the
  Prometheus exposition gains a `preexisting` label and stops counting
  preexisting findings in `pgbot_findings_total`, matching the exit code; the
  `--full` findings view marks preexisting findings and keeps them out of the
  headline counts; the index advisor's query line truncates by rune.

## [0.4.2] - 2026-08-21

### Added
- **`uses: pgrundev/pgbot@v1` now actually resolves.** The composite GitHub
  Action moved from `.github/actions/pgbot/` to the repository root — the
  location the `owner/repo@tag` syntax (and the Marketplace) requires — and a
  floating `v1` tag tracks it. `release.yml` now triggers only on full
  `vX.Y.Z` tags so the major tag can never cut a release by accident.
- **`pgbot init` — guided setup that never touches the database.** Generates
  the canonical read-only role SQL (`CREATE ROLE … LOGIN`, `GRANT pg_monitor`,
  `GRANT CONNECT`) plus the provider-appropriate `pg_stat_statements` step —
  executable where the extension is preloaded (Supabase, Neon), commented
  instructions where preload comes first (RDS, Aurora, Cloud SQL, Azure,
  self-hosted). With a connection string it detects the database name and
  provider; the output is pipe-safe by contract (every line is a statement, a
  `--` comment, or blank), so `pgbot init | psql "$ADMIN_DSN"` is the intended
  path — pgbot itself executes nothing. `pgbot init --verify` connects as the
  monitoring role and checks the prerequisites (pg_monitor critical,
  pg_stat_statements warn with the provider fix, standby per-node-counter
  note), exiting non-zero when the critical one is missing.

### Security
- **Every third-party GitHub Action is pinned to a commit SHA** — CI, the
  release pipeline, and the published composite action (whose
  `upload-sarif` step runs inside end-users' workflows). Dependabot maintains
  the pins and gains a 14-day cooldown for gomod and github-actions version
  updates (security advisories are not delayed). Contributed by @lpmi-13 (#14).

## [0.4.1] - 2026-08-19

### Fixed
- **`pg_stat_statements` installed outside `public` was detected but unreadable
  (#10).** Supabase (and any `CREATE EXTENSION … SCHEMA x`) puts the extension's
  objects in `extensions`; pgbot's probe saw it in `pg_extension` but every read
  used the bare relation name, so `queries` came back
  `unavailable: relation "pg_stat_statements" does not exist` while the server
  capability list still said `pg_stat_statements` — a silent loss of the report's
  highest-value section for a dedicated read-only role whose `search_path` doesn't
  include the schema. The probe now records the namespace of every installed
  extension (`Capabilities.ExtensionSchemas`) and the fixed, allowlisted object
  names — the `pg_stat_statements` view, the `pg_stat_statements(showtext)` SRF,
  `pg_stat_statements_info`, and hypopg's `hypopg_create_index` /
  `hypopg_relation_size` / `hypopg_reset` used by `advise` — are addressed
  schema-qualified and identifier-quoted (`"extensions"."pg_stat_statements"`),
  independent of `search_path`. When the schema can't be read the bare name is
  used, i.e. the previous behaviour. Covered by an integration test that
  relocates the extension and runs the read-only role against it.
- **`index_invalid` no longer overstates failed-build debris as critical write
  overhead (#11).** A `CREATE INDEX CONCURRENTLY` that fails during the build
  (a duplicate key on a unique build, a timeout, a cancelled session) leaves
  `indisvalid = false, indisready = false` and a 0-byte relation — an index
  PostgreSQL **ignores on INSERT/UPDATE**. pgbot graded every invalid index
  `critical` (impact 85) with the blanket claim "still maintained on every write",
  ranking that debris above live operational problems. The schema fingerprint
  now carries `indisready`, `indislive`, and `pg_relation_size` for invalid
  indexes, and each one is classified: `indisready = true` → maintained on every
  write, never read → **critical** (unchanged); `indisready = false` →
  failed-build debris, not maintained on writes → **warn** (impact 45) with
  cleanup guidance ("the index you meant to have does not exist"), never a
  write-cost claim; `indislive = false` → being dropped → warn. Evidence lines
  carry the state and size (`… indisready = false: failed-build debris, NOT
  maintained on writes (0 B)`), the impact estimate says how many are actually
  maintained, and the finding page's verify query shows both flags. The
  in-progress-build downgrade (warn, confidence 0.5, do-not-drop guard) is
  unchanged. Not a JSON contract change: the classification rides on the
  existing `severity` / `evidence` / `impact` fields.
- **`brew install pgrundev/tap/pgbot` works (#8).** The README advertised the tap
  since 0.3.0, but the `pgrundev/homebrew-tap` repository was never created and
  the release's formula push was gated on a `HOMEBREW_TAP_TOKEN` that was never
  set — so every release stayed green while the documented install failed with
  "Repository not found". The tap now exists with a formula for the current
  release (macOS Intel/Apple Silicon, Linux x86_64/arm64, SHA-256 pinned to the
  signed release archives), and GoReleaser pushes the regenerated formula on
  every tag over git+SSH with a **deploy key scoped to the tap repo**
  (`HOMEBREW_TAP_DEPLOY_KEY`) instead of a personal access token. A new
  post-release `brew-smoke` job `brew install`s the tag on a fresh macOS runner
  and **fails the release run** if the formula wasn't published, so this can't
  silently regress again. Release procedure documented in `docs/release.md`.
- **`npx pgbot` → `E404` is documented, not a bug to chase (#9).** npm's
  name-similarity policy blocks creating the bare `pgbot` package (too close to
  `got`); the wrapper has been `@pgbot/cli` since 0.3.3. The README now says so
  explicitly next to the npx row, and the 0.3.0 release notes that advertised
  `npx pgbot` carry a correction.

### Changed
- Updated pgx to v5.10.0; GitHub Actions bumped (`actions/setup-go` v7,
  `docker/login-action` and `docker/setup-buildx-action` v4). No behaviour
  change; `govulncheck` still reports no vulnerabilities.

## [0.4.0] - 2026-08-19

### Added
- **Index/code correlation (`pgbot indexes --correlate`, MCP `index_code_correlation`).**
  pgbot grades every unused / redundant / invalid index by how the drop can be
  *proven*, and hands an agent exactly what to search for — without ever reading
  your repository:
  - `catalog_proven` — invalid or redundant/duplicate; provable from the catalog
    alone, no code check, no stats-window caveat.
  - `needs_code_check` — a zero-scan plain btree over bare columns. pgbot emits the
    identifiers to grep in every case convention (camelCase, snake_case,
    PascalCase, CONSTANT_CASE) plus the load-bearing instruction: search *filter*
    positions only (WHERE / JOIN / ORDER BY / GROUP BY / ORM filters), never SELECT
    lists — and how to read a hit vs. a miss.
  - `inconclusive` — GIN/GiST/BRIN, expression, partial, or a cold window. These
    can serve a query shape that simply hasn't run, so they keep "do not DROP INDEX
    on this evidence" and are **never** promoted to actionable by an empty code
    search. pgbot never reads the repo and never drops anything.
- **Verdict write-back (MCP `record_index_verdict`).** An agent records what its
  repo search found (`found_in_code` / `not_found_in_code` / `inconclusive`),
  stored locally per database. On a later run the same still-unused index carries
  the prior verdict forward and notes when the zero-scan window has since grown —
  a one-off grep becomes compounding evidence. New `index_verdicts` store table
  only; no existing table changes.
- **Replica-identity indexes are never reported as unused.** A `REPLICA IDENTITY
  USING INDEX` index shows zero scans on the primary but dropping it breaks logical
  replication and UPDATE/DELETE row identity — now excluded alongside PK / unique /
  exclusion / FK-backing indexes.
- **Destructive-action guards are now structured and guaranteed (`finding.safety`).**
  Every finding whose remediation involves a destructive or irreversible action
  (DROP INDEX, VACUUM FULL, REINDEX, DROP REPLICATION SLOT, a table rewrite) now
  carries machine-actionable guards — `{id, kind: prohibition|precondition, action,
  text, verify}` — instead of leaving the warning to free-form prose a summarizing
  model could drop. They are emitted deterministically in code and guaranteed in
  `--json`, SARIF, the MCP payloads, and both terminal views. Two guards that
  previously existed **only** in docs pages are now on the finding itself: the
  wraparound "don't VACUUM FULL / don't consume XIDs" guard, and the "don't drop a
  replication slot a live standby still depends on" guard (whose remediation no
  longer nudges toward the drop before the check). `pgbot ask` / `explain` reassert
  these guards from code, after the model's text, so the model cannot omit them. A
  build-failing regression test fails CI if a destructive remediation ships without
  a guard. The guards are also carried by SARIF, JUnit (`<failure>` text), and a
  Prometheus `destructive="true"` label; a test AST-scans the render package and
  fails the build if a new output surface ships without carrying them. **For a
  database with a destructive finding, the default and `--full` terminal views now
  add a `⚠` guard line — clean databases are byte-identical.**
- **Verdict strengthening is bounded (index/code correlation).** A stored code
  search plus a growing window is the one place confidence could rise on its own,
  so: a verdict older than the current stats window is marked **stale** (`stale`,
  `age_days`), its age is stated in output ("code check is 47 days old — the
  repository may have changed since"), and a stale verdict never strengthens. The
  strengthened wording reads as corroboration, never authorization (the phrases
  "safe to drop" / "confirmed unused" are never generated), and the `precondition`
  guard persists through any verdict. An `inconclusive` index is never promoted by
  any verdict at any window length. The `if_not_found` caveat now always names
  monthly/quarterly/annual jobs a long window still can't see.

### Changed
- `model.IndexStat` gains `columns`, `method`, `unique`, and `primary` (additive).
  JSON contract `SchemaVersion` → **1.2.0**; a 1.1.0 consumer still parses 1.2.0
  output unchanged.

## [0.3.3] - 2026-08-18

### Changed
- **The npm wrapper is published as `@pgbot/cli`, not `pgbot`.** npm's package-name
  similarity policy blocks the bare name `pgbot` from being created (too close to
  the existing `got`/`hubot` packages), which failed 0.3.2's publish after the six
  platform packages had already gone up. The wrapper now uses the scoped name we
  own: install with `npx @pgbot/cli inspect "$DATABASE_URL"` or
  `npm i -g @pgbot/cli`. Nothing else changes — the installed command is still
  `pgbot`, the six `@pgbot/<os>-<arch>` binary packages are unchanged, and the
  Homebrew formula, `install.sh`, Docker image, and `go install` path are
  unaffected.

## [0.3.2] - 2026-08-18

### Fixed
- Re-cut of 0.3.1 to publish the npm packages — 0.3.1's npm step failed because a
  CI publish needs a 2FA-bypass/automation token. No code changes versus 0.3.1
  (the binaries, Docker image, and signatures are identical). npm is now live:
  `npx @pgbot/cli inspect "$DATABASE_URL"`.

## [0.3.1] - 2026-08-18

### Fixed
- **pgbot no longer measures its own footprint as the database's** (from external
  PR #1 by @mishafyi, measured against a real remote PG18). Several places where
  the read path counted, timed, or reported pgbot's own sessions and session pins:
  - Settings reported pgbot's own session pins (`statement_timeout=15s`, etc.) as
    the server's non-default parameters; now reads the server's real values via a
    transaction-local unpin.
  - Connection count now counts only client backends (not autovacuum/checkpointer/
    walwriter/IO workers), and never pgbot's own pool.
  - The Aurora probe called `aurora_version()`, which errored and booked a rollback
    on every non-Aurora server each run; now detected from `pg_proc`.
  - pg_stat_statements reads no longer spill to temp files (transaction-local
    `work_mem`), so pgbot doesn't report its own `temp_bytes`.
  - The wait sampler's per-poll deadline was too short for a remote link (every
    poll timed out); a fixed budget makes the wait profile work over the internet.
  - `low_cache_hit` requires enough block traffic before grading (a thin sample was
    flipping the finding and the exit code on noise); `vacuum` grades "due?" against
    the actual autovacuum knobs and per-table reloptions; the real index count is
    reported (not the LIMIT-200 scan); idle `Client` waits aren't counted as
    "waiting"; and TPS excludes pgbot's own transactions.

### Added
- **npm distribution is live**: `npx @pgbot/cli inspect "$DATABASE_URL"`.
- Release self-checks: the published image must be anonymously pullable and the
  cosign signature must verify, both asserted after every release.

## [0.3.0] - 2026-08-17

### Added
- **Schema profile for CI (`--profile=schema`, `pgbot lint`).** Runs only the
  findings derivable from the catalog alone — invalid/redundant indexes, unindexed
  foreign keys, a narrow identity column, autovacuum disabled on a table — so it's
  safe against an empty, freshly-migrated database, where the full profile would
  fire `unused_indexes` and `stale_statistics` on everything. A schema report says
  so in its header and makes no claim about a running database's health.
- **`--fail-on-new <base.json>`.** Compare a run against a base report and act only
  on findings the change introduced — new findings, escalated severities, and new
  rows inside an existing aggregate (a fourth unindexed FK on top of three).
  Pre-existing findings are marked `preexisting: true` in `--json`, excluded from
  SARIF and the exit code. This is the migration-PR check: schema profile + base
  vs. head, only regressions fail. The GitHub Action gains `profile` and
  `base-report` inputs.
- **New finding `int4_identity_column`.** A sequence-backed `int4`/`serial` (or
  identity) column wraps at 2.1 billion — `int2` at 32767 — regardless of its
  current value, after which the next insert errors. Detected structurally, so it
  fires on the migration PR while the fix is still free, where the value-based
  `sequence_exhaustion` cannot. **Note:** this is a new finding ID, so anyone with
  a `.pgbot.toml` will see it for the first time and it will fire on serial primary
  keys immediately, some deliberately — scope an `[[ignore]]` to the bounded tables
  you've reasoned about. Its severity is not yet weighted by production table size
  (planned), so read it as "will wrap eventually", not "wraps soon".
- **npm distribution**: `npx @pgbot/cli inspect "$DATABASE_URL"` runs with no prior
  install. The prebuilt binary ships as a per-platform `optionalDependency`
  (`@pgbot/<os>-<arch>`), so it lands in the lockfile with an integrity hash,
  needs no network beyond the registry, and works with `npm ci --ignore-scripts`
  — no `postinstall` download. The wrapper passes argv, stdio, signals, and the
  exit code through verbatim, published from the release tag with npm provenance.

### Changed
- Releases now sign the checksums into a self-contained **cosign bundle**
  (`checksums.txt.cosign.bundle`), and `install.sh` verifies it with
  `cosign verify-blob --bundle` — no longer relying on the `--certificate` /
  `--signature` flags cosign v3 has deprecated. The detached `.sig`/`.pem` are kept
  this release as a fallback.

### Fixed
- The GitHub Action's default `version: latest` no longer 404s. `install.sh`
  treated `latest` as a literal release tag (`pgbot_latest_..._.tar.gz`, a 404);
  it now resolves `latest` via the releases API like an empty value, and the
  Action passes an empty version rather than the literal string. The Action also
  installs into the same `~/.local/bin` it adds to `PATH` instead of disagreeing
  with the installer's default.

## [0.2.1] - 2026-08-17

### Fixed
- **pgbot no longer counts its own connections as findings.** pgbot samples
  through a small connection pool; between short READ ONLY samples each
  connection is briefly idle in a transaction and holds an xmin. The
  pg_stat_activity queries excluded only the single querying backend, so sibling
  pool connections were intermittently counted — a flaky false positive on an
  otherwise-quiet database (`N session(s) idle in transaction` with nothing
  actually idle, a self-pinned vacuum horizon, connection-saturation slots pgbot
  was itself consuming, wait-profile noise, and pgbot listed in its own
  connection breakdown). Every pg_stat_activity query now excludes all of
  pgbot's own backend PIDs — captured when the pool warms, so the exclusion is
  unspoofable (a session can't hide by naming itself `pgbot`) and never affects a
  user service that happens to be named `pgbot`.
- Installer: `PGBOT_INSTALL_DIR` is created if it doesn't exist (a custom path
  like `~/.local/bin`), instead of falling through to an unexpected `sudo`
  prompt.

### Changed
- Installer signature verification prefers a self-contained cosign bundle
  (`checksums.txt.cosign.bundle`) when present, so it no longer depends on the
  `--certificate` / `--signature` flags cosign v3 has deprecated; it falls back
  to the detached certificate + signature when no bundle is published.

## [0.2.0] - 2026-08-17

### Added
- **Index advisor** (`pgbot advise`): missing-index suggestions, each validated
  by the planner with hypopg — nothing is built. Also the MCP `suggest_indexes`
  tool. Requires hypopg + pg_stat_statements + PostgreSQL 16+.
- **Configuration & suppression** (`.pgbot.toml`): per-object `[[ignore]]` rules
  (with expiry and dead-rule detection), `[severity]` remaps, `[thresholds]`
  overrides, and `pgbot config check` / `explain` / `init`. Suppression is always
  visible and never hides a critical or affects the exit code silently.
- **Findings catalogue**: a `docs/findings/<id>.md` page for every finding, an
  offline `pgbot explain-finding <id>`, and a by-dimension index.
- **`pgbot diff`**: compare two baseline snapshots offline, honest about the
  interval it actually used and about resets/evictions between them.
- **`pgbot inspect --all-databases`**: sweep every non-template database in the
  cluster; cluster-wide findings are reported once, not once per database.
- **Recoverability findings**: WAL archiving health, data-checksum failures,
  synchronous-replication degradation, replica lag, stale statistics, and
  autovacuum health.
- **CI-pipeline output**: `--fail-on=<severity>`, `--format=sarif` (uploads to the
  GitHub Security tab), `--format=junit`, `--format=prometheus` (node_exporter
  textfile), and a `pgrundev/pgbot` GitHub Action.
- **JSON Schema** for the `--json` contracts, published as release assets.
- **Windows** builds (amd64, arm64) and per-artifact CycloneDX SBOMs.

### Changed
- **Baseline fingerprints are now per-database within a cluster.** Previously a
  baseline was keyed on the cluster-wide `system_identifier` alone, so snapshots
  from different databases on the same server were merged into one series and
  their deltas were meaningless. The key now includes the database name.
  **On upgrade:** snapshots written by v0.1.x used the old cluster-wide key and
  will not match new per-database runs — those series effectively reset. Old
  snapshots are left in place (the `system_identifier` isn't stored in a snapshot,
  so they can't be recomputed); pgbot prints a one-time notice on the first run,
  and you can clear the stale series with `pgbot baselines prune <fingerprint>`.
- Exit codes are precise and documented: `0` clean · `1` warn · `2` critical ·
  `3` connection/execution failure · `64` usage error. Suppressed findings never
  contribute.

### Security
- **Fixed an information-disclosure defect in `pg_stat_statements` handling.**
  pg_stat_statements normalizes ordinary queries but stores *utility* statements
  (e.g. `CREATE USER … PASSWORD`, `ALTER ROLE`, `DO` blocks, `COPY … FROM PROGRAM`)
  verbatim. The `queries` collector trusted that text as already-parameterized and
  did not scrub it, so a literal secret in such a statement could appear in a
  `--json` report and, through `pgbot explain` / `ask`, be sent to an external
  model. All pg_stat_statements text is now scrubbed before it leaves the process.
  **If you ran a v0.1.x `queries`/`--json`/`explain`/`ask` and shared the output,
  treat any credential in a recent utility statement as exposed and rotate it.**
- **Fixed a dropped redaction marker in query-text scrubbing.** Dollar-quoted
  spans were replaced using regex Expand semantics, so the `$REDACTED$` marker
  parsed as an empty capture-group reference: the sensitive span was removed but
  came out blank instead of marked. Scrubbing now uses literal replacement and is
  covered by a fuzz test.
- Updated pgx to v5.9.2 (fixes a SQL-injection advisory), the Go toolchain to
  1.25.13, and golang.org/x/text to v0.39.0; `govulncheck` now runs in CI and
  reports no vulnerabilities.

[0.13.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.13.1
[0.13.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.13.0
[0.11.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.11.1
[0.11.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.11.0
[0.10.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.10.0
[0.9.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.9.0
[0.8.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.8.1
[0.8.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.8.0
[0.7.2]: https://github.com/pgrundev/pgbot/releases/tag/v0.7.2
[0.7.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.7.1
[0.7.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.7.0
[0.6.3]: https://github.com/pgrundev/pgbot/releases/tag/v0.6.3
[0.6.2]: https://github.com/pgrundev/pgbot/releases/tag/v0.6.2
[0.6.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.6.1
[0.6.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.6.0
[0.5.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.5.1
[0.5.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.5.0
[0.4.3]: https://github.com/pgrundev/pgbot/releases/tag/v0.4.3
[0.4.2]: https://github.com/pgrundev/pgbot/releases/tag/v0.4.2
[0.4.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.4.1
[0.4.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.4.0
[0.3.3]: https://github.com/pgrundev/pgbot/releases/tag/v0.3.3
[0.3.2]: https://github.com/pgrundev/pgbot/releases/tag/v0.3.2
[0.3.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.3.1
[0.3.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.3.0
[0.2.1]: https://github.com/pgrundev/pgbot/releases/tag/v0.2.1
[0.2.0]: https://github.com/pgrundev/pgbot/releases/tag/v0.2.0
