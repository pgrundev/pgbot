package analysis

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

var t0 = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

func pair(base, cur []telemetry.QueryDelta) *WindowPair {
	return &WindowPair{
		Baseline: &QueryWindow{From: t0, To: t0.Add(time.Hour), Queries: base},
		Current:  &QueryWindow{From: t0.Add(time.Hour), To: t0.Add(2 * time.Hour), Queries: cur},
	}
}

func q(id string, calls int64, total float64, more ...int64) telemetry.QueryDelta {
	d := telemetry.QueryDelta{QueryID: id, Calls: calls, TotalMS: total, Rows: calls, Text: "SELECT " + id}
	if len(more) > 0 {
		d.SharedHit = more[0]
	}
	if len(more) > 1 {
		d.TempBlocks = more[1]
	}
	return d
}

func change(t *testing.T, c *QueryComparison, id string) QueryChange {
	t.Helper()
	i := slices.IndexFunc(c.Changes, func(x QueryChange) bool { return x.QueryID == id })
	if i < 0 {
		t.Fatalf("no change for %s", id)
	}
	return c.Changes[i]
}

func TestCompareQueries_separatesLatencyFromVolume(t *testing.T) {
	c := CompareQueries(pair(
		[]telemetry.QueryDelta{q("slow", 1000, 1000, 5000), q("busy", 1000, 2000), q("same", 1000, 1000), q("rare", 3, 30), q("both", 1000, 1000)},
		[]telemetry.QueryDelta{q("slow", 1000, 5000, 500_000), q("busy", 4000, 4000), q("same", 1050, 1060), q("rare", 4, 9000), q("both", 3000, 6000)},
	), nil)

	slow := change(t, c, "slow")
	if slow.Kind != ChangeSlower || slow.LatencyMS != 4000 || slow.VolumeMS != 0 || !slices.Equal(slow.Causes, []string{CauseIO}) {
		t.Errorf("slow: %+v", slow)
	}
	// Half the time per call at four times the calls: load doubled, SQL improved.
	busy := change(t, c, "busy")
	if busy.Kind != ChangeMoreCalls || busy.VolumeMS != 6000 || busy.LatencyMS != -4000 || busy.ExtraMS != 2000 {
		t.Errorf("busy: %+v", busy)
	}
	if k := change(t, c, "same").Kind; k != ChangeNone {
		t.Errorf("control: %s", k)
	}
	if r := change(t, c, "rare"); r.Kind != ChangeWeak || len(r.Weak) == 0 || r.ExtraMS != 0 {
		t.Errorf("3 against 4 calls must not be judged: %+v", r)
	}
	for _, ch := range c.Changes {
		if d := ch.ExtraMS - ch.VolumeMS - ch.LatencyMS; ch.Kind != ChangeWeak && (d > 0.001 || d < -0.001) {
			t.Errorf("%s: parts do not add up: %+v", ch.QueryID, ch)
		}
	}
	if c.Changes[0].QueryID != "both" {
		t.Errorf("rank by extra time, got %s first", c.Changes[0].QueryID)
	}

	as, _ := Queries(snap(), c)
	if a := byRule(as, "query.more_calls"); a == nil || !strings.Contains(a.Title, "4.0 times as often; each call is faster") {
		t.Errorf("busy advice: %+v", a)
	}
	for _, a := range as {
		if a.QueryID == "same" || a.QueryID == "rare" {
			t.Errorf("unwanted advice %+v", a)
		}
		for _, e := range a.Evidence {
			if strings.Contains(strings.ToLower(e.Name), "p95") {
				t.Error("pg_stat_statements has no percentiles")
			}
		}
	}
}

func TestCompareQueries_locksAndSpills(t *testing.T) {
	w := pair([]telemetry.QueryDelta{q("upd", 1000, 1000), q("sort", 1000, 1000)},
		[]telemetry.QueryDelta{q("upd", 1000, 60_000), q("sort", 1000, 3000, 0, 256_000)})
	w.Current.Load = []telemetry.LoadSample{
		{WaitClass: "Lock", QueryID: "upd", Seconds: 55, Samples: 55}, {WaitClass: "none", QueryID: "upd", Seconds: 5, Samples: 5}}
	c := CompareQueries(w, nil)
	if ch := change(t, c, "upd"); len(ch.Causes) == 0 || ch.Causes[0] != CauseLocks || ch.Current.LockShare < 0.9 {
		t.Errorf("upd: %+v", ch)
	}
	if ch := change(t, c, "sort"); !slices.Contains(ch.Causes, CauseSpill) {
		t.Errorf("sort: %+v", ch)
	}
	as, _ := Queries(snap(), c)
	if a := byRule(as, "query.slower_per_call"); a == nil || !strings.Contains(a.Action, "waiting on locks") {
		t.Errorf("%+v", a)
	}
}

func TestCompareQueries_planChangeNeedsOneClearPlanPerSide(t *testing.T) {
	w := pair([]telemetry.QueryDelta{q("7", 1000, 1000)}, []telemetry.QueryDelta{q("7", 1000, 9000)})
	doc := func(at time.Duration, hash string) *plan.Document {
		return &plan.Document{QueryID: "7", Linkage: plan.LinkQueryID, ObservedAt: t0.Add(at), StructureHash: hash}
	}
	docs := []*plan.Document{doc(time.Minute, "a"), doc(90*time.Minute, "b")}
	if ch := change(t, CompareQueries(w, docs), "7"); ch.PlanFrom != "a" || ch.PlanTo != "b" || ch.Causes[0] != CausePlan {
		t.Errorf("%+v", ch)
	}
	docs = append(docs, doc(95*time.Minute, "a"))
	if ch := change(t, CompareQueries(w, docs), "7"); ch.PlanFrom != "" {
		t.Errorf("two plans in one window prove no change: %+v", ch)
	}
}

func TestCompareQueries_saysWhyItIsWeak(t *testing.T) {
	w := pair([]telemetry.QueryDelta{q("a", 1000, 1000)}, []telemetry.QueryDelta{q("a", 1000, 5000)})
	strong, _ := Queries(snap(), CompareQueries(w, nil))
	w.Current.CoveredSeconds = 600
	w.Current.Queries[0].Partial = true
	c := CompareQueries(w, nil)
	weak, _ := Queries(snap(), c)
	if len(c.Weak) != 1 || len(strong) != 1 || len(weak) != 1 || weak[0].Confidence >= strong[0].Confidence {
		t.Fatalf("weak=%v strong=%+v weaker=%+v", c.Weak, strong, weak)
	}
}

func TestWindowsFromSnapshots(t *testing.T) {
	at := func(h int, qs ...model.QueryStat) *model.Context {
		c := snap()
		c.CollectedAt = t0.Add(time.Duration(h) * time.Hour)
		c.Window = model.Window{StatsResetAt: p(t0), WindowAgeSeconds: p(int64(h * 3600))}
		c.Queries.Top = qs
		return c
	}
	st := func(id, calls int64, total float64) model.QueryStat {
		return model.QueryStat{QueryID: id, Query: "SELECT $1", Calls: calls, TotalMS: total}
	}
	a, b, c := at(1, st(1, 100, 100)), at(2, st(1, 200, 200)), at(3, st(1, 300, 1200))
	w := WindowsFromSnapshots(a, b, c)
	if got := w.Baseline.Queries[0]; got.Calls != 100 || got.TotalMS != 100 {
		t.Errorf("baseline must be a delta: %+v", got)
	}
	// Mean of the delta (1000/100), not the change of the running mean (4).
	if ch := change(t, CompareQueries(w, nil), "1"); ch.Current.MeanMS != 10 || ch.Kind != ChangeSlower {
		t.Errorf("%+v", ch)
	}
	// Two snapshots: since-reset average against the last hour.
	w = WindowsFromSnapshots(nil, b, c)
	if w.Baseline == nil || !w.Baseline.From.Equal(t0) || len(w.Baseline.Weak) == 0 {
		t.Errorf("%+v", w.Baseline)
	}
	// Two roles running one statement are one query.
	d := at(4, st(1, 310, 1210), st(1, 90, 90))
	if w = WindowsFromSnapshots(nil, c, d); len(w.Current.Queries) != 1 || w.Current.Queries[0].Calls != 100 {
		t.Errorf("%+v", w.Current.Queries)
	}
	// Counters running backwards mean the entry restarted.
	if w = WindowsFromSnapshots(nil, c, at(4, st(1, 30, 30))); !w.Current.Queries[0].Partial {
		t.Error("restarted entry must be partial")
	}
	reset := at(4, st(1, 5, 5))
	reset.Window.StatsResetAt = p(t0.Add(210 * time.Minute))
	if w = WindowsFromSnapshots(nil, c, reset); w.Unavailable == "" {
		t.Error("a statistics reset leaves nothing to compare")
	}
	pgss := at(4, st(1, 5, 5))
	pgss.Queries.PgssResetAt = p(t0.Add(210 * time.Minute))
	if w = WindowsFromSnapshots(nil, c, pgss); !strings.Contains(w.Unavailable, "pg_stat_statements was reset") {
		t.Errorf("%q", w.Unavailable)
	}
	if w = WindowsFromSnapshots(nil, nil, c); w.Unavailable == "" {
		t.Error("first run")
	}
}
