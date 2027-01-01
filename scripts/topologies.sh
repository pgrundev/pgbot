#!/usr/bin/env bash
# The tests that need more than one plain server: HypoPG, logical replication, a
# streaming standby, PgBouncer (three ways) and PgDog. Without them these tests skip.
#   scripts/topologies.sh [version ...]     (default: 14 15 16 17 18 19, side by side)
# DOCKER="sudo docker" if yours needs it; PORT is the first of 10 ports per version;
# QUICKSTART=1 adds the walk through docs/quickstart.md (5 minutes).
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
D=${DOCKER:-docker} PORT=${PORT:-25800} OUT=$(mktemp -d) L="--label pgbot.topology=$$"
chmod 755 "$OUT"
topology='TestIntegration_(physicalStandby|poolerSessionsAreLeftUntouched|detectPgDog|subscriptionErrors|advise|advisorTargets|olderConsumers|planningRuns|sqlExplainRuns|collation|placeholdersPlan|analyzeParity|blindRole|foreignKeyAdvice|indexAdvisorOn|vacuumAdvisor|docVerify|jitIs|failedArchiving)'
[ -n "${QUICKSTART:-}" ] && topology="$topology|TestIntegration_quickstart" && export PGBOT_TEST_QUICKSTART=1

one() {
  local v=$1 p=$((PORT + ($1 - 14) * 10)) n=pgbot-topology-$$-$1 dir=$OUT/$1 rc=0 a u
  u=postgres://postgres:pw@127.0.0.1
  a=$u:$p/postgres; mkdir -p "$dir"
  ready() { for _ in $(seq 90); do psql -qXAt "$1" -c 'SELECT 1' >/dev/null 2>&1 && return; sleep 1; done; echo "PostgreSQL $v: $2 did not start"; return 1; }
  printf 'FROM postgres:%s\nRUN apt-get update -qq && apt-get install -yqq --no-install-recommends postgresql-%s-hypopg >/dev/null && rm -rf /var/lib/apt/lists/*\n' "$v" "$v" | $D build -q -t "pgbot-topology:$v" - >/dev/null || return 1
  $D network create $L "$n" >/dev/null
  local flags="-c shared_preload_libraries=pg_stat_statements -c wal_level=logical -c archive_mode=on -c max_connections=200 -c max_replication_slots=20 -c max_wal_senders=20"
  run() { $D run -d --rm --network "$n" $L "$@" >/dev/null; }
  run --name "$n" --memory 1g -e POSTGRES_PASSWORD=pw -p 127.0.0.1:$p:5432 "pgbot-topology:$v" $flags
  ready "$a" "the server" && sleep 2 && ready "$a" "the server" || rc=1
  $D exec -u postgres "$n" bash -c 'echo "host replication all all scram-sha-256" >> $PGDATA/pg_hba.conf'
  psql -qX "$a" -c "SELECT pg_reload_conf()" -c "CREATE EXTENSION pg_stat_statements" -c "CREATE TABLE people (id serial PRIMARY KEY, email text)" \
    -c "CREATE ROLE pgbot_ro LOGIN PASSWORD 'ro' IN ROLE pg_monitor" >/dev/null || rc=1
  run --name "$n-standby" --memory 512m -e PGPASSWORD=pw -p 127.0.0.1:$((p + 1)):5432 --user postgres --entrypoint bash "pgbot-topology:$v" \
    -c "mkdir -m 700 /tmp/s && pg_basebackup -h $n -U postgres -D /tmp/s -R -X stream && exec postgres -D /tmp/s $flags"
  bouncer() { run --name "$n-$1" --memory 128m -p 127.0.0.1:$2:5432 -e DATABASE_URL="postgres://postgres:pw@$n:5432/postgres" -e AUTH_TYPE=scram-sha-256 "${@:3}" edoburu/pgbouncer; }
  bouncer transaction $((p + 2)) -e POOL_MODE=transaction
  bouncer ignoring $((p + 3)) -e POOL_MODE=transaction -e IGNORE_STARTUP_PARAMETERS=pgbot.direct
  bouncer session $((p + 4)) -e POOL_MODE=session
  printf '[general]\nhost = "0.0.0.0"\nport = 6432\npooler_mode = "transaction"\n\n[[databases]]\nname = "postgres"\nhost = "%s"\n' "$n" >"$dir/pgdog.toml"
  printf '[[users]]\nname = "postgres"\ndatabase = "postgres"\npassword = "pw"\n' >"$dir/users.toml"
  run --name "$n-pgdog" --memory 256m -p 127.0.0.1:$((p + 5)):6432 -v "$dir:/c:ro" ghcr.io/pgdogdev/pgdog:latest pgdog --config /c/pgdog.toml --users /c/users.toml
  local i=1 what poolers=
  for what in standby pgbouncer pgbouncer-ignoring pgbouncer-session pgdog; do
    ready "$u:$((p + i))/postgres" "$what" || rc=1
    [ $i -gt 1 ] && poolers="$poolers${poolers:+,}$u:$((p + i))/postgres"
    i=$((i + 1))
  done
  export PGBOT_TEST_DSN=postgres://pgbot_ro:ro@127.0.0.1:$p/postgres PGBOT_TEST_SUPERUSER_DSN=$a PGBOT_TEST_STANDBY_DSN=$u:$((p + 1))/postgres
  export PGBOT_POOLER_DSN=$u:$((p + 2))/postgres PGBOT_PGDOG_TEST_DSN=$u:$((p + 5))/postgres PGBOT_POOLER_TEST_DSNS=$poolers
  if [ $rc = 0 ]; then
    go test -v -count=1 -p 1 -timeout 15m -run "$topology" ./... >"$dir/test.txt" 2>&1 || rc=1
    # This one needs writes going on, which the standby's test must not have.
    echo "INSERT INTO people (email) VALUES ('l@example.com');" | $D exec -i "$n" pgbench -U postgres -n -c 2 -R 100 -T 60 -f /dev/stdin postgres >/dev/null 2>&1 &
    sleep 2
    PGBOT_TEST_LOAD=1 go test -v -count=1 -p 1 -run TestIntegration_poolerRates ./... >>"$dir/test.txt" 2>&1 || rc=1
  fi
  $D rm -fv "$n-pgdog" "$n-session" "$n-ignoring" "$n-transaction" "$n-standby" "$n" >/dev/null 2>&1
  $D network rm "$n" >/dev/null 2>&1
  touch "$dir/test.txt"
  echo "PostgreSQL $v: $(grep -c '^--- PASS' "$dir/test.txt") passed, $(grep -c '^--- FAIL' "$dir/test.txt") failed, $(grep -c '^--- SKIP' "$dir/test.txt") skipped"
  grep -E -B1 '^--- SKIP|_test.go:[0-9]+: needs' "$dir/test.txt" | grep -E '^--- SKIP' | sed 's/^/  /'
  [ $rc = 0 ] || { grep -vE '^=== |^ok|no test files|^--- PASS' "$dir/test.txt" | head -30; echo "PostgreSQL $v: FAILED"; return 1; }
}

pids=() failed=0
for v in ${*:-14 15 16 17 18 19}; do one "$v" & pids+=($!); done
for p in "${pids[@]}"; do wait "$p" || failed=1; done
echo "output: $OUT"
exit $failed
