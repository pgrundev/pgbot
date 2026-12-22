package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/plan"
)

// securityDB creates a database of its own and returns its DSN and a connection.
func securityDB(t *testing.T, stmts ...string) (context.Context, string, *pggo.Conn) {
	t.Helper()
	super := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if super == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run the security regression tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	admin, err := pggo.Connect(ctx, super)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("pgbot_sec_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	dsn := swapDatabase(t, super, name)
	db, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		if _, err := admin.Exec(context.Background(), `DROP DATABASE `+name+` WITH (FORCE)`); err != nil {
			t.Errorf("drop the fixture: %v", err)
		}
		_ = admin.Close()
		cancel()
	})
	for _, s := range stmts {
		if _, err := db.Exec(ctx, s); err != nil {
			if strings.Contains(err.Error(), "is not available") || strings.Contains(err.Error(), "extension control file") {
				t.Skipf("%s: %v", s, err)
			}
			t.Fatalf("%s: %v", s, err)
		}
	}
	return ctx, dsn, db
}

func planningFunctions() []string {
	f := func(name, volatility string) string {
		return `CREATE FUNCTION ` + name + `(int) RETURNS int LANGUAGE plpgsql ` + volatility + ` AS $$BEGIN RAISE EXCEPTION 'FUNCTION RAN'; END$$`
	}
	return []string{`CREATE TABLE t AS SELECT g AS id FROM generate_series(1,1000) g`, f("loud", "IMMUTABLE"), f("loud_stable", "STABLE"), f("loud_volatile", "VOLATILE")}
}

func TestIntegration_planningRunsNoUserFunction(t *testing.T) {
	ctx, dsn, _ := securityDB(t, planningFunctions()...)
	target, err := conn.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	// The premise: plan-only EXPLAIN does run it.
	err = target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		_, err := tx.Conn().SimpleQuery(ctx, `EXPLAIN SELECT id FROM t WHERE id = loud(5)`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "FUNCTION RAN") {
		t.Fatalf("the server no longer runs the function while planning: %v", err)
	}
	for query, refused := range map[string]string{
		`SELECT id FROM t WHERE id = loud(5)`:             "public.loud",
		`SELECT id FROM t WHERE id = public."loud"(5)`:    "public.loud",
		`SELECT id FROM t WHERE id = loud_stable(5)`:      "public.loud_stable",
		`SELECT id FROM t WHERE id = loud/* ( */(abs(5))`: "public.loud",
		`SELECT id FROM t WHERE loud(id) = 1`:             "",
		`SELECT id FROM t WHERE id = loud_volatile(5)`:    "",
		`SELECT id FROM t WHERE id = abs(-5)`:             "",
	} {
		_, _, err := plan.Fetch(ctx, target, query)
		var runs *advisor.RunsFunctionError
		if got := errors.As(err, &runs); got != (refused != "") || got && runs.Name != refused || !got && err != nil {
			t.Errorf("%s: %v, want a refusal for %q", query, err, refused)
		}
	}
	args, _ := json.Marshal(map[string]string{"connection_string": dsn, "query": `SELECT id FROM t WHERE id = loud(5)`})
	if _, err := explainPlanTool(ctx, args); err == nil || strings.Contains(err.Error(), "FUNCTION RAN") || !strings.Contains(err.Error(), "public.loud") {
		t.Errorf("explain_plan: %v", err)
	}
}

func TestIntegration_adviseNamesWhatItRefused(t *testing.T) {
	ctx, dsn, db := securityDB(t, append(planningFunctions(), `CREATE EXTENSION pg_stat_statements`, `CREATE EXTENSION hypopg`,
		`CREATE FUNCTION tenant() RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT 1'`)...)
	for range 3 {
		if _, err := db.Exec(ctx, `SELECT id FROM t WHERE id = tenant()`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(ctx, `CREATE OR REPLACE FUNCTION tenant() RETURNS int LANGUAGE plpgsql IMMUTABLE AS $$BEGIN RAISE EXCEPTION 'FUNCTION RAN'; END$$`); err != nil {
		t.Fatal(err)
	}
	res, err := adviseRun(ctx, dsn, 50, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != "" {
		t.Skip(res.Reason) // PostgreSQL 15 and older
	}
	if !strings.Contains(strings.Join(res.Stats.Refused, " "), "public.tenant") {
		t.Errorf("refused %q", res.Stats.Refused)
	}
	var out strings.Builder
	cmd := newAdviseCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--no-color", "--top", "50", dsn})
	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "public.tenant") || strings.Contains(out.String(), "good sign") {
		t.Errorf("%v\n%s", err, out.String())
	}
}

// What a user sees of another session, from the built program.
func TestIntegration_activityMasksOddQuotes(t *testing.T) {
	ctx, dsn, db := securityDB(t)
	bin := filepath.Join(t.TempDir(), "pgbot")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.Exec(ctx, `SELECT pg_sleep(6) AS "it's", 'CANARY_VALUE' AS v`)
		done <- err
	}()
	time.Sleep(time.Second)
	out, err := exec.CommandContext(ctx, bin, "activity", dsn).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "pg_sleep") || strings.Contains(string(out), "CANARY") {
		t.Errorf("%v\n%s", err, out)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
