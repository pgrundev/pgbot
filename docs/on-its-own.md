# What pgbot answers on its own

One binary and a read-only role are enough for every diagnosis below. Nothing here needs an
account, a paid plan, an AI key, a metrics server or another PGBot product. Products built around
pgbot ask the same engine through [`pgbot evaluate`](evaluate.md), so they reach the same
conclusions; what they add is their own interface, storage, team work and delivery.

`scripts/oss-only.sh` checks this page: it runs pgbot next to a PostgreSQL server on a Docker
network without a way out.

| Question | Command | Needs besides the role |
|---|---|---|
| Is it healthy, and what first? | `pgbot inspect` | – |
| What could not be checked? | `pgbot inspect`, "NOT CHECKED" | – |
| What is slow or new, and since when? | `pgbot inspect`, `pgbot advise --kind query` | `pg_stat_statements`; an earlier run or `monitor run` |
| Why did it get worse? | `pgbot why` | two or more runs |
| Where does the time go? | `pgbot waits`, `pgbot history load` | history: `monitor run` |
| Who blocks whom, now and last night? | `pgbot activity`, `pgbot history blocking` | history: `monitor run` |
| What broke, when, and is it over? | `pgbot history incidents` | history: `monitor run` |
| Did the fix help in production? | `pgbot fix show` | history: `monitor run` |
| Which indexes are missing, unused or redundant? | `pgbot advise --kind index`, `pgbot indexes` | HypoPG for planner-tested estimates |
| Does vacuum keep up? | `pgbot vacuum`, `pgbot advise --kind vacuum` | – |
| Did a plan change? | `pgbot plan diff`, `pgbot advise --kind plan` | captured plans |
| Which settings do not fit? | `pgbot tune` | – |
| What does the server log say? | `pgbot logs`, `pgbot history logs` | right to read the log |
| Is a migration safe? | `pgbot lint`, `pgbot inspect --fail-on-new` | – |
| Did a tested change help, with the same rows? | `pgbot workbook compare`, `pgbot verify result` | your measurements, or a runner's result |

## Quick look or continuous collection

- `pgbot inspect` stays quick: it samples for a few seconds, reads the statistics views once and
  exits. Run it as often as you like.
- `pgbot monitor run` is the deeper mode, and it is your choice: a foreground process that samples
  activity, waits, blocking and statements into one local file. Questions about the past need it.
  See [monitor-run.md](monitor-run.md).

## What stays outside

pgbot never changes a database. It does not provision test copies: `pgbot verify request` writes a
file for a runner, and any runner may answer. The optional `ask`, `explain` and `--ai` put findings
into words with a model of your choice, a local one included; they add no finding of their own.
