package analysis

import (
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func captured(id, query, hash string, min int) *plan.Document {
	return &plan.Document{PlanID: id, QueryID: query, Linkage: plan.LinkQueryID, StructureHash: hash, Mode: plan.ModeExecuted,
		ObservedAt: t0.Add(time.Duration(min) * time.Minute)}
}

func TestCompareQueries_linksPlansAroundTheChange(t *testing.T) {
	windows := func() *WindowPair { // the change is at t0+60m
		return pair([]telemetry.QueryDelta{q("7", 1000, 1000), q("8", 1000, 1000)}, []telemetry.QueryDelta{q("7", 1000, 9000), q("8", 1000, 1000)})
	}
	for name, c := range map[string]struct {
		plans         []*plan.Document
		before, after string
		changed       string // yes | no | unknown
		summary       string
	}{
		"changed": {[]*plan.Document{captured("p1", "7", "a", 10), captured("p2", "7", "a", 50), captured("p3", "7", "b", 70), captured("p4", "7", "b", 80)},
			"p2", "p3", "yes", "structure changed"},
		"changed later in the window": {[]*plan.Document{captured("p2", "7", "a", 50), captured("p3", "7", "a", 61), captured("p4", "7", "b", 80)},
			"p2", "p4", "yes", "structure changed"},
		"imported just now": {[]*plan.Document{captured("p1", "7", "a", 50), captured("p2", "7", "b", 121)}, "p1", "p2", "yes", "structure changed"},
		"same":              {[]*plan.Document{captured("p1", "7", "a", 50), captured("p2", "7", "a", 70)}, "p1", "p2", "no", "the structure is the same"},
		"only before":       {[]*plan.Document{captured("p1", "7", "a", 50), captured("x", "8", "b", 70)}, "p1", "", "unknown", "none since"},
		"only after":        {[]*plan.Document{captured("p1", "7", "a", 70)}, "", "p1", "unknown", "none before"},
		"older":             {[]*plan.Document{captured("p1", "7", "a", -500), captured("p2", "7", "b", 70)}, "p1", "p2", "yes", "older than the baseline period"},
	} {
		r := Analyze(Evidence{Snapshot: &model.Context{}, Windows: windows(), Plans: c.plans, PlanFlags: " --store s.db"}, "query")
		e := change(t, r.Comparison, "7").Plans
		if e == nil {
			t.Fatalf("%s: no plan evidence", name)
		}
		id := func(p *PlanRef) string {
			if p == nil {
				return ""
			}
			return p.PlanID
		}
		state := "unknown"
		if e.StructureChanged != nil {
			state = map[bool]string{true: "yes", false: "no"}[*e.StructureChanged]
		}
		if id(e.Before) != c.before || id(e.After) != c.after || state != c.changed || !strings.Contains(e.Summary, c.summary) {
			t.Errorf("%s: %+v", name, e)
		}
		want := ""
		if state != "unknown" {
			want = "pgbot plan diff " + c.before + " " + c.after + " --store s.db"
		}
		if e.Diff != want || len(r.Advice) != 1 || r.Advice[0].Command != want {
			t.Errorf("%s: command %q, advice %+v", name, e.Diff, r.Advice)
		}
		if change(t, r.Comparison, "8").Plans != nil {
			t.Errorf("%s: plans attached to a query that did not change", name)
		}
	}
	if e := change(t, CompareQueries(windows(), nil), "7").Plans; e != nil {
		t.Errorf("no plans: %+v", e)
	}
}

func TestCompareQueries_shareAndTopWait(t *testing.T) {
	p := pair([]telemetry.QueryDelta{q("7", 1000, 1000), q("8", 1000, 3000)}, []telemetry.QueryDelta{q("7", 1000, 9000), q("8", 1000, 1000)})
	p.Source = SourceHistory
	p.Current.Load = []telemetry.LoadSample{{WaitClass: "none", QueryID: "7", Seconds: 10, Samples: 5}, {WaitClass: "IO", WaitEvent: "IO:DataFileRead", QueryID: "7", Seconds: 30, Samples: 15}}
	c := CompareQueries(p, nil)
	ch := change(t, c, "7")
	if c.Source != SourceHistory || ch.Baseline.Share != 0.25 || ch.Current.Share != 0.9 || ch.Current.TopWait != "IO:DataFileRead" || ch.Baseline.TopWait != "" {
		t.Errorf("%s %+v %+v", c.Source, ch.Baseline, ch.Current)
	}
}
