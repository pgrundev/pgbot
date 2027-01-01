# Quickstart: from "is it healthy?" to a change you can test

This page follows one slow query from the first report to a test request. It takes about
ten minutes, uses a sample database that you create and drop, and needs no account, AI key
or Docker. PGBot only reads: every statement that changes something is run by you, with
`psql`.

You need PostgreSQL 14 or newer that you may experiment on, with
`shared_preload_libraries = 'pg_stat_statements'`, plus `psql`
and `bash`.

## 1. Install

```sh
curl -fsSL https://pgbot.dev/install | sh     # or: brew install pgrundev/tap/pgbot
```

Or build it from a clone of this repository with Go:

```sh
CGO_ENABLED=0 go build -o pgbot ./cmd/pgbot
export PATH="$PWD:$PATH"
```

## 2. A sample database and a restricted role

Set the address of your test server once, with an administrator who may create databases
and roles. PGBot never uses this one.

```bash
export ADMIN_URL="postgres://postgres:secret@localhost:5432"
mkdir pgbot-quickstart && cd pgbot-quickstart
```

```bash
psql -q "$ADMIN_URL/postgres" -c 'CREATE DATABASE shop'
psql -q "$ADMIN_URL/shop" <<'SQL'
CREATE EXTENSION pg_stat_statements;
CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL, total numeric NOT NULL, note text);
INSERT INTO orders (customer_id, total, note)
  SELECT 1 + g % 20000, g % 500, repeat(md5(g::text), 3) FROM generate_series(1, 300000) g;
CREATE INDEX orders_customer_id ON orders (customer_id);
ANALYZE orders;
SQL
```

`pgbot init` prints the SQL for the role and does not run it. Read it, then run it as the
administrator:

```bash
pgbot init --database shop | sed 's/REPLACE-WITH-A-STRONG-PASSWORD/quickstart/' > role.sql
cat role.sql
psql -q "$ADMIN_URL/shop" -f role.sql
```

From here on PGBot connects as that role:

```bash
export DATABASE_URL="postgres://pgbot_ro:quickstart@localhost:5432/shop"
pgbot init --verify
```

The role can read statistics, not your rows. The advisors work with that. To let them ask
the planner about a table, the role needs `SELECT` on it, which also lets it read the rows.
That is your choice, table by table. Here it is only sample data:

```bash
psql -q "$ADMIN_URL/shop" -c 'GRANT SELECT ON orders TO pgbot_ro'
```

## 3. The first look

`inspect` exits with 1 on warnings and 2 on critical findings, so that a script can react.

```bash
pgbot inspect
```

## 4. Collect while something goes wrong

Normally the collector just keeps running: `pgbot monitor run` with its defaults, as a
service. Here it samples faster, and an application looks up orders at the same time.

```bash
while sleep 0.05; do
  echo "SELECT id, total FROM orders WHERE customer_id = $((RANDOM % 20000 + 1));"
done | psql -qX "$ADMIN_URL/shop" > /dev/null &
LOAD=$!
pgbot monitor run --mode live --every statements=10s --quiet &
COLLECTOR=$!
sleep 10
```

Keep the plan of the lookup as it is now. `sql explain` plans the statement and does not
run it; `plan import` removes the constants.

```bash
LOOKUP="SELECT id, total FROM orders WHERE customer_id = 42"
QUERY_ID=$(psql -XAt "$ADMIN_URL/shop" -c "SELECT queryid FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid
  WHERE datname = current_database() AND query LIKE 'SELECT id, total FROM orders%' LIMIT 1")
pgbot sql explain --json "$LOOKUP" > before.json
pgbot plan import before.json --query-id "$QUERY_ID"
```

The collector writes once a minute, so its first report takes that long.

```bash
sleep 120
pgbot monitor health
```

Now somebody drops an index that "nobody uses":

```bash
psql -q "$ADMIN_URL/shop" -c 'DROP INDEX orders_customer_id'
sleep 130
pgbot sql explain --json "$LOOKUP" > after.json
pgbot plan import after.json --query-id "$QUERY_ID"
```

## 5. Look back

```bash
pgbot history --last 5m
pgbot history queries --last 2m
```

Averages divide by the time that was really observed, and gaps are listed.

## 6. Ask what changed, and why

Without `--since`, the last 15 minutes are compared with up to an hour before them.

```bash
pgbot advise --kind query --since 1m
```

The answer says that each call got slower, not that there are more calls. It names both
periods and where they came from, links the two plans, and prints the command that
compares them. The same comparison works on files:

```bash
pgbot plan diff before.json after.json
```

## 7. Ask what to do

```bash
pgbot advise --kind index
pgbot advise list
```

The proposal carries its evidence, risk, SQL and rollback. Its id depends only on the rule
and the index, so it is the same here as on your screen. With the `hypopg` extension
installed the planner has checked it; without, it rests on statistics and says so. Neither
is a measured speed-up.

```bash
ADVICE=adv_024c4240b52f25a7
pgbot advise show "$ADVICE"
```

## 8. Write down what you tried

A workbook is one JSON file to keep next to the code. The timings below are made up. Put in
your own, and say how you know that the rows are the same.

```bash
echo "$LOOKUP" > lookup-query.sql
pgbot workbook create lookup.workbook.json --title "Order lookup by customer" --query-id "$QUERY_ID" --sql lookup-query.sql
pgbot workbook add-variant lookup.workbook.json baseline --plan after.json --median-ms 21.4 --stddev-ms 1.2 --runs 20
pgbot workbook add-variant lookup.workbook.json with-index --plan before.json --median-ms 0.1 --stddev-ms 0.02 --runs 20 \
  --correctness equivalent --correctness-basis "an index does not change the rows"
pgbot workbook note lookup.workbook.json "The index was dropped as unused."
pgbot workbook compare lookup.workbook.json
```

## 9. Hand it over

A review brief for a colleague or a coding assistant, made without AI:

```bash
pgbot prompt "$ADVICE" --out brief.md
cat brief.md
```

A request for a test runner that applies the change to isolated copies. This writes a file.
It starts nothing and holds no connection details.

```bash
pgbot verify request "$ADVICE" --target-alias shop --reviewed-by you --out request.json
cat request.json
```

When the runner is done, `pgbot verify result result.json --request request.json` checks
its answer and shows it.

## 10. Clean up

```bash
kill "$LOAD" "$COLLECTOR"
wait
psql -q "$ADMIN_URL/postgres" -c 'DROP DATABASE shop WITH (FORCE)' -c 'DROP ROLE pgbot_ro'
```

What PGBot learned stays in `~/.local/state/pgbot`: `baselines.db` holds the runs, plans and
recommendations, `history.db` what the collector saw.

## Next

- [Continuous collection](monitor-run.md): run it as a service, read server logs, add host
  metrics
- [Findings](findings/README.md): what each one means and how to check it yourself
- [Configuration](configuration.md): thresholds and what to ignore
