package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/plan"
)

// The planner evaluates IMMUTABLE functions with constant arguments, and STABLE
// ones to estimate rows. This shows that it happens, what stops the function
// then, and that PGBot does not let it come to that.
func TestIntegration_planningRunsNoUserFunction(t *testing.T) {
	const ran = "FUNCTION RAN"
	body := func(name, volatility, do string) string {
		return `CREATE FUNCTION ` + name + ` RETURNS int LANGUAGE plpgsql ` + volatility + ` AS $$BEGIN ` + do + ` RETURN 1; END$$`
	}
	dsn, admin := fixtureDB(t, 160000,
		`CREATE EXTENSION pg_stat_statements`, `CREATE EXTENSION hypopg`,
		`CREATE TABLE t AS SELECT g AS id FROM generate_series(1,1000) g`, `CREATE SEQUENCE s`,
		body("tenant()", "IMMUTABLE", ``), body("writes(int)", "IMMUTABLE", `PERFORM nextval('s');`),
		body("sleeps(int)", "IMMUTABLE", `PERFORM pg_sleep(30);`),
		body("loud(int)", "IMMUTABLE", `RAISE EXCEPTION '`+ran+`';`), body("loud_stable(int)", "STABLE", `RAISE EXCEPTION '`+ran+`';`),
		body("volatile_one(int)", "VOLATILE", `RAISE EXCEPTION '`+ran+`';`),
		`SELECT pg_stat_force_next_flush()`, `ANALYZE t`, `SELECT pg_stat_statements_reset()`)
	ctx := context.Background()
	repeat(t, admin, 3, `SELECT id FROM t WHERE id = tenant()`, nil)
	if _, err := admin.Exec(ctx, `CREATE OR REPLACE FUNCTION tenant() RETURNS int LANGUAGE plpgsql IMMUTABLE AS $$BEGIN RAISE EXCEPTION '`+ran+`'; END$$`); err != nil {
		t.Fatal(err)
	}

	target, err := conn.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	// Without the refusal: PostgreSQL runs them, inside the session's limits.
	for query, code := range map[string]string{
		"SELECT id FROM t WHERE id = loud(5)":        "P0001",
		"SELECT id FROM t WHERE id = loud_stable(5)": "P0001",
		"SELECT id FROM t WHERE id = tenant()":       "P0001",
		"SELECT id FROM t WHERE id = writes(5)":      "25006", // read-only transaction
		"SELECT id FROM t WHERE id = sleeps(5)":      "57014", // statement_timeout
		"SELECT id FROM t WHERE id = loud($1)":       "",
		"SELECT id FROM t WHERE loud(id) = 1":        "",
	} {
		err := target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
			var limit string
			if err := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout')`).Scan(&limit); err != nil || limit != "15s" {
				t.Errorf("statement_timeout is %q, %v", limit, err)
			}
			if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '300ms'`); err != nil {
				return err
			}
			_, err := tx.Conn().SimpleQuery(ctx, "EXPLAIN (GENERIC_PLAN) "+query)
			return err
		})
		var pg *pggo.PgError
		if got := errors.As(err, &pg); got != (code != "") || got && pg.Code != code {
			t.Errorf("%s: %v, want SQLSTATE %q", query, err, code)
		}
	}

	// With it.
	for query, refused := range map[string]string{
		"SELECT id FROM t WHERE id = loud(5)":            "public.loud",
		"SELECT id FROM t WHERE id = public.\"loud\"(5)": "public.loud",
		"SELECT id FROM t WHERE id = loud_stable(5)":     "public.loud_stable",
		"SELECT id FROM t WHERE id = tenant()":           "public.tenant",
		"SELECT id FROM t WHERE id = loud($1)":           "",
		"SELECT id FROM t WHERE loud(id) = 1":            "",
		"SELECT id FROM t WHERE id = volatile_one(5)":    "", // planning leaves it alone
		"SELECT id FROM t WHERE id = abs(-5)":            "",
	} {
		_, _, err := plan.Fetch(ctx, target, query)
		var runs *advisor.RunsFunctionError
		if got := errors.As(err, &runs); got != (refused != "") || got && runs.Name != refused || !got && err != nil {
			t.Errorf("%s: %v, want a refusal for %q", query, err, refused)
		}
	}

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newAdviseCmd()
		cmd.SetOut(&out)
		cmd.SetArgs(append(args, dsn))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if text := strings.Join(strings.Fields(run("--no-color")), " "); !strings.Contains(text, "would run the function public.tenant") || strings.Contains(text, "good sign") {
		t.Errorf("the reason is missing:\n%s", text)
	}
	var got advisor.Report
	if err := json.Unmarshal([]byte(run("--json")), &got); err != nil || got.NotPlanned == nil || got.NotPlanned.Queries != 1 ||
		strings.Contains(strings.Join(got.NotPlanned.Reasons, " "), "P0001") {
		t.Errorf("%v %+v", err, got.NotPlanned)
	}
}

// `sql explain` plans on every version, so its refusal is shown on every version,
// without an extension.
func TestIntegration_sqlExplainRunsNoUserFunction(t *testing.T) {
	dsn, _ := fixtureDB(t, 140000, `CREATE TABLE t AS SELECT g AS id FROM generate_series(1,100) g`, `CREATE SEQUENCE s`,
		`CREATE FUNCTION counted(int) RETURNS int LANGUAGE plpgsql IMMUTABLE AS $$BEGIN RAISE EXCEPTION 'FUNCTION RAN'; END$$`,
		`CREATE FUNCTION counted_stable(int) RETURNS int LANGUAGE plpgsql STABLE AS $$BEGIN RAISE EXCEPTION 'FUNCTION RAN'; END$$`)
	ctx := context.Background()
	target, err := conn.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	for query, refused := range map[string]string{
		"SELECT id FROM t WHERE id = counted(5)":            "public.counted",
		"SELECT id FROM t WHERE id = public.\"counted\"(5)": "public.counted",
		"SELECT id FROM t WHERE id = counted_stable(5)":     "public.counted_stable",
		"SELECT id FROM t WHERE counted(id) = 1":            "",
		"SELECT id FROM t WHERE id = abs(-5)":               "",
	} {
		_, _, err := plan.Fetch(ctx, target, query)
		var runs *advisor.RunsFunctionError
		if got := errors.As(err, &runs); got != (refused != "") || got && runs.Name != refused || !got && err != nil {
			t.Errorf("%s: %v, want a refusal for %q", query, err, refused)
		}
	}
}
