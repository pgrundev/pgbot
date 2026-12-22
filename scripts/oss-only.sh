#!/usr/bin/env bash
# Shows that pgbot on its own answers every diagnostic question: one binary and one
# PostgreSQL server on a Docker network without a way out. No account, AI key,
# metrics server or other PGBot product exists in there. Takes about a minute.
#
#   scripts/oss-only.sh [postgres-major]      DOCKER="sudo docker" if needed
set -euo pipefail
cd "$(dirname "$0")/.."
D=${DOCKER:-docker} V=${1:-17} N=pgbot-oss-only-$$ T=$(mktemp -d) rc=0
cleanup() { $D rm -f "$N-db" "$N-cli" >/dev/null 2>&1 || true; $D network rm "$N" >/dev/null 2>&1 || true; rm -rf "${T:?}"; }
trap cleanup EXIT
CGO_ENABLED=0 GOOS=linux go build -o "$T/pgbot" ./cmd/pgbot
chmod 755 "$T" "$T/pgbot"
$D network create --internal "$N" >/dev/null
$D run -d --name "$N-db" --network "$N" --network-alias db --memory 512m -e POSTGRES_PASSWORD=pw "postgres:$V" \
  -c shared_preload_libraries=pg_stat_statements -c track_io_timing=on -c deadlock_timeout=200ms >/dev/null
$D run -d --name "$N-cli" --network "$N" --memory 512m -v "$T:/t:ro" -e PGPASSWORD=pw -e DATABASE_URL=postgres://pgbot_ro:pw@db/shop "postgres:$V" sleep 600 >/dev/null
in_cli() { $D exec -i "$N-cli" "$@"; }
sql() { in_cli psql -qX -v ON_ERROR_STOP=1 -h db -U postgres "$@"; }
for _ in $(seq 60); do sql -c 'SELECT 1' >/dev/null 2>&1 && break; sleep 0.5; done

if in_cli timeout 3 bash -c '</dev/tcp/1.1.1.1/443' 2>/dev/null; then echo "FAIL     the network has a way out"; exit 1; fi
echo "ok       no way out of the network"

sql -c 'CREATE DATABASE shop'
sql -d shop <<'SQL'
CREATE EXTENSION pg_stat_statements;
CREATE TABLE customers (id int PRIMARY KEY, n int DEFAULT 0);
CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL REFERENCES customers, note text);
INSERT INTO customers SELECT g FROM generate_series(1, 2000) g;
INSERT INTO orders (customer_id, note) SELECT 1 + g % 2000, repeat(md5(g::text), 3) FROM generate_series(1, 200000) g;
ANALYZE;
CREATE ROLE pgbot_ro LOGIN PASSWORD 'pw' IN ROLE pg_monitor;
GRANT CONNECT ON DATABASE shop TO pgbot_ro; GRANT SELECT ON ALL TABLES IN SCHEMA public TO pgbot_ro;
SQL

# expect NAME PATTERN COMMAND…: the output has to match, whatever the exit code says
# (findings are supposed to change it).
expect() { local name=$1 pattern=$2 out; shift 2; out=$(in_cli "$@" 2>&1) || true
  if grep -Eq -- "$pattern" <<<"$out"; then echo "ok       $name"; else echo "FAIL     $name: no \"$pattern\" in:"; head -c 1500 <<<"$out"; echo; rc=1; fi; }
P=/t/pgbot

expect first-inspection '"schema_version"' $P inspect --json
in_cli $P monitor run --mode live --every inspect=15s --every statements=10s --quiet >"$T/monitor" 2>&1 & M=$!
sleep 3
# Slow scans, a blocked session, a deadlock and rollbacks.
(for _ in 1 2 3 4 5; do sql -d shop -c "SELECT count(*) FROM generate_series(1, 100) g, LATERAL (SELECT count(*) FROM orders WHERE customer_id = g) x"; sleep 3; done) >/dev/null &
sql -d shop -c "BEGIN; UPDATE customers SET n = n + 1 WHERE id = 1; SELECT pg_sleep(18); COMMIT" >/dev/null & sleep 1
sql -d shop -c "UPDATE customers SET n = n + 1 WHERE id = 1" >/dev/null &
(sql -d shop -c "BEGIN; UPDATE customers SET n = 2 WHERE id = 10; SELECT pg_sleep(2); UPDATE customers SET n = 2 WHERE id = 11; COMMIT" >/dev/null 2>&1 || true) &
(sql -d shop -c "BEGIN; UPDATE customers SET n = 3 WHERE id = 11; SELECT pg_sleep(2); UPDATE customers SET n = 3 WHERE id = 10; COMMIT" >/dev/null 2>&1 || true) &
sleep 9
expect waits '[Ll]ock' $P waits --duration 2s
expect activity 'blocked|Lock|transactionid' $P activity
expect blocking-finding 'blocking_chains' $P inspect --json
wait $(jobs -p | grep -v "^$M$") || true
sleep 3

expect health-score 'health: [0-9]+/100' $P inspect
expect deadlocks-counted '"deadlocks_total": *[1-9]' $P inspect --json
expect missing-index 'customer_id' $P advise --kind index
expect query-advice 'no earlier run|orders' $P advise --kind query
expect vacuum-health 'orders' $P vacuum
expect top-queries 'customer_id' $P queries
expect config-tuning 'statement_timeout' $P tune
expect html-report '<html' $P report
expect why-offline 'baseline|regress|change|window' $P why
in_cli pkill -INT pgbot || true; wait "$M" 2>/dev/null || true
expect history-overview 'sessions|coverage|observed' $P history --last 10m
expect history-blocking 'customers' $P history blocking --last 10m
expect history-queries 'orders' $P history queries --last 10m
expect history-incidents 'eadlock' $P history incidents --last 10m
expect judge-evidence '"analysis"' $P evaluate --describe
expect mcp 'evaluate' bash -c "printf '%s\n' '{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}' | $P mcp"
[ $rc = 0 ] && echo "pgbot alone: complete" || echo "pgbot alone: NOT complete"
exit $rc
