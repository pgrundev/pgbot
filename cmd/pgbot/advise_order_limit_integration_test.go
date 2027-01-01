package main

import (
	"context"
	"testing"
	"time"
)

// A selective filter with ORDER BY … LIMIT on a table that has an index on the
// sort column: the generic plan walks that index backwards and filters, so there
// is no Seq Scan to read. This used to report no candidates at all.
func TestIntegration_adviseFindsIndexBehindOrderByLimit(t *testing.T) {
	dsn, admin := fixtureDB(t, 160000,
		`CREATE EXTENSION pg_stat_statements`, `CREATE EXTENSION hypopg`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL,
			status text NOT NULL, total_cents int NOT NULL, created_at timestamptz NOT NULL, note text)`,
		`INSERT INTO orders (customer_id, status, total_cents, created_at, note)
			SELECT 1+(random()*19999)::int, (ARRAY['new','paid','shipped','cancelled'])[1+g%4], (random()*50000)::int,
			       timestamptz '2026-01-01' + g * interval '40 seconds', repeat(md5(g::text), 3)
			FROM generate_series(1,300000) g`,
		`CREATE INDEX orders_created ON orders(created_at)`,
		`CREATE INDEX orders_status_created ON orders(status, created_at)`,
		// Report the inserts before ANALYZE resets the counter they feed.
		`SELECT pg_stat_force_next_flush()`, `ANALYZE orders`, `SELECT pg_stat_statements_reset()`)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for i := range 20 {
		if _, err := admin.Exec(ctx, `SELECT id, total_cents, created_at FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT 20`, i+1); err != nil {
			t.Fatal(err)
		}
	}
	res, err := adviseRun(ctx, dsn, 15, 0.5)
	if err != nil || res.Reason != "" {
		t.Fatalf("advise: %v %s", err, res.Reason)
	}
	if res.Stats.QueriesConsidered != 1 { // pg_stat_statements_reset() is filtered by name
		t.Errorf("considered %d statements, want only the application's one", res.Stats.QueriesConsidered)
	}
	if len(res.Recs) != 1 {
		t.Fatalf("want one recommendation, got %+v (stats %+v)", res.Recs, res.Stats)
	}
	switch got := res.Recs[0]; got.IndexDDL {
	case "CREATE INDEX ON public.orders (customer_id)", "CREATE INDEX ON public.orders (customer_id, created_at DESC)":
		if got.CostAfter >= got.CostBefore/2 {
			t.Errorf("weak improvement: %+v", got)
		}
	default:
		t.Errorf("unexpected index %q", got.IndexDDL)
	}
}
