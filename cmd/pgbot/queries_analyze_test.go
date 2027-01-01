package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pggo"
)

func analyzeCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newQueriesCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SilenceUsage = true
	cmd.SetArgs(append([]string{"postgres://fixture/app", "--no-color"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

// The command and the MCP tool give the same document.
func TestQueriesAnalyze_sameOverMCP(t *testing.T) {
	share := 0.83
	doc := &analysis.TopReport{SchemaVersion: analysis.TopVersion, Available: true, Headline: "The top 1 queries take 83% <&> of it.", CoveredShare: &share,
		Queries: []analysis.TopQuery{{Rank: 1, QueryID: "7", Query: "SELECT 1", Fix: analysis.FixStep{Result: analysis.FixNothing, Comment: "Nothing."}}}}
	fail := error(nil)
	prev := analyzeQueries
	analyzeQueries = func(context.Context, string, inspectFlags) (*analysis.TopReport, error) { return doc, fail }
	t.Cleanup(func() { analyzeQueries = prev })

	cli, err := analyzeCmd(t, "--analyze", "--json")
	if err != nil {
		t.Fatal(err)
	}
	tool := ""
	for _, x := range pgbotTools() {
		if x.Name == "analyze_queries" {
			if tool, err = x.Handler(context.Background(), json.RawMessage(`{"connection_string":"postgres://fixture/app"}`)); err != nil {
				t.Fatal(err)
			}
		}
	}
	var a, b any
	if json.Unmarshal([]byte(cli), &a) != nil || json.Unmarshal([]byte(tool), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Errorf("CLI:\n%s\nMCP:\n%s", cli, tool)
	}
	text, err := analyzeCmd(t, "--analyze")
	if err != nil || !strings.HasPrefix(text, doc.Headline) {
		t.Errorf("the headline comes first: %v\n%s", err, text)
	}
	for _, args := range [][]string{{"--json"}, {"--history", "x"}, {"--analyze", "--by-calls"}} {
		var usage usageError
		if _, err := analyzeCmd(t, args...); !errors.As(err, &usage) {
			t.Errorf("%v: want a usage error, got %v", args, err)
		}
	}
	if fail = errors.New("synthetic"); true {
		if _, err := analyzeCmd(t, "--analyze"); !errors.Is(err, fail) {
			t.Errorf("%v", err)
		}
	}
}

func analyzeLive(t *testing.T, dsn string) *analysis.TopReport {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := analyzeTopQueries(ctx, dsn, inspectFlags{timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func queryLike(t *testing.T, r *analysis.TopReport, text string) analysis.TopQuery {
	t.Helper()
	for _, q := range r.Queries {
		if strings.Contains(q.Query, text) {
			return q
		}
	}
	t.Fatalf("%q is not among the top queries: %+v", text, r.Queries)
	return analysis.TopQuery{}
}

// during runs sql over and over on its own connection until the test is done with fn.
func during(t *testing.T, dsn, sql string, fn func()) {
	t.Helper()
	c, err := pggo.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer c.Close()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				if _, err := c.Exec(context.Background(), sql, i%1000); err != nil {
					return
				}
			}
		}
	}()
	defer func() { close(stop); <-done }()
	fn()
}

func TestIntegration_queriesAnalyze(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // no history, no stored plans
	tables := []string{`CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE orders (id int PRIMARY KEY, customer_id int, v int, pad text)`,
		`INSERT INTO orders SELECT g, g%10000, 0, repeat('x',200) FROM generate_series(1,200000) g`,
		`SELECT pg_stat_force_next_flush()`, `VACUUM ANALYZE orders`, `SELECT pg_stat_statements_reset(0, (SELECT oid FROM pg_database WHERE datname = current_database()), 0)`}

	t.Run("missing index", func(t *testing.T) {
		t.Parallel()
		dsn, db := fixtureDB(t, 140000, tables...)
		const sql = `SELECT pad FROM orders WHERE customer_id = $1`
		repeat(t, db, 30, sql, func(i int) any { return i })
		hypo := false
		if _, err := db.Exec(context.Background(), `CREATE EXTENSION hypopg`); err == nil {
			hypo = true
		}
		var version int
		if err := db.QueryRow(context.Background(), `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		during(t, dsn, sql, func() {
			q := queryLike(t, analyzeLive(t, dsn), "customer_id")
			if q.Rank != 1 || q.Load.Share == nil || *q.Load.Share < 0.5 {
				t.Errorf("load %+v", q.Load)
			}
			if q.Waits.Source != analysis.WaitsLive || !q.Waits.Enough || len(q.Waits.Classes) == 0 {
				t.Errorf("waits %+v", q.Waits)
			}
			if q.Fix.Result != analysis.FixFound || !strings.Contains(q.Fix.Advice[0].SQL, "customer_id") {
				t.Errorf("fix %+v", q.Fix)
			}
			switch {
			case version < 160000:
				if !strings.Contains(q.Plan.Unavailable, "version 16") {
					t.Errorf("why there is no plan: %+v", q.Plan)
				}
			case q.Plan.Table != "public.orders" || q.Plan.RowsRead == nil || *q.Plan.RowsRead < 150000 || *q.Plan.RowsOut > 1000 || q.Plan.TableBytes == nil || q.Plan.Measured:
				t.Errorf("plan %+v", q.Plan)
			case hypo && len(q.Fix.NotChecked) > 0:
				t.Errorf("the planner was asked: %v", q.Fix.NotChecked)
			}
		})
		// pgbot's own EXPLAINs are marked, so they never rank as the application's.
		// The statistics are the server's: only this test's database counts.
		rows, err := db.Query(context.Background(), `SELECT query FROM pg_stat_statements WHERE query ILIKE 'explain%' AND dbid = (SELECT oid FROM pg_database WHERE datname = current_database())`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var q string
			if err := rows.Scan(&q); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(q, "/* pgbot:") {
				t.Errorf("an unmarked EXPLAIN reached pg_stat_statements: %q", q)
			}
		}
	})

	// The holder blocks a second session, and that one the query: only the holder is the root.
	t.Run("blocked", func(t *testing.T) {
		t.Parallel()
		dsn, db := fixtureDB(t, 140000, tables...)
		ctx := context.Background()
		const sql = `UPDATE orders SET v = v + 1 WHERE id = $1`
		repeat(t, db, 30, sql, func(int) any { return 1 })
		connect := func() *pggo.Conn {
			c, err := pggo.Connect(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
		holder, middle, victim := connect(), connect(), connect()
		var pid int
		for _, err := range []error{holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid), second(holder.Exec(ctx, `BEGIN`)),
			second(holder.Exec(ctx, `UPDATE orders SET v = 0 WHERE id = 1`)), second(middle.Exec(ctx, `BEGIN`)), second(middle.Exec(ctx, `UPDATE orders SET v = 0 WHERE id = 2`))} {
			if err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 2)
		go func() { done <- second(middle.Exec(ctx, `UPDATE orders SET v = 9 WHERE id = 1 AND v >= 0`)) }()
		go func() { done <- second(victim.Exec(ctx, sql, 2)) }()
		time.Sleep(300 * time.Millisecond)
		q := queryLike(t, analyzeLive(t, dsn), "v = v +")
		if err := second(holder.Exec(ctx, `ROLLBACK`)); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if err := second(middle.Exec(ctx, `ROLLBACK`)); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if b := q.Fix.Blocker; q.Fix.Result != analysis.FixBlocked || b == nil || b.PID != pid || b.State != "idle in transaction" || len(q.Fix.Advice) != 0 {
			t.Errorf("want root %d: %+v %+v", pid, q.Fix, b)
		}
		if q.Waits.Classes[0].Class != "Lock" || !strings.Contains(q.Plan.Unavailable, "plain SELECT") {
			t.Errorf("waits %+v plan %+v", q.Waits, q.Plan)
		}
	})

	// Fast and indexed, and not running while pgbot looks. Its call count also
	// shows that analyzing a query does not run it.
	t.Run("healthy, not running", func(t *testing.T) {
		t.Parallel()
		dsn, db := fixtureDB(t, 160000, tables...)
		repeat(t, db, 50, `SELECT pad FROM orders WHERE id = $1`, func(i int) any { return i })
		if _, err := db.Exec(context.Background(), `CREATE EXTENSION hypopg`); err != nil {
			t.Skip("hypopg is not installed on this server")
		}
		analyzeLive(t, dsn)
		q := queryLike(t, analyzeLive(t, dsn), "WHERE id =")
		if q.Load.Calls != 50 {
			t.Errorf("the query was run by its analysis: %d calls", q.Load.Calls)
		}
		if q.Waits.Enough || q.Waits.Samples != 0 || !strings.Contains(q.Waits.Comment, "not running") {
			t.Errorf("waits %+v", q.Waits)
		}
		if q.Plan.Comment != "It finds its rows through an index." || q.Fix.Result != analysis.FixNothing || len(q.Fix.NotChecked) != 0 {
			t.Errorf("plan %+v fix %+v", q.Plan, q.Fix)
		}
	})

	t.Run("no pg_stat_statements", func(t *testing.T) {
		t.Parallel()
		dsn, _ := fixtureDB(t, 0)
		r := analyzeLive(t, dsn)
		if r.Available || !strings.Contains(r.Reason, "pg_stat_statements") || len(r.Queries) != 0 {
			t.Errorf("%+v", r)
		}
	})
}

func second[T any](_ T, err error) error { return err }
