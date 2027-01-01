package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// counted is five minutes of one statement, with an inspection when scans is not
// negative.
func counted(at time.Time, ms float64, blocks, scans int64) sampler.Envelope {
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: fmt.Sprint(at.Unix()), Epoch: "e", CollectorID: "c", Target: telemetry.Target{Fingerprint: "t1", Database: "app"}, Start: at, End: at.Add(5 * time.Minute),
		Coverage: telemetry.Coverage{WallSeconds: 300, CoveredSeconds: 300, Polls: 30},
		Queries:  []telemetry.QueryDelta{{QueryID: "7", TopLevel: true, Text: "SELECT * FROM orders WHERE customer_id = $1", Calls: 300, TotalMS: 300 * ms, Rows: 300, SharedHit: 300 * blocks}},
		Metrics:  []telemetry.Metric{{Name: "pg_statement_calls", Kind: telemetry.KindDelta, Unit: "calls", At: at.Add(5 * time.Minute), IntervalSeconds: 300, Value: 300}}}
	if scans >= 0 {
		b.Snapshot = json.RawMessage(fmt.Sprintf(`{"collected_at":%q,"findings":[],"indexes":{"exactness":"scraped","catalog":[{"schema":"public","table":"orders","index":"orders_customer_idx","scans":%d,"bytes":8192}]}}`,
			at.Add(time.Minute).Format(time.RFC3339), scans))
	}
	return sampler.Envelope{Batch: b}
}

func TestFixesAreJudgedAndReopened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	s, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var log []string
	applied := time.Now().UTC().Truncate(5 * time.Minute).Add(-25 * time.Hour)
	watched := func(_ string, from, to time.Time) (*outcome.Changes, error) {
		return &outcome.Changes{Watched: &timeline.Range{From: from, To: to}, Events: []outcome.Change{{Kind: "config.changed", Object: "work_mem", After: applied.Add(10 * time.Minute), Before: applied.Add(40 * time.Minute)}}}, nil
	}
	w := &Watcher{History: s, Changes: watched, Logf: func(f string, a ...any) {
		if line := fmt.Sprintf(f, a...); strings.HasPrefix(line, "fix") {
			log = append(log, line)
		}
	}}
	put := func(e sampler.Envelope) {
		t.Helper()
		if err := s.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		if err := w.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	put(counted(applied.Add(-26*time.Hour), 40, 4000, -1))
	fix := outcome.Fix{ID: "fix_1", Kind: outcome.CreateIndex, Object: "public.orders_customer_idx", QueryIDs: []string{"7"}, State: outcome.StateApplied, AppliedAt: &applied, AppliedSource: outcome.SourceCI}
	if err := s.AddFix("t1", fix); err != nil {
		t.Fatal(err)
	}
	for i := -300; i < 290; i++ {
		at := applied.Add(time.Duration(i) * 5 * time.Minute)
		switch {
		case i < 0:
			put(counted(at, 40, 4000, -1))
		case i == 6:
			put(counted(at, 1, 10, 500))
		case i == 20: // as after a restart
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if s, err = history.Open(path, history.Limits{}); err != nil {
				t.Fatal(err)
			}
			w.History = s
			put(counted(at, 1, 10, 900))
		case i < 150:
			put(counted(at, 1, 10, -1))
		default: // the problem is back
			put(counted(at, 40, 4000, -1))
		}
	}
	if len(log) != 2 || !strings.HasPrefix(log[0], "fix fix_1 [confirmed] after 1h: confirmed: 40.0 ms per call before, 1.0 ms after") || !strings.HasPrefix(log[1], "fix fix_1 [reopened] after 24h: no_change") {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
	f, err := s.Fix("t1", "fix_1")
	if err != nil {
		t.Fatal(err)
	}
	if f.State != outcome.StateReopened || f.Table != "public.orders" || len(f.Checks) != 2 {
		t.Fatalf("%+v", f)
	}
	r := f.Checks[0].Report
	if r.Credit != outcome.CreditShared || len(r.Observed.Changes) != 1 || *r.Observed.Index.Scans != 500 || *r.Observed.Index.Bytes != 8192 || r.Observed.Before.Ratio != 1 || !r.Observed.SameTime {
		t.Errorf("%+v", r.Observed)
	}

	// Marked again at the same moment, nothing is judged twice; at another one, all is.
	same := func(at time.Time) func(*history.Fix) error {
		return func(f *history.Fix) error { f.State, f.AppliedAt = outcome.StateApplied, &at; return nil }
	}
	if f, err = s.ChangeFix("t1", "fix_1", same(applied)); err != nil || f.State != outcome.StateReopened {
		t.Errorf("%+v %v", f, err)
	}
	if _, err = s.ChangeFix("t1", "fix_1", same(applied.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if f, err = s.Fix("t1", "fix_1"); err != nil || f.State != outcome.StateApplied || len(f.Checks) != 0 || f.Verdict != "" {
		t.Errorf("%+v %v", f, err)
	}
	// A judgement of what is not true any more is not kept.
	old := *f
	old.UpdatedAt = old.UpdatedAt.Add(-time.Second)
	if kept, err := s.SaveCheck("t1", &old, applied, r); kept || err != nil {
		t.Errorf("%v %v", kept, err)
	}
	if _, err := s.ChangeFix("t1", "fix_2", same(applied)); err != history.ErrNoFix {
		t.Error(err)
	}
}

func TestProposedFixIsMarkedFromAnEvent(t *testing.T) {
	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	now := time.Now().UTC().Truncate(time.Second)
	var log []string
	w := &Watcher{History: s, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) },
		Changes: func(string, time.Time, time.Time) (*outcome.Changes, error) {
			return &outcome.Changes{Events: []outcome.Change{{Kind: "schema.index_created", Object: "public.orders.orders_customer_idx", After: now.Add(-20 * time.Minute), Before: now.Add(5 * time.Minute)}}}, nil
		}}
	for i, scans := range []int64{-1, -1, 3} {
		e := counted(now.Add(time.Duration(5*i)*time.Minute), 40, 4000, scans)
		if err := s.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := s.AddFix("t1", outcome.Fix{ID: "fix_1", Kind: outcome.CreateIndex, Object: "public.orders_customer_idx", QueryIDs: []string{"7"}, State: outcome.StateProposed}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		f, err := s.Fix("t1", "fix_1")
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{true: outcome.StateApplied, false: outcome.StateProposed}[i == 2]; f.State != want {
			t.Fatalf("batch %d: %s", i, f.State)
		}
		if i == 2 && (f.AppliedSource != outcome.SourceEvent || !f.AppliedAt.Equal(now.Add(5*time.Minute)) || !f.BeganAt.Equal(now.Add(-20*time.Minute)) || f.Object != "public.orders.orders_customer_idx" || f.Table != "public.orders") {
			t.Errorf("%+v", f)
		}
	}
	if len(log) != 1 || !strings.Contains(log[0], "fix fix_1 applied") {
		t.Errorf("%q", log)
	}
}

// A file that an earlier version wrote has none of the tables.
func TestOlderFilesGetTheTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	s, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(context.Background(), counted(time.Now().UTC(), 40, 4000, -1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE fixes; DROP TABLE fix_checks; DROP TABLE fix_indexes`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = history.Open(path, history.Limits{}); err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	if _, err := s.Target("t1"); err != nil {
		t.Error(err)
	}
	if err := s.AddFix("t1", outcome.Fix{ID: "fix_1", Kind: outcome.Other, QueryIDs: []string{"7"}}); err != nil {
		t.Error(err)
	}
}
