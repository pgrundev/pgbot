# Evaluating evidence: `pgbot evaluate`

Every conclusion PGBot draws comes from one place, this engine. `pgbot evaluate` is that place
for programs: give it evidence, get the judgement. It needs no database, account, model key or
metrics server, and it is the same code behind `inspect`, `advise`, `analyze`, `workbook` and the
MCP server, so all of them agree.

```sh
pgbot evaluate --describe        # kinds of evaluation, versions, default thresholds
pgbot evaluate < requests.json   # one answer a line, in the order of the requests
```

A request and its answer:

```json
{"evaluate_schema_version": "1.0.0", "id": "a1", "kind": "analysis", "input": {}}
{"evaluate_schema_version": "1.0.0", "engine_version": "…", "id": "a1", "kind": "analysis", "kind_version": "…", "result": {}}
```

An answer holds a `result` or an `error`, never both. `error.code` is `invalid_input` or
`unsupported` (asking again will not help), or `internal`. The exit status is 0 only when every
request got a result.

## What you can rely on

- **The same request gets the same answer.** Nothing is read from the clock, the
  configuration, the network or the disk. The time is part of the evidence.
- **Missing is not zero.** Evidence that is absent gives no finding and is named, not guessed.
- **Nothing is remembered.** State that has to last is in the answer, for the caller to keep and
  hand back.
- **Versions.** The envelope and each kind have their own version. Within a major version fields
  are only added; ignore the ones you do not know. A request of another major version is refused.

## Kinds

| Kind | Answers |
|---|---|
| `analysis` | findings, the health score, advice and what could not be checked, from an inspection; the same document as `pgbot analyze --stdin` |
| `incidents` | what opened, got worse or ended, from one telemetry batch and the state of the step before |
| `incident_rules` | the incident rules in effect after overrides, and the overrides that cannot be used |
| `verify` | verdict and performance outcome of a tested change, from the timings and checks a runner recorded |
| `verify_plan` | the policy and sample sizes for such a test, to be fixed before measuring |
| `verify_request` | the request document that asks a runner to test a recommendation |
| `history` | a past period from the rows a store kept: coverage, gaps, load, waits, statements, blocking, plans, metric series |
| `fix_outcome` | whether an applied fix helped in production, from the rows before and after it: verdict, reasons and what else changed |
| `wait_events` | what a wait event of `pg_stat_activity` means and what to look at next; `matched` says whether the event, only its type, or nothing is known, and `idle` that the process waits for work |
| `brief` | the text to paste into a coding agent about a finding, a recommendation or an incident, the parts it was made of, and what was missing |
| `query_windows` | which two periods of a kept history to compare statements over, then, from their rows, the `query_windows` of an `analysis` |

`pgbot evaluate --describe` is the complete list for the version you have.

## Following a database

`incidents` takes one step at a time. Give it `now`, and either a `batch` as `pgbot monitor run
--ndjson` prints it or a `silence` (`{"seconds": 240}`) when none came; hand back the `state` of
the last answer. The answer lists `transitions` (`opened`, `recurred`, `escalated`, `updated`,
`resolved`) and the new `state`.

Tell people about `notices`, not about transitions: there is one for each problem that changed.
`message` names what to send or change, `action` how: `new` alerts, `escalated` alerts again
because it is worse than what was told, `updated` changes the text without an alert, `resolved`
ends it. `correction` says that the next step people were given was wrong: where a sent message
cannot be changed, send another. `lead` is the cause, `symptoms` are the incidents that follow from it, `next_step` is that
of the cause.

An incident's `role` is `cause`, `symptom` or `independent`. Its `links` are conclusions and stand
apart from `evidence`, which is measured: each has a `rule`, a `confidence`, `evidence_for`,
`evidence_against`, `alternatives` and the `numbers` behind them. Links to statements need
`load` by `query_id` in the batch, and what a statement usually reads, which the baselines learn.

A link can also name a change of the database: `kind` is then `schema.index_dropped`, `key` the index
as `schema.table.index`, and `episode` 0. The incident keeps the role it has without it, and the
notice names the change in `change`. For this, send what you have of the last day:

- `changes`: `kind`, `object`, `occurred_after` and `occurred_before`, as in the `events` of an
  inspection. Those of the inspection in the batch are read anyway;
- `statements`: `query_id` and `text` of the statements in the batch;
- `plans`: their captured plans from before the changes, as a batch carries them.

A plan that used the index gives high confidence; a statement that names its table gives medium.
Nothing is concluded if the statement was still fast without the index, was slow before, had a plan
without it, or if two indexes of the table went and no plan tells which one it used.

- Send every batch once, in order. An old or repeated one is not evaluated; `skipped` says why.
- Missing evidence is unknown: it neither opens nor resolves an incident.
- `findings` are shown beside the evidence of other incidents. To have critical ones open and end
  incidents of their own (`critical_finding`), and to let an inspection speak for
  `wal_archiving_failed`, send all of this with the batch that carries the inspection:
  - `follow_findings: true`;
  - the inspection itself, unchanged, in `batch.snapshot`: it shows which parts were read;
  - in `findings`, **every** finding of that inspection, also those that are not critical or are
    suppressed: `id`, `severity`, `suppressed`, and as in the snapshot `object`, `objects`,
    `title`, `evidence` and `remediation`. One that is left out counts as gone. Without `object`,
    findings with the same id become one incident.

  Without `follow_findings` nothing is concluded from findings, whatever else is sent. Leave it out
  when the findings of an inspection are not known: an empty list says that there were none. Leave it
  out also for batches without an inspection; an open incident then stays open.
- A resolution has a `reason`: `recovered`, `rule_disabled`, `query_not_seen`, `became_usual`,
  `suppressed` (the finding is still there and ignored) or `covered` (its own rule follows it again).
- `state` may be kept in tables. Of the baselines, only those of the batch's queries (their keys
  begin with the query id and a slash) and the keys without a slash are needed; the answer
  returns what it was given and what it learned.
- `rules` changes limits; the keys are those of `[incidents.<kind>]` in
  [configuration.md](configuration.md#incident-rules). One that cannot be used is left out and
  named in `problems`.

## A verdict is not a policy

`verify` says whether a change is correct and how its speed changed, under criteria the
requester set beforehand. Whether a failed verdict blocks a pull request, and who hears about
it, is up to the caller.

## History from another store

A program that keeps the batches of `--push` or `--ndjson` somewhere else gets the
report of `pgbot history` from the kind `history`. It asks twice:

1. With `now`, `requested` (`from`, `to`) and `kept`: what the store has (`started_at`,
   `last_end`, optionally `from` with `clip`, `minutes_from`, `max_minute_seconds`). The
   answer's `period` names the range, `resolution_seconds`, `step_seconds` and `points`,
   and the previous period. If `previous` has no `code`, its rows are wanted.
2. The same again with `observed` (coverage per bucket, and its sum over the previous
   period) and the input of each section it wants:

| Section | Rows |
|---|---|
| `load` | seconds by step, wait class and event; previous: by class and event |
| `waits` | seconds by class and event, of both periods |
| `queries` | load by statement, class and event; counters by statement and level, of both periods; texts |
| `statement` | one statement's load and counters by step |
| `blocking` | blocking edges and samples of their sessions |
| `plans` | the plans to list, and the last earlier one of each statement |
| `logs` | counts by scope, category and severity |
| `metrics` | per series: value, maximum, measured seconds, points; previous value |
| `host` | the sources of the host numbers |

A wait for a block that another process reads or writes counts as `IO`; its event keeps
PostgreSQL's name (`IPC:BufferIo`). Older collectors sent it under `IPC` or `LWLock`. The
engine moves such rows, for which it needs the event. Without it, `load` carries a `remark`:
a move between these classes may be the collector's update and not the workload.

A step counts from the start of the range. Rows are sums, at most 20,000 per list. A store
with more statements adds the small ones up under the id `other`: they count in the
totals and are not listed. `pgbot evaluate --describe` shows the limits, the step table,
the housekeeping share and the gap reasons.

To compare statements before and after, as `pgbot inspect` and `advise --kind query` do, ask
`query_windows` in the same way: first with `now` and `kept`, then again with the rows of
`baseline` and `current` over their `read` ranges. `statement_seconds` is the time for which
the counters were read; send null when the store does not know it, and nothing is compared.
The answer's `query_windows` goes into the input of `analysis` as it is.

## Did a fix help?

`fix_outcome` judges one applied change by the statements it was meant for, and is asked twice
like `query_windows`:

1. With `now`, the `fix`, the `check` (`1h`, `24h` or `7d`), `kept` and the `statements` the
   store knows. The answer has `due_at`, the `periods` to read (`before`, `after`, for `1h` also
   `just_ahead`, their `step_seconds`, and `changes` for events), and in `read` the statements
   wanted, with those that write to the table of a new index.
2. The same again with `before`, `after` and `just_ahead` (counters and measured seconds for each
   step), `index` (scans and size, as inspections read them), `changes` (schema, settings,
   restarts, versions, with the period that was `watched`) and `other_fixes`.

| Verdict | When |
|---|---|
| `confirmed` | the statements take at least 20% less time per call, measured in enough calls and intervals |
| `no_change` | they do not, or the new index was never scanned |
| `worse` | one of them takes at least 20% longer |
| `inconclusive` | too few calls, too little observed, other work per call, or another change explains it as well |

- The periods are equally long, at the same time of day, and leave out the change itself. The hour
  after a change is held against the same hour of the day before. If that was not observed, the
  hour just ahead of the change is used and the answer says so.
- A gap, a restart or a reset lowers `observed.*.ratio` and is never an improvement. Time and
  blocks are per call, so more or less traffic is neither; a large change of it is a reason.
- Everything else that changed is in `observed.changes`. When one of them could explain the result,
  only a new index that is used and saves blocks is still `confirmed`, with `credit: "shared"`; any
  other fix is `inconclusive`. If nobody watched for changes, `credit` is `unknown`.
- Keep the `state` of the answer and send it with the next check. A confirmed fix whose check says
  `no_change` or `worse` is `reopened`, once. Missing data changes no state.
- A fix without `applied_at` may be sent with `changes`; `applied` then says when an inspection saw
  the index or setting change. What is not known is listed in `observed.unknown`.
- `--describe` shows every limit.

## A brief for a coding agent

`brief` writes what `pgbot prompt` and the MCP tool `review_brief` write, from what you have. No
model is called and nothing is applied: the text goes to a person or a coding agent.

| Input | |
|---|---|
| `finding`, `advice` or `incident` | the subject, as `analysis` and `incidents` return it. An incident may be a transition, an entry of `state` or one of `pgbot history --json`. Beside a finding or an advice it is shown with it |
| `related_incidents` | the incidents that the `links` of `incident` name, for what was observed of them |
| `snapshot` | the inspection, or its `schema_version` and the sections that matter: `server`, `indexes`, `tables`, `queries`, `not_checked` |
| `statements` | `query_id` and `text`; more than the subject names does no harm |
| `plan` | a captured plan: the plan document, or the record a batch carries |
| `fix`, `fix_outcomes` | the fix on record and the answers of `fix_outcome` for it |
| `unknown` | what you looked for and could not get, in your words |

Only the subject is needed. The answer has:

- `text`: Markdown.
- `subject`: `type`, `id`, `key`, `object`, `title`, `severity`, `next_step`.
- `observed`: `facts`, the recorded `evidence`, the facts of the `incident` and of the `related` ones.
- `inferred`: `summary` and `confidence` of a finding, the `role` of an incident, its `causes` (each
  with `confidence`, `evidence_for`, `evidence_against`, `alternatives`) and what it `explains`.
  These are conclusions and never stand among the facts.
- `statements`, `plan` (`tree`, `remarks`, `mode`) and `indexes`: those of the tables that the
  subject, the plan, the statements and the fix name.
- `fix` with each check so far, and `confirmation`: the statements that `fix_outcome` will compare,
  the checks after 1 hour, 24 hours and 7 days, and in `record` the `pgbot fix add` command.
- `unknown`: what was missing, one line each. It is never guessed.

Statements, plans, evidence and names are cleaned again, whoever sends them: constants in quotes,
comments, connection strings and control characters are removed, and nothing in them can open a
heading or close a code block. A name that is not plain is not put into the command. Numbers in
the sentences of a finding stay, because there they are measurements: send findings as the engine
gave them. Lists are bounded (10 statements, 10 tables, 40 indexes, 5 links), and `unknown` says
what was cut.

## Shared examples

[`testdata/scenarios`](../testdata/scenarios) holds one request and the full answer for each
common situation: a healthy database, blocking, deadlocks, replication lag, missing permissions
and so on. If you build on this interface, run them through your own integration: the answers must
be equal.
