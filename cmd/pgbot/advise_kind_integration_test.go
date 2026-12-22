package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pggo"
)

func ptrAdvice(r *analysis.Report, rule, object string) *advice.Advice {
	for i, a := range r.Advice {
		if a.Rule == rule && strings.HasPrefix(a.Object, object) {
			return &r.Advice[i]
		}
	}
	return nil
}

func listed(r *analysis.Report) string {
	var b strings.Builder
	for _, a := range r.Advice {
		fmt.Fprintf(&b, "  %s %s q=%s [%s] %s\n", a.Rule, a.Object, a.QueryID, a.Basis, a.Title)
	}
	return b.String() + "  notes: " + strings.Join(r.Notes, " | ")
}

func adviseFixture(t *testing.T, dsn, kind, storePath string) *analysis.Report {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	r, err := adviseKind(ctx, dsn, adviseFlags{top: 15, minImprovement: 0.5, timeout: 80 * time.Second,
		deep: deepFlags{kind: kind, noStore: storePath == "", storePath: storePath, since: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func repeat(t *testing.T, c *pggo.Conn, n int, sql string, arg func(i int) any) {
	t.Helper()
	for i := range n {
		var args []any
		if arg != nil {
			args = append(args, arg(i))
		}
		if _, err := c.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

// One database with a real workload: what deserves an index gets one proposal,
// and everything that only looks suspicious stays quiet.
func TestIntegration_indexAdvisorOnRealWorkload(t *testing.T) {
	dsn, db := fixtureDB(t, 150000, `CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL, ref text NOT NULL,
			status text NOT NULL, region int NOT NULL, note text, CONSTRAINT orders_ref_key UNIQUE (ref))`,
		`INSERT INTO orders (customer_id, ref, status, region, note)
			SELECT 1+g%20000, 'r'||g, CASE WHEN g%1000=0 THEN 'open' ELSE 'done' END, g%50, repeat(md5(g::text),3) FROM generate_series(1,200000) g`,
		`CREATE INDEX orders_region ON orders(region)`,
		`CREATE INDEX orders_region_id ON orders(region, id)`,
		`CREATE INDEX orders_region_open ON orders(region) WHERE status = 'open'`,
		`CREATE INDEX orders_status ON orders(status)`, `CREATE INDEX orders_status_again ON orders(status)`,
		`CREATE TABLE tiny (id int, code text)`, `INSERT INTO tiny SELECT g, 'c'||g FROM generate_series(1,300) g`,
		`SELECT pg_stat_force_next_flush()`, `ANALYZE orders`, `ANALYZE tiny`, `SELECT pg_stat_statements_reset()`)
	repeat(t, db, 40, `SELECT id, status FROM orders WHERE customer_id = $1`, func(i int) any { return i + 1 })
	repeat(t, db, 60, `SELECT * FROM tiny WHERE code = $1`, func(i int) any { return fmt.Sprint("c", i) })
	repeat(t, db, 1, `SELECT count(*) FROM orders WHERE note = $1`, func(int) any { return "x" })
	repeat(t, db, 30, `UPDATE orders SET note = 'n' WHERE id = $1`, func(i int) any { return i + 1 })

	r := adviseFixture(t, dsn, "index", "")
	a := ptrAdvice(r, "index.missing", "public.orders(customer_id")
	if a == nil {
		t.Fatalf("the repeated selective lookup must get a proposal:\n%s", listed(r))
	}
	if a.Basis != advice.BasisWorkload || a.Confidence > 0.6 {
		t.Errorf("without hypopg this is a lead, not a validated index: %s %.2f", a.Basis, a.Confidence)
	}
	if !strings.HasPrefix(a.SQL, "CREATE INDEX CONCURRENTLY") || !strings.Contains(a.Rollback, "DROP INDEX") || len(a.Risks) == 0 {
		t.Errorf("incomplete proposal: %+v", a)
	}
	n := 0
	for _, a := range r.Advice {
		if a.Rule == "index.missing" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want one missing index (not the one-off query, not the tiny table), got %d:\n%s", n, listed(r))
	}
	if ptrAdvice(r, "index.duplicate", "public.orders_status") == nil || ptrAdvice(r, "index.overlapping", "public.orders_region") == nil {
		t.Errorf("the equal pair and the covered index must both be reported:\n%s", listed(r))
	}
	for _, name := range []string{"public.orders_region_open", "public.orders_ref_key", "public.orders_pkey"} {
		for _, rule := range []string{"index.duplicate", "index.overlapping", "index.unused", "index.low_use"} {
			if a := ptrAdvice(r, rule, name); a != nil {
				t.Errorf("%s must be left alone (partial or behind a constraint): %s", name, a.Title)
			}
		}
	}

	if risks := strings.Join(ptrAdvice(r, "index.missing", "public.orders").Risks, "\n"); !strings.Contains(risks, "every insert") {
		t.Errorf("a write-heavy table needs its upkeep cost stated: %s", risks)
	}
	if !strings.Contains(strings.Join(r.Notes, "\n"), "since the last statistics reset") {
		t.Errorf("a fresh counter must not be read as an unused index, and the report must say so: %v", r.Notes)
	}

	// The same workload with HypoPG: the planner answers instead of a guess.
	if _, err := db.Exec(context.Background(), `CREATE EXTENSION hypopg`); err != nil {
		t.Logf("no hypopg here; the planner-validated half is covered on another server")
		return
	}
	r = adviseFixture(t, dsn, "index", "")
	a = ptrAdvice(r, "index.missing", "public.orders(customer_id")
	if a == nil {
		t.Fatalf("no proposal with hypopg:\n%s", listed(r))
	}
	var version int
	if err := db.QueryRow(context.Background(), `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version >= 160000 && a.Basis != advice.BasisPlanner {
		t.Errorf("basis = %s, want planner_validated:\n%s", a.Basis, listed(r))
	}
}

// Three equal periods of real load. Between the second and third: one query
// loses its index, one gets an index and twice the calls, one waits for a lock,
// one stays as it was.
func TestIntegration_queryRegressions(t *testing.T) {
	dsn, db := fixtureDB(t, 0, `CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE a (id int, k int, pad text)`, `INSERT INTO a SELECT g, g%20000, repeat('x',80) FROM generate_series(1,200000) g`,
		`CREATE INDEX a_k ON a(k)`, `CREATE TABLE b (id int, k int, pad text)`, `INSERT INTO b SELECT * FROM a`,
		`CREATE TABLE l (id int PRIMARY KEY, v int)`, `INSERT INTO l VALUES (1,0)`,
		`ANALYZE a`, `ANALYZE b`, `SELECT pg_stat_statements_reset()`)
	ctx := context.Background()
	holder, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	k := func(i int) any { return i * 7 }
	load := func(doubleB, locked bool) {
		repeat(t, db, 60, `SELECT count(pad) FROM a WHERE k = $1`, k)
		nb := 40
		if doubleB {
			nb = 80
		}
		repeat(t, db, nb, `SELECT max(pad) FROM b WHERE k = $1`, k)
		// The control sleeps: work for the CPU takes longer when the machine is busy.
		repeat(t, db, 200, `SELECT pg_sleep(0.004) WHERE $1::int IS NOT NULL`, k)
		for i := range 25 {
			released := make(chan error, 1)
			if locked {
				if _, err := holder.Exec(ctx, `BEGIN`); err != nil {
					t.Fatal(err)
				}
				repeat(t, holder, 1, `UPDATE l SET v = v + 0 WHERE id = 1`, nil)
				go func() { time.Sleep(20 * time.Millisecond); _, err := holder.Exec(ctx, `COMMIT`); released <- err }()
			} else {
				released <- nil
			}
			repeat(t, db, 1, `UPDATE l SET v = $1 WHERE id = 1`, func(int) any { return i })
			if err := <-released; err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	path := filepath.Join(t.TempDir(), "s.db")
	adviseFixture(t, dsn, "query", path)
	load(false, false)
	adviseFixture(t, dsn, "query", path)
	repeat(t, db, 1, `DROP INDEX a_k`, nil)
	repeat(t, db, 1, `CREATE INDEX b_k ON b(k)`, nil)
	load(true, true)
	r := adviseFixture(t, dsn, "query", path)

	if r.Comparison == nil || r.Comparison.Unavailable != "" {
		t.Fatalf("no comparison: %+v", r.Comparison)
	}
	find := func(sub string) analysis.QueryChange {
		for _, c := range r.Comparison.Changes {
			if strings.Contains(c.Text, sub) {
				return c
			}
		}
		return analysis.QueryChange{}
	}
	if c := find("FROM a WHERE"); c.Kind != analysis.ChangeSlower || c.LatencyMS <= 0 || c.Current == nil || c.Current.Calls != 60 {
		t.Errorf("lost index: %+v", c)
	}
	if c := find("FROM b WHERE"); c.Kind != analysis.ChangeFaster {
		t.Errorf("faster query at doubled volume must not look like a regression: %+v", c)
	}
	if c := find("pg_sleep"); c.Kind != "" && c.Kind != analysis.ChangeNone {
		t.Errorf("control moved: %+v (base %+v cur %+v)", c, c.Baseline, c.Current)
	}
	if c := find("UPDATE l"); c.Kind != analysis.ChangeSlower {
		t.Errorf("lock-driven regression: %+v", c)
	}
	var slower []string
	for _, a := range r.Advice {
		if a.Rule == "query.slower_per_call" {
			slower = append(slower, a.Title)
		}
		if strings.Contains(strings.ToLower(a.Title), "p95") {
			t.Errorf("pg_stat_statements has no percentiles: %s", a.Title)
		}
	}
	if len(slower) != 2 {
		t.Errorf("want exactly the two real regressions, got:\n%s", listed(r))
	}
	for _, a := range r.Advice {
		if r.States[a.ID] == "" {
			t.Errorf("no lifecycle state for %s", a.ID)
		}
	}
}

func TestIntegration_vacuumAdvisor(t *testing.T) {
	dsn, db := fixtureDB(t, 150000,
		`CREATE TABLE churn (id int, v int)`, `INSERT INTO churn SELECT g, 0 FROM generate_series(1,100000) g`,
		`CREATE TABLE patient (id int, v int) WITH (autovacuum_vacuum_scale_factor = 5)`, `INSERT INTO patient SELECT g, 0 FROM generate_series(1,100000) g`,
		`CREATE TABLE off (id int, v int) WITH (autovacuum_enabled = false)`, `INSERT INTO off SELECT g, 0 FROM generate_series(1,100000) g`,
		// Report the inserts before VACUUM resets the counter they feed.
		`SELECT pg_stat_force_next_flush()`, `VACUUM ANALYZE churn`, `VACUUM ANALYZE patient`, `VACUUM ANALYZE off`)
	ctx := context.Background()
	old, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	repeat(t, old, 1, `BEGIN ISOLATION LEVEL REPEATABLE READ`, nil)
	repeat(t, old, 1, `SELECT count(*) FROM churn`, nil)
	for _, tbl := range []string{"churn", "patient", "off"} {
		repeat(t, db, 2, `UPDATE `+tbl+` SET v = v + 1`, nil)
	}
	// 120k transaction ids, so the old snapshot is really far behind.
	repeat(t, db, 1, `DO $$ BEGIN FOR i IN 1..120000 LOOP BEGIN PERFORM txid_current(); INSERT INTO off VALUES (0,0); EXCEPTION WHEN division_by_zero THEN NULL; END; END LOOP; END $$`, nil)
	repeat(t, db, 1, `SELECT pg_stat_force_next_flush()`, nil)
	time.Sleep(200 * time.Millisecond)

	r := adviseFixture(t, dsn, "vacuum", "")
	if ptrAdvice(r, "vacuum.autovacuum_disabled", "public.off") == nil {
		t.Errorf("disabled table missing:\n%s", listed(r))
	}
	if ptrAdvice(r, "vacuum.overdue", "public.churn") == nil && ptrAdvice(r, "vacuum.horizon_blocked", "") == nil {
		t.Errorf("200%% dead rows went unnoticed:\n%s", listed(r))
	}
	if a := ptrAdvice(r, "vacuum.overdue", "public.patient"); a != nil {
		t.Errorf("the table's own setting allows five times its size in dead rows: %+v", a)
	}
	h := ptrAdvice(r, "vacuum.horizon_blocked", "")
	if h == nil {
		t.Fatalf("the open snapshot holds everything back and was not named:\n%s", listed(r))
	}
	if strings.Contains(strings.ToLower(h.Title), "bloat") {
		t.Errorf("dead tuples are not bloat: %s", h.Title)
	}
}

// Through the real store: the foreign key advice is folded into the wider index
// and returns once that one is dismissed.
func TestIntegration_foreignKeyAdviceReturnsAfterDismissal(t *testing.T) {
	dsn, db := fixtureDB(t, 150000, `CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE customers (id int PRIMARY KEY)`, `INSERT INTO customers SELECT generate_series(1,20000)`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL CONSTRAINT orders_customer REFERENCES customers, created_at timestamptz NOT NULL, note text)`,
		`INSERT INTO orders (customer_id, created_at, note) SELECT 1+g%20000, now() - g * interval '1 minute', repeat(md5(g::text),3) FROM generate_series(1,200000) g`,
		`SELECT pg_stat_force_next_flush()`, `ANALYZE orders`, `ANALYZE customers`, `SELECT pg_stat_statements_reset()`)
	repeat(t, db, 40, `SELECT id FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT 20`, func(i int) any { return i + 1 })
	path := filepath.Join(t.TempDir(), "s.db")
	r := adviseFixture(t, dsn, "index", path)
	wide := ptrAdvice(r, "index.missing", "public.orders(customer_id")
	if wide == nil || ptrAdvice(r, "index.foreign_key", "public.orders") != nil {
		t.Fatalf("want only the wider index:\n%s", listed(r))
	}
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAdviceState("", wide.ID, advice.StateDismissed, "too many writes", time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	r = adviseFixture(t, dsn, "index", path)
	if ptrAdvice(r, "index.foreign_key", "public.orders(customer_id)") == nil || r.States[wide.ID] != advice.StateDismissed {
		t.Errorf("the foreign key advice did not come back (wider one is %q):\n%s", r.States[wide.ID], listed(r))
	}
}
