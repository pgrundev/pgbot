# Security policy

pgbot connects to production PostgreSQL databases. We take reports seriously.

## Reporting a vulnerability

**Please do not open a public issue for a security problem.** Instead, use GitHub's
private vulnerability reporting: on the repository, go to **Security → Report a
vulnerability**. That opens a private advisory only maintainers can see.

Include what you found, how to reproduce it, and the impact. We'll acknowledge
within a few days and keep you updated through the advisory.

## Scope worth a report

pgbot's security posture is that it is **read-only** and **never executes an
inspected query**. A report that breaks either invariant is high priority:

- Any path where pgbot writes to, or executes a statement against, the target
  database (it pins `default_transaction_read_only`, runs everything in
  `BEGIN READ ONLY`, and only ever `EXPLAIN`s — never `EXPLAIN ANALYZE`).
- PII leaking into a `model.Context`, `--json`, the baseline store, or the AI
  payload (query text is scrubbed; connection strings are redacted).
- A credential read from `.pgbot.toml` (it refuses credential-shaped keys).
- A dependency vulnerability `govulncheck` should have caught.

## Planning can run functions

PostgreSQL evaluates an `IMMUTABLE` function with constant arguments while it plans a
query, and a `STABLE` one to estimate rows. `EXPLAIN` without `ANALYZE` does it too. The
function then runs with the rights of pgbot's role. `advise`, `sql explain` and the MCP
tools `suggest_indexes` and `explain_plan` therefore refuse a query whose text calls such
a function outside `pg_catalog`, unless its first argument is a column or a `$1`
placeholder. Built-in functions and functions in C are allowed: only a superuser can
create those.

pgbot reads the text of the query and does not see a function that is called

- by a view, an operator, a cast to a domain, a row-level security policy, a constraint
  or an index expression;
- inside another function that PostgreSQL inlines;
- on a column that a subquery or view sets to a constant.

Such a function is limited by the read-only transaction, which refuses writes to
tables and sequences, by `statement_timeout` (15 s) and `lock_timeout` (2 s), and by what
the role may do. These limits do not cover everything: a function can change settings of
pgbot's session, including the timeout of the statements after it, take advisory locks,
and use whatever else the role is allowed, such as reading monitoring data or, for a
superuser, running programs. So **do not run these commands as a superuser** on a
database where people you do not trust can create functions. Use the `pg_monitor` role,
with `SELECT` on the tables you want planned.

`inspect`, `monitor` and `history` plan no application queries and are not affected.

## Supported versions

Fixes land on the latest release. See the version-support table in the README for
which PostgreSQL versions are supported.
