package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/evaluate"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// Counters, scans and sizes are measured on the server. Only the times are not: each
// round of calls stands for five minutes, so that a day passes in seconds.
func TestIntegration_fixOutcome(t *testing.T) {
	_, admin := fixtureDB(t, 140000, `CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int, note text)`,
		`INSERT INTO orders (customer_id, note) SELECT g % 5000, repeat('x', 100) FROM generate_series(1, 100000) g`, `VACUUM ANALYZE orders`)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	do := func(sql string) {
		t.Helper()
		if _, err := admin.SimpleQuery(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	do(`SET max_parallel_workers_per_gather = 0`)
	const read, write = `SELECT count(note) FROM orders WHERE customer_id = %d`, `INSERT INTO orders (customer_id, note) VALUES (%d, 'n')`
	texts := map[string]string{}
	counters := func() map[string]timeline.CounterRow {
		t.Helper()
		rows, err := admin.Query(ctx, `SELECT queryid::text, query, calls, total_exec_time, rows, shared_blks_hit, shared_blks_read, wal_bytes::bigint FROM pg_stat_statements
			WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database()) AND (query LIKE 'SELECT count(note)%' OR query LIKE 'INSERT INTO orders (customer_id, note) VALUES%')`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]timeline.CounterRow{}
		for rows.Next() {
			r, text := timeline.CounterRow{TopLevel: true}, ""
			if err := rows.Scan(&r.QueryID, &text, &r.Calls, &r.TotalMS, &r.Rows, &r.SharedHit, &r.SharedRead, &r.WALBytes); err != nil {
				t.Fatal(err)
			}
			out[r.QueryID], texts[r.QueryID] = r, text
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	measure := func(from time.Time) *outcome.Rows {
		t.Helper()
		out := &outcome.Rows{}
		was := counters()
		for i := range 11 {
			for n := range 12 {
				do(fmt.Sprintf(read, i*12+n))
				do(fmt.Sprintf(write, i*12+n))
			}
			now, x := counters(), outcome.Interval{At: from.Add(time.Duration(5*i) * time.Minute), StatementSeconds: ptr(300.0)}
			for id, r := range now {
				w := was[id]
				r.Calls, r.TotalMS, r.Rows, r.SharedHit, r.SharedRead, r.WALBytes = r.Calls-w.Calls, r.TotalMS-w.TotalMS, r.Rows-w.Rows, r.SharedHit-w.SharedHit, r.SharedRead-w.SharedRead, r.WALBytes-w.WALBytes
				x.Counters = append(x.Counters, r)
			}
			was = now
			out.Intervals = append(out.Intervals, x)
		}
		return out
	}
	applied := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	started, end := applied.Add(-3*24*time.Hour), applied.Add(time.Hour)
	measure(applied) // caches
	before := measure(applied.Add(-24*time.Hour + 5*time.Minute))
	judge := func(index, on string) *outcome.Report {
		t.Helper()
		do(`CREATE INDEX ` + index + ` ON orders (` + on + `)`)
		after := measure(applied.Add(5 * time.Minute))
		do(`SELECT pg_stat_force_next_flush()`)
		do(`SELECT pg_stat_clear_snapshot()`)
		reading := outcome.IndexReading{At: applied.Add(50 * time.Minute), Scans: new(int64), Bytes: new(int64)}
		if err := admin.QueryRow(ctx, `SELECT idx_scan, pg_relation_size(indexrelid) FROM pg_stat_user_indexes WHERE indexrelname = '`+index+`'`).Scan(reading.Scans, reading.Bytes); err != nil {
			t.Fatal(err)
		}
		q := outcome.Request{Now: end, Check: "1h", Kept: timeline.Kept{StartedAt: &started, LastEnd: &end}, Before: before, After: after, Index: []outcome.IndexReading{reading},
			Changes: &outcome.Changes{Watched: &timeline.Range{From: started, To: end}, Events: []outcome.Change{}},
			Fix:     outcome.Fix{ID: "fix_1", Kind: outcome.CreateIndex, Object: "public.orders." + index, Table: "public.orders", State: outcome.StateApplied, AppliedAt: &applied, AppliedSource: outcome.SourceUser}}
		for id, text := range texts {
			q.Statements = append(q.Statements, outcome.Statement{QueryID: id, Text: text})
			if text[0] == 'S' {
				q.Fix.QueryIDs = append(q.Fix.QueryIDs, id)
			}
		}
		input, err := json.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		a := evaluate.Do(evaluate.Request{SchemaVersion: evaluate.SchemaVersion, ID: "1", Kind: "fix_outcome", Input: input}, "test")
		if a.Error != nil {
			t.Fatal(a.Error)
		}
		r := a.Result.(*outcome.Report)
		for _, x := range r.Reasons {
			t.Logf("%s: %s %s", index, r.Verdict, x.Text)
		}
		if o := r.Observed; o.Index == nil || *o.Index.Bytes == 0 || len(o.Writes) != 1 || o.Writes[0].After.WALPerCall == nil || *o.Writes[0].After.WALPerCall <= *o.Writes[0].Before.WALPerCall {
			t.Errorf("%s: what the index costs is missing: %+v", index, r.Observed)
		}
		do(`DROP INDEX ` + index)
		return r
	}
	r := judge("useless", "note")
	// These are real times: on a busy machine they can vary too much for a verdict, and
	// the engine says so. Then both sides are measured again. No other verdict gets a second try.
	for range 2 {
		if r.Verdict == outcome.Inconclusive && *r.Observed.Index.Scans == 0 {
			before = measure(applied.Add(-24*time.Hour + 5*time.Minute))
			r = judge("useless", "note")
		}
	}
	if r.Verdict != outcome.NoChange || r.State != outcome.StateNotConfirmed || *r.Observed.Index.Scans != 0 {
		t.Errorf("a useless index: %s %s", r.Verdict, r.State)
	}
	if r := judge("useful", "customer_id"); r.Verdict != outcome.Confirmed || r.Credit != outcome.CreditOnly || r.State != outcome.StateConfirmed || *r.Observed.Index.Scans < 100 {
		t.Errorf("a useful index: %s %s", r.Verdict, r.Credit)
	}
}
