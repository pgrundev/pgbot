---
description: Find the queries eating your PostgreSQL database (pgbot)
argument-hint: "[connection-string]"
---

Identify the queries consuming the most database time.

Use the pgbot `top_queries` MCP tool if it's connected, otherwise run `pgbot queries "$ARGUMENTS"` (fall back to `$DATABASE_URL`). Also run `pgbot tables "$ARGUMENTS"` to spot a large table taking heavy sequential scans — that's a missing-index signal, and it often correlates with a hot query filtering the same table.

For the top five, use the `analyze_queries` MCP tool, or `pgbot queries --analyze "$ARGUMENTS"`: load, waits, largest plan step and fix for each. When it names a root blocker, that is the cause; do not propose an index. Pass on what it could not check.

Then ask what changed: the `advise` MCP tool with `kind` = `query`, or `pgbot advise --kind query "$ARGUMENTS"`. It separates "each call got slower" from "called more often", and links captured plans when there are any (`diff_plans`, or the `pgbot plan diff` command it prints). Name the periods it compared and how much of them was observed.

Report the top consumers by `share` (percent of total execution time). For a missing index use `advise` with `kind` = `index`; its SQL is for review and nothing runs it. For the worst query, suggest a safe next step — a covering or partial index for the exact predicate, a rollup/materialized counter, or a query rewrite. A single query above ~30% of total time is the real hot path; index-dropping won't touch it. Never `EXPLAIN ANALYZE`; `EXPLAIN` (no ANALYZE) is fine.
