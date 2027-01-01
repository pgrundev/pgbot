package analysis

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

var topNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

const seqScanPlan = `[{"Plan":{"Node Type":"Seq Scan","Schema":"public","Relation Name":"orders","Alias":"orders",
	"Startup Cost":0,"Total Cost":50000,"Plan Rows":15,"Filter":"(orders.customer_id = $1)"}}]`
const indexPlan = `[{"Plan":{"Node Type":"Index Scan","Schema":"public","Relation Name":"orders","Alias":"orders","Index Name":"orders_pkey",
	"Startup Cost":0,"Total Cost":8,"Plan Rows":1,"Index Cond":"(orders.id = $1)"}}]`

func topPlan(t *testing.T, js string) TopPlan {
	t.Helper()
	d, err := plan.Import([]byte(js), plan.ImportOptions{ObservedAt: topNow, QueryID: "7"})
	if err != nil {
		t.Fatal(err)
	}
	return TopPlan{Doc: d, Generic: true}
}

// topCase is query 7, with 80% of the time, as the advisors saw it: they propose
// an index for it. Every test changes what it is about.
func topCase(t *testing.T) TopEvidence {
	t.Helper()
	ix := advice.Advice{ID: "adv_1", Rule: "index.missing", Advisor: advice.AdvisorIndex, QueryID: "7", Object: "public.orders(customer_id)",
		Title: "Index on public.orders (customer_id)", SQL: "CREATE INDEX CONCURRENTLY ...", Severity: model.SeverityWarn}
	return TopEvidence{
		Snapshot: &model.Context{CollectedAt: topNow, Server: model.ServerInfo{Database: "app", VersionNum: 180000},
			Queries: &model.Queries{Enabled: true, Section: model.Section{Exactness: model.ExactnessCumulative}, TotalExecMS: 1000,
				Top: []model.QueryStat{{QueryID: 7, Query: "SELECT * FROM orders WHERE customer_id = $1", Calls: 40, TotalMS: 800, MeanMS: 20}}}},
		Report:   &Report{Advice: []advice.Advice{ix}},
		Advisors: Evidence{Planned: map[int64]bool{7: true}},
		Live:     liveSample(model.QueryWaitCount{QueryID: 7, Class: model.NoWait, Samples: 40}),
		Plans:    map[int64]TopPlan{7: topPlan(t, seqScanPlan)},
		Sizes:    []plan.TableSize{{Schema: "public", Name: "orders", Rows: 2e6, Bytes: 3e8}, {Schema: "old", Name: "orders", Rows: 5}},
	}
}

func liveSample(w ...model.QueryWaitCount) *model.QuerySample {
	return &model.QuerySample{From: topNow.Add(-5 * time.Second), To: topNow, Polls: 50, Waits: w, Looks: make([]model.LockLook, 3)}
}

func one(t *testing.T, ev TopEvidence) TopQuery {
	t.Helper()
	r := TopQueries(ev)
	if !r.Available || len(r.Queries) != 1 {
		t.Fatalf("%+v", r)
	}
	return r.Queries[0]
}

func TestTopQueries_missingIndex(t *testing.T) {
	ev := topCase(t)
	r := TopQueries(ev)
	if r.Headline != "One query takes 80% of all execution time." || *r.CoveredShare != 0.8 {
		t.Errorf("headline %q", r.Headline)
	}
	q := r.Queries[0]
	if *q.Load.Share != 0.8 || q.Load.Calls != 40 || q.Load.MeanMS != 20 || q.Load.Comment == "" {
		t.Errorf("load %+v", q.Load)
	}
	p := q.Plan
	if p.Source != PlanEstimated || p.Measured || p.Table != "public.orders" || *p.TableRows != 2e6 || *p.RowsRead != 2e6 || *p.RowsOut != 15 ||
		p.Comment != "It reads the whole table, 2.0M rows, to keep 15." {
		t.Errorf("plan %+v", p)
	}
	if q.Fix.Result != FixFound || len(q.Fix.Advice) != 1 || q.Fix.Comment != "Index on public.orders (customer_id)." {
		t.Errorf("fix %+v", q.Fix)
	}

	// One proposal is kept for all queries it serves, under the id of another.
	ev.Report.Advice[0].QueryID = "8"
	if q := one(t, ev); q.Fix.Result != FixFound {
		t.Errorf("the index proposed for another query serves this one: %+v", q.Fix)
	}
	ev.Report.Advice[0].Object = "public.orders(status)"
	if q := one(t, ev); q.Fix.Result != FixNothing {
		t.Errorf("an index on another column does not: %+v", q.Fix)
	}
	ev.Report.Advice[0].QueryID, ev.Advisors.Dismissed = "7", map[string]bool{"adv_1": true}
	if q := one(t, ev); q.Fix.Result != FixNothing || !strings.Contains(q.Fix.Comment, "dismissed") {
		t.Errorf("dismissed: %+v", q.Fix)
	}
}

func blockedLook() model.LockLook {
	return model.LockLook{
		Waiters: []model.LockWaiter{{PID: 30, QueryID: 7, BlockedBy: []int{20}, WaitS: 9}, {PID: 20, QueryID: 5, BlockedBy: []int{10}, WaitS: 12}},
		Holders: []model.LockHolder{{PID: 20, State: "active", XactS: 12}, {PID: 10, State: "idle in transaction", XactS: 300, App: "worker", Query: "UPDATE t SET a = $1"}},
	}
}

// A blocked query gets its root blocker, and no word about an index although the
// advisors have one.
func TestTopQueries_blocked(t *testing.T) {
	ev := topCase(t)
	ev.Live = liveSample(model.QueryWaitCount{QueryID: 7, Class: "Lock", Event: "transactionid", Samples: 50})
	ev.Live.Looks = []model.LockLook{blockedLook(), blockedLook(), {}}
	q := one(t, ev)
	b := q.Fix.Blocker
	if q.Fix.Result != FixBlocked || b == nil || b.PID != 10 || b.App != "worker" || b.Source != WaitsLive {
		t.Fatalf("the root is 10, not 20 that waits itself: %+v %+v", q.Fix, b)
	}
	if !strings.Contains(q.Fix.Comment, "session 10 (idle in transaction, transaction open for 5m)") || !strings.Contains(q.Waits.Comment, "locks") {
		t.Errorf("%q / %q", q.Fix.Comment, q.Waits.Comment)
	}
	if js, _ := json.Marshal(q); len(q.Fix.Advice) != 0 || strings.Contains(strings.ToLower(string(js)), "index") {
		t.Errorf("a blocked query must not be offered an index: %s", js)
	}

	// Mostly lock waits, and nobody seen holding them: still no index.
	ev.Live.Looks = make([]model.LockLook, 3)
	if q := one(t, ev); q.Fix.Result != FixBlocked || q.Fix.Blocker != nil || len(q.Fix.Advice) != 0 || !strings.Contains(q.Fix.Comment, "not seen") {
		t.Errorf("unknown blocker: %+v", q.Fix)
	}
	// A lock seen once and gone is no reason to withhold the index.
	ev = topCase(t)
	ev.Live.Looks = []model.LockLook{{}, blockedLook(), {}}
	if q := one(t, ev); q.Fix.Result != FixFound {
		t.Errorf("one look is not a blocked query: %+v", q.Fix)
	}
	// Two sessions that wait for each other have no root.
	cycle := model.LockLook{Waiters: []model.LockWaiter{{PID: 1, QueryID: 7, BlockedBy: []int{2}}, {PID: 2, BlockedBy: []int{1}}}}
	ev.Live.Looks = []model.LockLook{cycle, cycle}
	if q := one(t, ev); q.Fix.Blocker == nil || !q.Fix.Blocker.Cycle || !strings.Contains(q.Fix.Comment, "deadlock") {
		t.Errorf("cycle: %+v", q.Fix)
	}
}

func TestTopQueries_blockedInHistory(t *testing.T) {
	ev := topCase(t)
	ev.Live = liveSample()
	chain := func(pid int, at time.Time) timeline.BlockChain {
		return timeline.BlockChain{LastSeen: at, Observations: 4, Root: &timeline.BlockNode{Session: timeline.Session{PID: pid}, State: "active", XactSeconds: 90,
			Waiters: []*timeline.BlockNode{{Session: timeline.Session{PID: 2}, Waiters: []*timeline.BlockNode{{Session: timeline.Session{PID: 3}, QueryID: "7"}}}}}}
	}
	ev.History = &WaitHistory{From: topNow.Add(-24 * time.Hour), To: topNow,
		Load: []telemetry.LoadSample{{WaitClass: "Lock", WaitEvent: "tuple", QueryID: "7", Samples: 90}, {WaitClass: "none", QueryID: "7", Samples: 10},
			{WaitClass: "IO", QueryID: "8", Samples: 900}},
		Blocking: []timeline.BlockChain{chain(11, topNow.Add(-time.Hour)), chain(10, topNow.Add(-2*time.Hour))}}
	q := one(t, ev)
	if q.Waits.Source != WaitsHistory || q.Waits.Samples != 100 || q.Waits.Classes[0].Share != 0.9 {
		t.Errorf("its own waits only: %+v", q.Waits)
	}
	if b := q.Fix.Blocker; q.Fix.Result != FixBlocked || b == nil || b.PID != 11 || !strings.Contains(q.Fix.Comment, "2026-03-01 11:00 UTC") {
		t.Errorf("the newest recorded root: %+v", q.Fix)
	}
	ev.History.Load[0].Samples, ev.History.Load[1].Samples = 9, 1
	if q := one(t, ev); q.Waits.Enough || q.Fix.Blocker == nil {
		t.Errorf("few samples, but the queue itself was recorded four times: %+v", q.Fix)
	}
	ev.History.Blocking[0].Observations, ev.History.Blocking[1].Observations = 1, 1
	if q := one(t, ev); q.Fix.Result != FixFound {
		t.Errorf("few samples and a queue seen once prove nothing: %+v", q.Fix)
	}
}

func TestTopQueries_diskBound(t *testing.T) {
	ev := topCase(t)
	ev.Report.Advice = nil
	// PostgreSQL files the wait for a block that another session reads under IPC.
	class, event := model.CountedWait("IPC", "BufferIo")
	ev.Live = liveSample(model.QueryWaitCount{QueryID: 7, Class: "IO", Event: "DataFileRead", Samples: 30},
		model.QueryWaitCount{QueryID: 7, Class: class, Event: event, Samples: 5}, model.QueryWaitCount{QueryID: 7, Class: model.NoWait, Samples: 15})
	q := one(t, ev)
	if c := q.Waits.Classes[0]; c.Class != "IO" || c.Samples != 35 || c.Share != 0.7 || c.TopEvent != "DataFileRead" || !q.Waits.Enough ||
		!strings.Contains(q.Waits.Comment, "disk-bound") {
		t.Errorf("%+v", q.Waits)
	}
	if q.Fix.Result != FixNothing || q.Fix.Blocker != nil {
		t.Errorf("%+v", q.Fix)
	}
}

func TestTopQueries_healthy(t *testing.T) {
	ev := topCase(t)
	ev.Report.Advice, ev.Plans[7] = nil, topPlan(t, indexPlan)
	ev.Snapshot.Queries.Top[0].MeanMS = 0.02
	q := one(t, ev)
	if q.Plan.Comment != "It finds its rows through an index." || *q.Plan.RowsRead != 1 {
		t.Errorf("%+v", q.Plan)
	}
	if q.Fix.Result != FixNothing || len(q.Fix.NotChecked) != 0 || q.Fix.Comment != "The advisors found nothing to fix here." {
		t.Errorf("%+v", q.Fix)
	}
	if !strings.Contains(q.Load.Comment, "number of calls") {
		t.Errorf("%+v", q.Load)
	}
}

// Finding nothing is only good news when everything was looked at.
func TestTopQueries_nothingFoundNamesTheGaps(t *testing.T) {
	for want, change := range map[string]func(*TopEvidence){
		"hypopg": func(ev *TopEvidence) { ev.Advisors = Evidence{PlannerNote: "no hypopg"} },
		"permission denied": func(ev *TopEvidence) {
			ev.Advisors.Unplanned = []advisor.Unplanned{{QueryID: 7, Reason: advisor.ReasonPermission}}
		},
		"plain SELECTs only":   func(ev *TopEvidence) { ev.Advisors.Planned = map[int64]bool{} },
		"run ANALYZE":          func(ev *TopEvidence) { ev.Advisors.Planned, ev.Advisors.Stale = nil, map[int64]bool{7: true} },
		"another session":      func(ev *TopEvidence) { ev.Live.Looks = nil },
		"advisors did not run": func(ev *TopEvidence) { ev.Report = nil },
	} {
		ev := topCase(t)
		ev.Report.Advice = nil
		change(&ev)
		q := one(t, ev)
		if got := strings.Join(q.Fix.NotChecked, "; "); q.Fix.Result != FixNothing || !strings.Contains(got, want) || !strings.Contains(q.Fix.Comment, "not everything") {
			t.Errorf("want %q: %+v", want, q.Fix)
		}
	}
}

func TestTopQueries_tooFewSamples(t *testing.T) {
	ev := topCase(t)
	// All locks, but four samples prove nothing, so the index stays.
	ev.Live = liveSample(model.QueryWaitCount{QueryID: 7, Class: "Lock", Samples: 4})
	q := one(t, ev)
	if q.Waits.Enough || q.Waits.Samples != 4 || !strings.Contains(q.Waits.Comment, "Too few samples") || q.Fix.Result != FixFound {
		t.Errorf("%+v %+v", q.Waits, q.Fix)
	}
	ev.Live = liveSample(model.QueryWaitCount{QueryID: 8, Class: "IO", Samples: 400})
	if q := one(t, ev); q.Waits.Samples != 0 || !strings.Contains(q.Waits.Comment, "not running") {
		t.Errorf("another query's waits are not its own: %+v", q.Waits)
	}
	ev.Live = nil
	if q := one(t, ev); q.Waits.Source != "" || !strings.Contains(q.Waits.Comment, "unknown") {
		t.Errorf("%+v", q.Waits)
	}
	ev = topCase(t)
	ev.Snapshot.Server.VersionNum = 130000
	if q := one(t, ev); !strings.Contains(q.Waits.Comment, "version 14") {
		t.Errorf("%+v", q.Waits)
	}
}

func TestTopQueries_noStatements(t *testing.T) {
	for _, q := range []*model.Queries{nil, {Section: model.Section{Exactness: model.ExactnessUnavailable, Reason: "pg_stat_statements not enabled — install it"}},
		{Enabled: true, Section: model.Section{Exactness: model.ExactnessUnavailable, Reason: "secret@db.internal"}}} {
		r := TopQueries(TopEvidence{Snapshot: &model.Context{Queries: q}})
		if r.Available || r.Reason == "" || r.Headline == "" || r.Queries == nil || strings.Contains(r.Reason, "secret") {
			t.Errorf("%+v", r)
		}
	}
	r := TopQueries(TopEvidence{Snapshot: &model.Context{Queries: &model.Queries{Enabled: true}}})
	if !r.Available || r.Headline != "No statement has been recorded yet." {
		t.Errorf("an empty list is not a missing extension: %+v", r)
	}
}

func TestTopQueries_noPlanSaysWhy(t *testing.T) {
	ev := topCase(t)
	ev.Plans[7] = TopPlan{Unavailable: "permission denied for table orders"}
	if p := one(t, ev).Plan; p.Unavailable == "" || p.Comment != "No plan: permission denied for table orders." {
		t.Errorf("%+v", p)
	}
}

// Five at most, by total time, with the rows of one statement added up.
func TestSelectTop(t *testing.T) {
	c := &model.Context{Queries: &model.Queries{Enabled: true, TotalExecMS: 1000}}
	for i, ms := range []float64{200, 190, 180, 110, 60, 50} {
		c.Queries.Top = append(c.Queries.Top, model.QueryStat{QueryID: int64(i + 1), Calls: 1, TotalMS: ms})
	}
	c.Queries.Top = append(c.Queries.Top, model.QueryStat{QueryID: 6, Calls: 3, TotalMS: 45}) // as another user
	r := TopQueries(TopEvidence{Snapshot: c})
	if len(r.Queries) != 5 || r.Queries[4].QueryID != "6" || r.Queries[4].Load.Calls != 4 || r.Queries[4].Load.MeanMS != 23.75 {
		t.Errorf("%+v", r.Queries)
	}
	if r.Headline != "The top 5 queries take 78% of all execution time." { // 775 of 1000 ms
		t.Error(r.Headline)
	}
}
