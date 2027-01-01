package incident

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func planOf(t *testing.T, query string, at time.Time, js string) telemetry.PlanRecord {
	t.Helper()
	d, err := plan.Import([]byte(js), plan.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return telemetry.PlanRecord{PlanID: d.PlanID, ObservedAt: at, QueryID: query, Plan: raw}
}

// A statement gets slower when its index is dropped. Each case changes one thing that
// the conclusion rests on.
func TestADroppedIndexExplainsASlowerStatement(t *testing.T) {
	const (
		indexed = `[{"Plan":{"Node Type":"Index Scan","Schema":"public","Relation Name":"orders","Alias":"orders","Index Name":"orders_customer_idx","Plan Rows":1}}]`
		seq     = `[{"Plan":{"Node Type":"Seq Scan","Schema":"public","Relation Name":"orders","Alias":"orders","Plan Rows":1}}]`
		other   = `[{"Plan":{"Node Type":"Index Scan","Schema":"archive","Relation Name":"orders","Alias":"orders","Index Name":"orders_customer_idx","Plan Rows":1}}]`
		reads   = "SELECT * FROM orders WHERE customer_id = $1"
	)
	slow := epoch.Add(40 * time.Minute) // the first slow minute begins
	drop := func(object string, after, before time.Duration) outcome.Change {
		return outcome.Change{Kind: IndexDropped, Object: object, After: slow.Add(after), Before: slow.Add(before)}
	}
	usual := drop("public.orders.orders_customer_idx", -10*time.Minute, 5*time.Minute)
	for _, c := range []struct {
		name    string
		changes []outcome.Change
		text    string
		plans   []telemetry.PlanRecord
		want    string // confidence, or "" for no conclusion
	}{
		{"a plan used it", []outcome.Change{usual}, "", []telemetry.PlanRecord{planOf(t, "7", slow.Add(-time.Hour), indexed), planOf(t, "7", slow.Add(time.Minute), seq)}, High},
		{"only the table is known", []outcome.Change{usual}, reads, nil, Medium},
		{"nothing is known of the statement", []outcome.Change{usual}, "", nil, ""},
		{"another table", []outcome.Change{usual}, "SELECT * FROM customers", nil, ""},
		{"another schema", []outcome.Change{usual}, "", []telemetry.PlanRecord{planOf(t, "7", slow.Add(-time.Hour), other)}, ""},
		{"its plan did not use it", []outcome.Change{usual}, reads, []telemetry.PlanRecord{planOf(t, "7", slow.Add(-time.Hour), seq)}, ""},
		{"the plan is of another statement", []outcome.Change{usual}, "", []telemetry.PlanRecord{planOf(t, "8", slow.Add(-time.Hour), indexed)}, ""},
		{"it was fast without the index", []outcome.Change{drop(usual.Object, -30*time.Minute, -20*time.Minute)}, reads, nil, ""},
		{"it was slow before the drop", []outcome.Change{drop(usual.Object, 4*time.Minute, 5*time.Minute)}, reads, nil, ""},
		{"two indexes, no plan", []outcome.Change{usual, drop("public.orders.orders_date_idx", -10*time.Minute, 5*time.Minute)}, reads, nil, ""},
		{"two indexes, the plan tells", []outcome.Change{drop("public.orders.orders_date_idx", -10*time.Minute, 5*time.Minute), usual}, reads, []telemetry.PlanRecord{planOf(t, "7", slow.Add(-time.Hour), indexed)}, High},
		{"an index was created", []outcome.Change{{Kind: "schema.index_created", Object: usual.Object, After: usual.After, Before: usual.Before}}, reads, nil, ""},
	} {
		s := play(t)
		s.times(40, query("7", 100, 20))
		var found *Link
		for i := range 6 {
			b := s.batch(query("7", 100, 90))
			in := Input{Now: s.at.Add(time.Second), Batch: b, Statements: []outcome.Statement{{QueryID: "7", Text: c.text}}, Plans: c.plans}
			for _, x := range c.changes {
				if !x.Before.After(b.End) {
					in.Changes = append(in.Changes, x)
				}
			}
			s.step(in)
			if i > 0 { // it opens after two minutes
				x := s.incident(QueryRegression)
				found = x.changeOf()
			}
		}
		x := s.incident(QueryRegression)
		if x.Role != RoleIndependent {
			t.Errorf("%s: role %q", c.name, x.Role)
		}
		switch {
		case found == nil:
			if c.want != "" {
				t.Errorf("%s: no cause: %+v", c.name, x)
			}
		case found.Confidence != c.want || found.Key != usual.Object || len(found.For) != 3 || len(found.Alternatives) == 0:
			t.Errorf("%s: %+v", c.name, found)
		}
	}
}

// People were told of a slower query, then an inspection shows why: the message gets
// the cause and the right next step, once, and ends with the incident.
func TestADroppedIndexFoundLater(t *testing.T) {
	s := play(t)
	calm, slow := query("7", 100, 20), query("7", 100, 90)
	s.times(40, calm)
	s.times(2, slow)
	s.tells("slower", "new query_regression")
	first := s.last.Notices[0]
	if first.Change != nil || first.NextStep != s.last.State.rule(QueryRegression) {
		t.Errorf("%+v", first)
	}
	at := s.at
	seen := func(b *telemetry.Batch) {
		raw, err := json.Marshal(map[string]any{"schema_version": "1.0.0", "events": []map[string]any{{"kind": IndexDropped, "object": "public.orders.orders_customer_idx", "occurred_after": at.Add(-10 * time.Minute), "occurred_before": at.Add(30 * time.Second)}}})
		if err != nil {
			t.Fatal(err)
		}
		b.Snapshot = raw
	}
	s.step(Input{Now: s.at.Add(61 * time.Second), Batch: s.batch(slow, seen), Statements: []outcome.Statement{{QueryID: "7", Text: "select * from orders where customer_id = $1"}}})
	s.tells("the inspection shows why", "updated query_regression (cause found)")
	n := s.last.Notices[0]
	if n.Message != first.Message || !n.Correction || n.Change == nil || n.Change.Kind != IndexDropped || !strings.Contains(n.NextStep, "orders_customer_idx on public.orders") {
		t.Errorf("%+v", n)
	}
	s.send(slow) // the caller has nothing to add any more
	for _, n := range s.last.Notices {
		if n.CauseFound || n.Change == nil {
			t.Errorf("told again: %+v", n)
		}
	}
	last := s.incident(QueryRegression)
	if l := last.changeOf(); l == nil || !strings.Contains(s.last.Transitions[0].NextStep, "orders_customer_idx") {
		t.Errorf("the cause is gone: %+v", s.last.Transitions)
	}
	s.times(5, calm)
	s.tells("the index is back", "resolved query_regression")
}

// A lock that the statement waits for is seen now, so it goes before the change.
func TestALockGoesBeforeAChange(t *testing.T) {
	l := &Link{Relation: CausedBy, Ref: Ref{Kind: IndexDropped, Key: "public.orders.i"}}
	in := &Incident{Kind: QueryRegression, Active: true, Links: []Link{*l}}
	if in.role() != RoleIndependent || in.changeOf() == nil {
		t.Error(in.role())
	}
	in.Links = append(in.Links, Link{Relation: Explains, Ref: Ref{Kind: LowCacheHit, Episode: 1}})
	if in.role() != RoleCause {
		t.Error("it explains another incident: " + in.role())
	}
	in.Links = []Link{{Relation: CausedBy, Ref: Ref{Kind: Blocking}}} // an episode that was left out does not make it a change
	if in.role() != RoleSymptom || in.changeOf() != nil {
		t.Error(in.role())
	}
}
