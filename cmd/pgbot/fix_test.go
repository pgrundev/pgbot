package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// statementLoad is what one statement did in five minutes.
type statementLoad struct {
	calls            int64
	ms, blocks, rows float64
	wal              int64
}

// fixScenarios ask whether an index on orders, built at noon, helped statement 2002.
func fixScenarios() []scenario {
	slow, fast := statementLoad{calls: 300, ms: 42, blocks: 5200, rows: 12}, statementLoad{calls: 310, ms: 0.35, blocks: 15, rows: 12}
	insert := func(ms float64, wal int64) statementLoad {
		return statementLoad{calls: 900, ms: ms, blocks: 6, rows: 1, wal: wal}
	}
	ask := func(check string, before, after map[string]statementLoad, change func(q *outcome.Request)) outcome.Request {
		q := outcome.Request{Now: scenarioTime.Add(time.Hour), Check: check,
			Fix: outcome.Fix{ID: "fix_00000000000a", Kind: outcome.CreateIndex, Object: "public.orders.orders_customer_id_idx", Table: "public.orders", QueryIDs: []string{"2002"}, State: outcome.StateApplied,
				AppliedAt: &scenarioTime, AppliedSource: outcome.SourceCI, RecommendationID: "adv_00000000000000aa"},
			Kept:       timeline.Kept{StartedAt: ptr(scenarioTime.Add(-20 * 24 * time.Hour)), LastEnd: ptr(scenarioTime.Add(time.Hour))},
			Statements: []outcome.Statement{{QueryID: "2002", Text: "SELECT * FROM orders WHERE customer_id = $1"}, {QueryID: "2003", Text: "INSERT INTO orders (customer_id, status) VALUES ($1, $2)"}},
			Changes:    &outcome.Changes{Watched: &timeline.Range{From: scenarioTime.Add(-20 * 24 * time.Hour), To: scenarioTime.Add(45 * time.Minute)}, Events: []outcome.Change{}},
			Index:      []outcome.IndexReading{{At: scenarioTime.Add(45 * time.Minute), Scans: ptr(int64(2100)), Bytes: ptr(int64(34 << 20))}}}
		if before == nil {
			return q
		}
		rows := func(from time.Time, by map[string]statementLoad) *outcome.Rows {
			out := &outcome.Rows{}
			for i := range 11 {
				x := outcome.Interval{At: from.Add(time.Duration(5*i) * time.Minute), StatementSeconds: ptr(300.0), Counters: []timeline.CounterRow{}}
				for _, id := range []string{"2002", "2003"} {
					l, ok := by[id]
					if !ok || l.calls == 0 {
						continue
					}
					f := 1 + 0.03*float64(i%3-1) // a repeatable wobble
					n := float64(l.calls)
					x.Counters = append(x.Counters, timeline.CounterRow{QueryID: id, TopLevel: true, Calls: l.calls, TotalMS: float64(int64(n*l.ms*f*1000)) / 1000, Rows: int64(n * l.rows), SharedHit: int64(n * l.blocks), WALBytes: l.calls * l.wal})
				}
				out.Intervals = append(out.Intervals, x)
			}
			return out
		}
		q.Before, q.After = rows(scenarioTime.Add(-24*time.Hour+5*time.Minute), before), rows(scenarioTime.Add(5*time.Minute), after)
		if change != nil {
			change(&q)
		}
		return q
	}
	helped, useless := map[string]statementLoad{"2002": fast, "2003": insert(0.09, 420)}, map[string]statementLoad{"2002": slow, "2003": insert(0.09, 420)}
	was := map[string]statementLoad{"2002": slow, "2003": insert(0.06, 280)}
	one := func(name, summary string, q outcome.Request, want ...string) scenario {
		return evaluation(name, summary, "fix_outcome", q, want, false)
	}
	day := func(name, summary string, before, after func(i int) statementLoad, want ...string) scenario {
		q := ask("24h", nil, nil, nil)
		q.Now, q.Fix.State = scenarioTime.Add(24*time.Hour), outcome.StateConfirmed
		q.Kept.LastEnd, q.Changes.Watched.To = &q.Now, q.Now
		q.Statements, q.Index[0].At = q.Statements[:1], scenarioTime.Add(23*time.Hour)
		rows := func(from time.Time, of func(int) statementLoad) *outcome.Rows {
			out := &outcome.Rows{}
			for i := range 24 {
				l, secs := of(i), 3600.0
				if i == 23 {
					secs = 3000 // the last step ends before the change
				}
				out.Intervals = append(out.Intervals, outcome.Interval{At: from.Add(time.Duration(i) * time.Hour), StatementSeconds: &secs, Counters: []timeline.CounterRow{
					{QueryID: "2002", TopLevel: true, Calls: l.calls, TotalMS: float64(l.calls) * l.ms, Rows: l.calls * int64(l.rows), SharedHit: l.calls * int64(l.blocks)}}})
			}
			return out
		}
		q.Before, q.After = rows(scenarioTime.Add(-24*time.Hour+5*time.Minute), before), rows(scenarioTime.Add(5*time.Minute), after)
		return one(name, summary, q, want...)
	}
	return []scenario{
		one("fix_periods", "The first question about a fix: which periods and statements to read. The hour after the change is held against the same hour of the day before, without five minutes around the change.",
			ask("1h", nil, nil, nil), "due", "state:applied", "read:2002", "writes:2003"),
		one("fix_confirmed", "A new index is used, and the statement it was for takes a hundredth of its time. Inserts write half as much WAL again.",
			ask("1h", was, helped, nil), "confirmed", "credit:only_known_change", "state:confirmed", "faster", "index_used", "write_cost", "changes:0"),
		one("fix_no_change", "The index was built and is never scanned: the statement takes as long as before.",
			ask("1h", was, useless, func(q *outcome.Request) { q.Index[0].Scans = ptr(int64(0)) }), "no_change", "state:not_confirmed", "same_time", "index_unused"),
		one("fix_low_traffic", "The statement ran two or three times in five minutes: too seldom to say anything, however good it looks.",
			ask("1h", map[string]statementLoad{"2002": {calls: 3, ms: 42, blocks: 5200, rows: 12}}, map[string]statementLoad{"2002": {calls: 2, ms: 0.35, blocks: 15, rows: 12}}, nil), "inconclusive", "state:applied", "too_few_calls"),
		one("fix_two_changes", "Another index and a setting changed at the same time. The index is used and each call reads less, so the fix is confirmed, but not as the only reason; both others are named.",
			ask("1h", was, helped, func(q *outcome.Request) {
				during := func(kind, object string) outcome.Change {
					return outcome.Change{Kind: kind, Object: object, After: scenarioTime.Add(-20 * time.Minute), Before: scenarioTime.Add(10 * time.Minute)}
				}
				q.Changes.Events = []outcome.Change{during("schema.index_created", "public.orders.orders_customer_id_idx"), during("schema.index_created", "public.orders.orders_status_idx"), during("config.changed", "random_page_cost")}
			}), "confirmed", "credit:shared", "changes:2", "change:public.orders.orders_status_idx", "change:random_page_cost", "shared_credit"),
		one("fix_setting_and_deploy", "A setting was the fix, and an index came in the same half hour. Nothing ties the improvement to one of them: inconclusive.",
			ask("1h", was, helped, func(q *outcome.Request) {
				q.Fix.Kind, q.Fix.Object, q.Fix.Table, q.Index = outcome.SetConfig, "random_page_cost", "", nil
				q.Changes.Events = []outcome.Change{{Kind: "schema.index_created", Object: "public.orders.orders_status_idx", After: scenarioTime.Add(-20 * time.Minute), Before: scenarioTime.Add(10 * time.Minute)}}
			}), "inconclusive", "state:applied", "other_explanation", "changes:1"),
		one("fix_counters_reset", "The statistics were reset after the change and the collector stopped: a quarter of the hour was observed. That is no improvement.",
			ask("1h", was, helped, func(q *outcome.Request) {
				q.After.Intervals = q.After.Intervals[:4]
				q.After.Intervals[1].StatementSeconds, q.After.Intervals[1].Counters = ptr(0.0), []timeline.CounterRow{}
			}), "inconclusive", "state:applied", "coverage_after", "not_observed"),
		one("fix_other_work", "Each call returns a twelfth of the rows since a deploy: it is faster because it does less.",
			ask("1h", was, map[string]statementLoad{"2002": {calls: 300, ms: 3.5, blocks: 430, rows: 1}}, nil), "inconclusive", "rows_changed", "other_work"),
		one("fix_worse", "Each call takes twice as long and reads twice as much since the change.",
			ask("1h", was, map[string]statementLoad{"2002": {calls: 300, ms: 88, blocks: 10900, rows: 12}}, nil), "worse", "state:not_confirmed", "slower"),
		day("fix_reopened", "Confirmed after an hour, and good for most of the day. In the last six hours the statement is as slow as before the change: the fix is reopened.",
			func(int) statementLoad { return statementLoad{calls: 3600, ms: 42, blocks: 5200, rows: 12} },
			func(i int) statementLoad {
				if i >= 17 {
					return statementLoad{calls: 3600, ms: 41, blocks: 5200, rows: 12}
				}
				return statementLoad{calls: 3600, ms: 0.35, blocks: 15, rows: 12}
			}, "no_change", "state:reopened", "returned", "reopened"),
	}
}

// fixFacts are the verdict, the state and the codes of the reasons.
func fixFacts(t *testing.T, result []byte) (out []string) {
	var r outcome.Report
	if err := json.Unmarshal(result, &r); err != nil {
		t.Fatal(err)
	}
	if r.Due {
		out = append(out, "due")
	}
	out = append(out, "state:"+r.State, r.Verdict, "credit:"+r.Credit)
	for _, id := range r.Read.QueryIDs {
		out = append(out, "read:"+id)
	}
	for _, id := range r.Read.WriteQueryIDs {
		out = append(out, "writes:"+id)
	}
	for _, x := range r.Reasons {
		out = append(out, x.Code)
	}
	if o := r.Observed; o != nil {
		out = append(out, fmt.Sprintf("changes:%d", len(o.Changes)))
		for _, c := range o.Changes {
			out = append(out, "change:"+c.Object)
		}
	}
	return out
}

func TestFixCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	run := func(args ...string) (string, error) {
		return runCmd(t, newFixCmd(), "", append(args, "--history", path)...)
	}
	if _, err := run("list"); err == nil {
		t.Error("a history that is not there was listed")
	}
	s, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: "b", Target: telemetry.Target{Fingerprint: "t1", Database: "app"}, Start: now.Add(-time.Minute), End: now}
	if err := s.Write(context.Background(), sampler.Envelope{Batch: b}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add"}, {"add", "--kind", "magic", "--query", "7"}, {"add", "--kind", "create_index", "--query", "7"}, {"add", "--kind", "create_index", "--object", "public.t.i"},
		{"add", "--kind", "other", "--query", "SELECT 1"}, {"add", "--kind", "set_config", "--object", "app.x = 'dana'", "--query", "7"}, {"add", "--kind", "other", "--query", "7", "--at", "2099-01-01"},
		{"add", "--kind", "other", "--query", "7", "--at", "now", "--by", "dana"}, {"add", "--kind", "other", "--query", "7", "--incident", "query_regression"},
		{"add", "--kind", "other", "--query", "7", "--recommendation", "the one from yesterday"}, {"add", "--kind", "other", "--query", "7,7"}, {"add", "--kind", "other", "--query", "7", "--table", "orders"},
	} {
		if out, err := run(args...); err == nil {
			t.Errorf("%q was accepted: %s", args, out)
		}
	}
	out, err := run("add", "--kind", "create_index", "--object", "public.orders.orders_customer_idx", "--query", "7,-8", "--recommendation", "adv_0123456789abcdef")
	id := strings.Fields(must(t, out, err))[0]
	if out, err = run("mark", id, "verified"); !strings.Contains(must(t, out, err), "verified") {
		t.Error(out)
	}
	if _, err = run("mark", id, "confirmed"); err == nil {
		t.Error("a person cannot confirm a fix; the engine does")
	}
	out, err = run("mark", id, "applied", "--at", now.Add(-3*time.Hour).Format(time.RFC3339), "--began-at", now.Add(-4*time.Hour).Format(time.RFC3339), "--by", "ci", "--json")
	var doc fixDoc
	if err := json.Unmarshal([]byte(must(t, out, err)), &doc); err != nil {
		t.Fatal(err)
	}
	if f := doc.Fixes[0]; doc.Target != "t1" || f.State != outcome.StateApplied || f.AppliedSource != outcome.SourceCI || f.Table != "public.orders" || !f.AppliedAt.Equal(now.Add(-3*time.Hour)) || f.BeganAt == nil {
		t.Errorf("%+v", f)
	}
	if _, err = run("mark", id, "verified"); err == nil {
		t.Error("an applied fix went back to verified")
	}
	if out, err = run("list"); !strings.Contains(must(t, out, err), id) || !strings.Contains(out, "public.orders.orders_customer_idx") {
		t.Error(out)
	}
	if out, err = run("show", id); !strings.Contains(must(t, out, err), "after 1h: waits for") || !strings.Contains(out, "after 24h: due") || !strings.Contains(out, "adv_0123456789abcdef") {
		t.Error(out)
	}
	if _, err = run("show", "fix_x"); err == nil {
		t.Error("a fix that is not there was shown")
	}
}

// What inspections saw comes from their own store, which keeps definitions: only
// kinds, names and times may leave it.
func TestStoredChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	save := func(ago time.Duration, version int, events ...model.Event) {
		t.Helper()
		c := healthySnapshot()
		c.CollectedAt, c.Fingerprint, c.Server.VersionNum = now.Add(-ago), "t1", version
		if _, err := st.Save(c); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendEvents("t1", c.CollectedAt, events); err != nil {
			t.Fatal(err)
		}
	}
	event := func(kind, object string, after, before time.Duration) model.Event {
		return model.Event{Kind: kind, Object: object, Before: "zq_marker", After: "zq_marker", OccurredAfter: ptr(now.Add(-after)), OccurredBefore: ptr(now.Add(-before))}
	}
	read := storedChanges(path)
	save(5*time.Hour, 170002)
	if c, err := read("t1", now.Add(-4*time.Hour), now); c != nil || err != nil {
		t.Errorf("one run sees no change: %+v %v", c, err)
	}
	save(3*time.Hour, 170002, event("schema.index_created", "public.orders.a", 5*time.Hour, 3*time.Hour))
	save(time.Hour, 170004, event("config.changed", "work_mem", 3*time.Hour, time.Hour))
	c, err := read("t1", now.Add(-2*time.Hour), now)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	raw, _ := json.Marshal(c)
	if len(c.Events) != 2 || strings.Contains(string(raw), "zq_marker") || !strings.Contains(string(raw), "server.version_changed") || !strings.Contains(string(raw), "work_mem") {
		t.Errorf("%s", raw)
	}
	if !c.Watched.From.Equal(now.Add(-3*time.Hour)) || !c.Watched.To.Equal(now.Add(-time.Hour)) {
		t.Errorf("%+v", c.Watched)
	}
	if c, err = read("t2", now.Add(-2*time.Hour), now); c != nil || err != nil {
		t.Errorf("another database: %+v %v", c, err)
	}
}
