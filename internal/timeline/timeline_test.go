package timeline

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

// period is [t0+from, t0+to) in minutes at t0+now, collected since t0-10h.
func period(t *testing.T, now, from, to int, edit func(*Kept)) *Period {
	t.Helper()
	k := Kept{StartedAt: ptr(at(-600)), LastEnd: ptr(at(now))}
	if edit != nil {
		edit(&k)
	}
	p, err := NewPeriod(at(now), Range{at(from), at(to)}, k)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func minutes(from, to int, covered float64) (rows []CoverageRow) {
	for i := from; i < to; i++ {
		rows = append(rows, CoverageRow{At: at(i), Covered: covered, Polls: 6})
	}
	return rows
}

func TestResolutionAndStep(t *testing.T) {
	for _, c := range []struct {
		name             string
		hours            int
		kept             func(*Kept)
		res, step, count int
	}{
		{"an hour", 1, nil, 60, 60, 60},
		{"three hours", 3, nil, 60, 120, 90},
		{"a day", 24, nil, 60, 900, 96},
		{"a week in minutes", 168, nil, 60, 7200, 84},
		{"a week for a store that reads minutes for a day at most", 168, func(k *Kept) { k.MaxMinuteSeconds = 86400 }, 3600, 7200, 84},
		{"minutes are gone for its beginning", 3, func(k *Kept) { k.MinutesFrom = at(-120) }, 3600, 3600, 3},
	} {
		p := period(t, 0, -60*c.hours, 0, c.kept)
		if p.Resolution != int64(c.res) || p.Step != int64(c.step) || p.Points != c.count {
			t.Errorf("%s: resolution %d, step %d, %d points; want %d, %d, %d", c.name, p.Resolution, p.Step, p.Points, c.res, c.step, c.count)
		}
	}
}

func TestEndOfThePeriod(t *testing.T) {
	last := func(min float64) func(*Kept) {
		return func(k *Kept) { k.LastEnd = ptr(t0.Add(time.Duration(min * float64(time.Minute)))) }
	}
	for _, c := range []struct {
		name     string
		to       int
		kept     func(*Kept)
		end      time.Time
		observed time.Time
	}{
		{"the future was not missed", 60, last(-30), at(0), at(0)},
		{"an open minute of a running collector", 0, last(-2), at(-2), at(-2)},
		{"a batch that ends inside a minute", 0, last(-1.5), at(-1), t0.Add(-90 * time.Second)},
		{"a collector that stopped", 0, last(-4), at(0), at(0)},
		{"a source clock ahead of ours", 2, last(2), at(2), at(2)},
		{"a period in the past", -60, last(-2), at(-60), at(-60)},
	} {
		if p := period(t, 0, -120, c.to, c.kept); !p.Range.To.Equal(c.end) || !p.ObservedTo.Equal(c.observed) {
			t.Errorf("%s: ends %v, observed to %v; want %v, %v", c.name, p.Range.To, p.ObservedTo, c.end, c.observed)
		}
	}
	// Hours stay whole, so that the period before is made of whole hours too.
	p := period(t, 30, -90, 30, func(k *Kept) { k.MinutesFrom, k.LastEnd = at(-60), ptr(at(29)) })
	if !p.Range.From.Equal(at(-120)) || !p.Range.To.Equal(at(60)) || !p.ObservedTo.Equal(at(29)) || !p.Previous.From.Equal(at(-300)) {
		t.Errorf("%+v", p)
	}
}

func TestWhatIsKeptBoundsThePeriod(t *testing.T) {
	clip := func(k *Kept) { k.From, k.Clip, k.MinutesFrom = at(-90), true, at(600) }
	if p := period(t, 0, -300, 0, clip); !p.Range.From.Equal(at(-60)) || p.Previous.Code != PreviousNotKept {
		t.Errorf("a bucket that began outside is shown: %+v", p)
	}
	if p := period(t, 0, -300, 0, func(k *Kept) { k.From = at(-90) }); !p.Range.From.Equal(at(-300)) {
		t.Errorf("clipped without being asked: %+v", p.Range)
	}
	k := Kept{StartedAt: ptr(at(-600)), From: at(-90), Clip: true}
	for name, r := range map[string]Range{"reversed": {at(-1), at(-2)}, "in the future": {at(5), at(9)}, "before what is kept": {at(-300), at(-200)}} {
		if p, err := NewPeriod(t0, r, k); err == nil {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

func TestPreviousPeriod(t *testing.T) {
	for _, c := range []struct {
		name string
		kept func(*Kept)
		row  *CoverageRow
		code string
	}{
		{"comparable", nil, &CoverageRow{Covered: 1800}, ""},
		{"nobody watched", nil, nil, PreviousUnobserved},
		{"started in its middle", func(k *Kept) { k.StartedAt = ptr(at(-90)) }, nil, PreviousNotStarted},
		{"nothing was ever collected", func(k *Kept) { k.StartedAt = nil }, nil, PreviousNotStarted},
		{"past retention", func(k *Kept) { k.From = at(-119) }, nil, PreviousNotKept},
		{"other resolution", func(k *Kept) { k.MinutesFrom = at(-60) }, nil, PreviousHourly},
	} {
		p := period(t, 0, -60, 0, c.kept)
		if wanted := c.code == "" || c.code == PreviousUnobserved; wanted != (p.Previous.Code == "") {
			t.Errorf("%s: before the rows the code is %q", c.name, p.Previous.Code)
		}
		p.Observe(Observed{Rows: minutes(-60, 0, 60), Previous: c.row})
		v := p.Previous
		if v.Code != c.code || v.Available != (c.code == "") || (v.Reason == "") != v.Available {
			t.Errorf("%s: %+v", c.name, v)
		}
		if l := p.Load(LoadRows{Rows: []LoadRow{{Class: "IO", Seconds: 60}}}); (l.PreviousAAS != nil) != v.Available {
			t.Errorf("%s: previous load %v", c.name, l.PreviousAAS)
		}
	}
}

func TestGapsSayWhy(t *testing.T) {
	p := period(t, 0, -10, 0, func(k *Kept) { k.StartedAt, k.LastEnd = ptr(at(-8)), ptr(t0.Add(-30*time.Second)) })
	p.Observe(Observed{Absent: "nothing arrived", Rows: []CoverageRow{
		{At: at(-7), Covered: 30}, {At: at(-6), Reason: "source_unreachable"}, {At: at(-5), Reason: "error: canceled"}, {At: at(-4)}},
		Explain: []Explanation{{Range{at(-3), at(-2)}, "a known loss"}}})
	var got []string
	for _, g := range p.Gaps {
		got = append(got, g.Code+"="+g.Reason+" "+g.To.Sub(g.From).String())
	}
	want := []string{"not_started=collection had not started 2m0s", "not_running=nothing arrived 1m0s", "source_unreachable=the database could not be reached 1m0s",
		"error=error: canceled 1m0s", "no_poll=no successful poll 1m0s", "explained=a known loss 1m0s", "not_running=nothing arrived 1m30s"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if p.Coverage.WallSeconds != 570 || p.Coverage.CoveredSeconds != 30 {
		t.Errorf("%+v", p.Coverage)
	}
}

func TestLoadDividesByObservedTime(t *testing.T) {
	p := period(t, 0, -4, 0, nil)
	p.Observe(Observed{Rows: append(minutes(-4, -2, 60), minutes(-1, 0, 30)...), Previous: &CoverageRow{Covered: 120}})
	rows := []LoadRow{{Step: 0, Class: "IO", Event: "IO:Read", Seconds: 60}, {Step: 1, Class: "none", Seconds: 30}, {Step: 3, Class: "IO", Event: "IO:Write", Seconds: 60}}
	prev := []LoadRow{{Class: "IO", Event: "IO:Read", Seconds: 60}}
	l := p.Load(LoadRows{rows, prev})
	if l.Seconds != 150 || *l.AAS != 1 || *l.PreviousAAS != 0.5 || l.Classes[0].Class != "IO" || l.Classes[0].Share != 0.8 || *l.Classes[1].PreviousAAS != 0 {
		t.Errorf("%+v", l)
	}
	if b := l.Buckets[2]; b.AAS != nil || b.Seconds == nil || !b.Start.Equal(at(-2)) {
		t.Errorf("a gap has a value: %+v", b)
	}
	if b := l.Buckets[3]; *b.AAS != 2 {
		t.Errorf("half a minute was observed: %+v", b)
	}
	w := p.Waits(WaitRows{Rows: rows, Previous: prev, Limit: 2})
	if len(w.Events) != 2 || w.Hidden != 1 || w.Events[0].Event != "IO:Read" || *w.Events[0].PreviousAAS != 0.5 || *w.Events[1].PreviousAAS != 0 {
		t.Errorf("%+v", w)
	}
}

// The collector was updated between the two periods: the same waits must not look
// like a change, and where that cannot be told the answer says so.
func TestOlderRowsCountWaitsForABlockAsIO(t *testing.T) {
	p := period(t, 0, -4, 0, nil)
	p.Observe(Observed{Rows: minutes(-4, 0, 60), Previous: &CoverageRow{Covered: 240}})
	rows := []LoadRow{{Class: "IO", Event: "DataFileRead", Seconds: 40}, {Class: "IO", Event: "IPC:BufferIo", Seconds: 80}}
	prev := []LoadRow{{Class: "IO", Event: "DataFileRead", Seconds: 40}, {Class: "IPC", Event: "BufferIo", Seconds: 80}}
	l := p.Load(LoadRows{rows, prev})
	if len(l.Classes) != 1 || *l.Classes[0].AAS != 0.5 || *l.Classes[0].PreviousAAS != 0.5 || l.Remark != "" {
		t.Errorf("%+v", l)
	}
	if l := p.Load(LoadRows{prev, rows}); l.Buckets[0].Seconds["IO"] != 120 {
		t.Errorf("%+v", l.Buckets[0])
	}
	if w := p.Waits(WaitRows{Rows: rows, Previous: prev}).Events; len(w) != 2 || w[0].Event != "IPC:BufferIo" || *w[0].AAS != *w[0].PreviousAAS {
		t.Errorf("%+v", w)
	}
	if l := p.Load(LoadRows{rows, []LoadRow{{Class: "IPC", Seconds: 80}}}); l.Remark == "" {
		t.Error("nobody knows what the IPC row was, and the answer does not say so")
	}
}

func queries(t *testing.T, in QueryRows) *Queries {
	t.Helper()
	p := period(t, 0, -60, 0, nil)
	p.Observe(Observed{Rows: minutes(-60, 0, 60), Previous: &CoverageRow{Covered: 3600}})
	q, err := p.Queries(in)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestNestedStatementsCountOnce(t *testing.T) {
	q := queries(t, QueryRows{
		Counters: []CounterRow{{QueryID: "1", TopLevel: true, Calls: 10, TotalMS: 100}, {QueryID: "2", Calls: 50, TotalMS: 90}, {QueryID: "2", TopLevel: true, Calls: 1, TotalMS: 5}},
		Previous: []CounterRow{{QueryID: "2", Calls: 5, TotalMS: 45}},
		Load:     []LoadRow{{Class: "none", QueryID: "2", Seconds: 3}}})
	if q.TotalMS != 105 || q.RemainderMS != 0 || len(q.Top) != 3 {
		t.Fatalf("%+v", q)
	}
	if top := q.Top[0]; top.QueryID != "2" || !top.TopLevel || top.LoadSeconds != 3 || top.PreviousCalls != nil {
		t.Errorf("%+v", top)
	}
	if nested := q.Top[2]; nested.TopLevel || *nested.MeanMS != 1.8 || *nested.PreviousMeanMS != 9 {
		t.Errorf("%+v", nested)
	}
}

func TestUnknownCountersAreNull(t *testing.T) {
	q := queries(t, QueryRows{Texts: map[string]string{"5": "SELECT 1"},
		Counters: []CounterRow{{QueryID: "5", TopLevel: true, Partial: true}}, // carried only the text
		Load:     []LoadRow{{Class: "IO", Event: "IO:Read", QueryID: "5", Seconds: 2}, {Class: "none", QueryID: "5", Seconds: 9}, {Class: "IO", Seconds: 1}}})
	if q.StatementsAvailable || q.UnattributedSeconds != 1 || q.RemainderSeconds != 0 {
		t.Errorf("%+v", q)
	}
	if x := q.Top[0]; x.Calls != nil || x.TotalMS != nil || x.MeanMS != nil || x.Partial || x.TopWait != "IO:Read" || x.LoadShare != 11.0/12 {
		t.Errorf("%+v", x)
	}
}

func TestHousekeepingFoldedRowsAndOrder(t *testing.T) {
	in := QueryRows{Texts: map[string]string{"1": "COMMIT", "2": "begin", "3": "SELECT 1", "4": "SELECT 2"},
		Load: []LoadRow{{Class: "WAL", Event: "IO:WALSync", QueryID: "1", Seconds: 50}, {Class: "none", QueryID: "2", Seconds: 1}, {Class: "none", QueryID: FoldedID, Seconds: 49}},
		Counters: []CounterRow{{QueryID: "2", TopLevel: true, Calls: 9, TotalMS: 1}, {QueryID: "3", TopLevel: true, Calls: 1, TotalMS: 30}, {QueryID: "4", TopLevel: true, Calls: 60, TotalMS: 60},
			{QueryID: FoldedID, TopLevel: true, Calls: 7, TotalMS: 11}}}
	ids := func(q *Queries) (s string) {
		for _, x := range q.Top {
			s += x.QueryID
		}
		return s
	}
	q := queries(t, in)
	if ids(q) != "143" || q.HiddenHousekeeping != 1 || q.LoadSeconds != 100 || q.RemainderSeconds != 50 || q.RemainderMS != 12 || q.Top[0].TopWait != "WAL:IO:WALSync" {
		t.Errorf("%s %+v", ids(q), q)
	}
	for sort, want := range map[string]string{"mean_ms": "341", "calls": "431", "total_ms": "431"} {
		if in.Sort = sort; ids(queries(t, in)) != want {
			t.Errorf("by %s: %s, want %s", sort, ids(queries(t, in)), want)
		}
	}
	in.Sort, in.All = "", true
	if got := ids(queries(t, in)); got != "1243" {
		t.Errorf("all: %s", got)
	}
	in.All, in.QueryID = false, "2"
	if got := queries(t, in); ids(got) != "2" || got.HiddenHousekeeping != 0 || got.RemainderSeconds != 99 {
		t.Errorf("one: %+v", got)
	}
}

func TestStatementCourse(t *testing.T) {
	p := period(t, 0, -3, 0, nil)
	p.Observe(Observed{Rows: append(minutes(-3, -2, 60), minutes(-1, 0, 60)...)})
	x := p.Statement(StatementRows{Load: []LoadRow{{Step: 0, Seconds: 30}, {Step: 9, Seconds: 30}},
		Counters: []CounterRow{{Step: 0, Calls: 2, TotalMS: 5, TopLevel: true}, {Step: 0, Calls: 2, TotalMS: 5}, {Step: 2}}})
	if *x[0].AAS != 0.5 || *x[0].Calls != 4 || *x[0].MeanMS != 2.5 || x[1].AAS != nil || x[1].Calls != nil || *x[2].AAS != 0 || x[2].Calls != nil {
		t.Errorf("%+v", x)
	}
}

func TestMetricsAverageOverMeasuredTime(t *testing.T) {
	p := period(t, 0, -2, 0, nil)
	p.Observe(Observed{Rows: minutes(-2, 0, 60), Previous: &CoverageRow{Covered: 60}})
	s := p.Metrics([]SeriesRow{
		{Name: "pg_sessions", Dims: map[string]string{"state": "idle"}, Value: ptr(4.0), Max: ptr(9.0), PreviousValue: ptr(2.0), Points: []*float64{ptr(3.0), nil}},
		{Name: "pg_commits", Value: ptr(600.0), Seconds: ptr(60.0), PreviousValue: ptr(5.0), Points: []*float64{ptr(600.0), ptr(1.0)}, PointSeconds: []*float64{ptr(60.0), nil}},
		{Name: "pg_rollbacks", PreviousValue: ptr(1.0)}, {Name: "made_up", Value: ptr(1.0)}})
	if len(s) != 2 || s[0].Name != "pg_commits" || s[1].Dim() != "idle" {
		t.Fatalf("%+v", s)
	}
	if c := s[0]; *c.Average != 10 || *c.Total != 600 || c.Previous != nil || *c.Points[0] != 10 || c.Points[1] != nil || !c.PerSecond || c.Unit != "transactions" {
		t.Errorf("%+v", c)
	}
	if g := s[1]; *g.Average != 4 || *g.Max != 9 || *g.Previous != 2 || g.Total != nil || *g.Points[0] != 3 || g.Points[1] != nil {
		t.Errorf("%+v", g)
	}
}

func TestPlansMarkAChangedShape(t *testing.T) {
	plan := func(id string, min int, q, hash string) Plan {
		return Plan{PlanID: id, ObservedAt: at(min), QueryID: q, StructureHash: hash}
	}
	got := Plans(PlanRows{Rows: []Plan{plan("d", 4, "7", "new"), plan("c", 3, "7", "new"), plan("x", 3, "", "z"), plan("b", 2, "7", "old"), plan("w", 1, "", "y")},
		Before: []Plan{plan("a", 1, "7", "older"), plan("e", 0, "8", "s")}})
	var prev []string
	for _, p := range got {
		prev = append(prev, p.PlanID+p.PreviousPlan)
	}
	if want := []string{"d", "cb", "x", "ba", "w"}; !slices.Equal(prev, want) {
		t.Errorf("%v, want %v", prev, want)
	}
}

func TestLogsAndHost(t *testing.T) {
	rows := []LogRow{{"database", "error", "ERROR", 3}, {"cluster", "checkpoint", "LOG", 5}}
	if c := Logs(LogRows{Rows: rows}); c.Total != 3 || c.ClusterHidden != 5 || len(c.ByCategory) != 1 {
		t.Errorf("%+v", c)
	}
	if c := Logs(LogRows{Rows: rows, Cluster: true}); c.Total != 8 || c.ClusterHidden != 0 || c.BySeverity["LOG"] != 5 {
		t.Errorf("%+v", c)
	}
	if h := Host(HostRows{}); h.Available {
		t.Error("a host out of nothing")
	}
	a, b := HostSource{"linux_proc", "host"}, HostSource{"cloudwatch", "vm"}
	if h := Host(HostRows{Sources: []HostSource{a, a}}); !h.Available || h.Mixed {
		t.Errorf("%+v", h)
	}
	if h := Host(HostRows{Sources: []HostSource{a, b}}); !h.Mixed {
		t.Errorf("%+v", h)
	}
}

func TestAnswer(t *testing.T) {
	q := Request{Now: t0, Requested: Range{at(-60), t0}, Kept: Kept{StartedAt: ptr(at(-600)), LastEnd: ptr(t0)}}
	first, err := Answer(q)
	if err != nil || first.Period.Points != 60 || first.Period.Previous.Code != "" || first.Load != nil {
		t.Fatalf("%+v %v", first, err)
	}
	q.Observed = &Observed{Rows: minutes(-60, 0, 60), Previous: &CoverageRow{Covered: 3600}}
	q.Load, q.Plans, q.Metrics, q.Logs = &LoadRows{}, &PlanRows{}, &[]SeriesRow{}, &LogRows{}
	q.Queries = &QueryRows{}
	for i := range 60 {
		q.Queries.Load = append(q.Queries.Load, LoadRow{Class: "none", QueryID: strings.Repeat("9", i%7+1), Seconds: 0.1 * float64(i)})
		q.Load.Rows = append(q.Load.Rows, LoadRow{Step: i, Class: []string{"IO", "none", "WAL"}[i%3], Seconds: math.Sqrt(float64(i))})
	}
	doc := func() string {
		r, err := Answer(q)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(r)
		return string(b)
	}
	one := doc()
	for range 20 {
		if doc() != one {
			t.Fatal("the same request has two answers")
		}
	}
	for _, want := range []string{`"plans":[]`, `"metrics":[]`, `"by_category":{}`, `"gaps":[]`} {
		if !strings.Contains(one, want) {
			t.Errorf("an empty section lacks %s", want)
		}
	}
	if !reflect.DeepEqual(first.Period.Range, Range{at(-60), t0}) {
		t.Errorf("%+v", first.Period)
	}

	for name, edit := range map[string]func(*Request){
		"no time":               func(q *Request) { q.Now = time.Time{} },
		"too many rows":         func(q *Request) { q.Load = &LoadRows{Rows: make([]LoadRow, MaxRows+1)} },
		"an unknown wait class": func(q *Request) { q.Load = &LoadRows{Rows: []LoadRow{{Class: "CPU"}}} },
		"a negative counter":    func(q *Request) { q.Queries = &QueryRows{Counters: []CounterRow{{QueryID: "1", Calls: -1}}} },
		"an unknown order":      func(q *Request) { q.Queries = &QueryRows{Sort: "p99"} },
		"an endless period":     func(q *Request) { q.Requested.From = time.Time{} },
		"no coverage":           func(q *Request) { q.Observed = nil },
	} {
		bad := q
		edit(&bad)
		if _, err := Answer(bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
