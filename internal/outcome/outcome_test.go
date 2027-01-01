package outcome

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/timeline"
)

var applied = time.Date(2026, 3, 10, 9, 30, 20, 0, time.UTC)

func at(d time.Duration) time.Time { return applied.Add(d) }

// indexFix is an index on orders for statement 7, applied at a known moment.
func indexFix() Fix {
	return Fix{ID: "fix_1", Kind: CreateIndex, Object: "public.orders.orders_customer_idx", Table: "public.orders", QueryIDs: []string{"7"},
		AppliedAt: ptr(applied), AppliedSource: SourceUser, State: StateApplied}
}

// load is what one statement does in each second and call.
type load struct {
	perSec     float64
	ms, blocks float64
	rows, wal  float64
	partial    bool
	missing    bool
	wobble     float64
}

// ask builds the request of a store with these loads before and after the change.
func ask(t *testing.T, f Fix, check string, before, after map[string]func(i int) load, edit func(*Request)) *Report {
	t.Helper()
	started := applied.Add(-30 * 24 * time.Hour)
	q := Request{Now: applied.Add(8 * 24 * time.Hour), Fix: f, Check: check, Kept: timeline.Kept{StartedAt: &started, LastEnd: ptr(applied.Add(8 * 24 * time.Hour))},
		Statements: []Statement{{"7", "SELECT * FROM orders WHERE customer_id = $1"}, {"9", "INSERT INTO orders (customer_id) VALUES ($1)"}},
		Changes:    &Changes{Watched: &timeline.Range{From: started, To: applied.Add(8 * 24 * time.Hour)}, Events: []Change{}},
		Index:      []IndexReading{{At: at(40 * time.Minute), Scans: ptr(int64(900)), Bytes: ptr(int64(3 << 20))}}}
	first, err := Evaluate(q)
	if err != nil {
		t.Fatal(err)
	}
	if first.Periods == nil {
		return first
	}
	rows := func(rg timeline.Range, by map[string]func(int) load) *Rows {
		out := &Rows{}
		step := seconds(first.Periods.StepSeconds)
		for i, from := 0, rg.From; from.Before(rg.To); i, from = i+1, from.Add(step) {
			secs := min(step, rg.To.Sub(from)).Seconds()
			x := Interval{At: from, StatementSeconds: ptr(secs), Counters: []timeline.CounterRow{}}
			gone := false
			for id, of := range by {
				l := of(i)
				if gone = gone || l.missing; gone {
					break
				}
				n := l.perSec * secs
				ms := l.ms * (1 + l.wobble*float64(i%3-1))
				x.Counters = append(x.Counters, timeline.CounterRow{QueryID: id, TopLevel: true, Calls: int64(n), TotalMS: n * ms, Rows: int64(n * l.rows),
					SharedHit: int64(n * l.blocks), WALBytes: int64(n * l.wal), Partial: l.partial})
			}
			if !gone {
				out.Intervals = append(out.Intervals, x)
			}
		}
		return out
	}
	q.Before, q.After = rows(first.Periods.Before, before), rows(first.Periods.After, after)
	if first.Periods.JustAhead != nil {
		q.JustAhead = rows(*first.Periods.JustAhead, before)
	}
	if edit != nil {
		edit(&q)
	}
	r, err := Evaluate(q)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Evaluate(q)
	if x, _ := json.Marshal(r); err != nil || string(x) != string(func() []byte { y, _ := json.Marshal(again); return y }()) {
		t.Error("the same request has two answers")
	}
	return r
}

func always(l load) func(int) load { return func(int) load { return l } }

func one(l load) map[string]func(int) load { return map[string]func(int) load{"7": always(l)} }

func (r *Report) has(code string) bool {
	return slices.ContainsFunc(r.Reasons, func(x Reason) bool { return x.Code == code })
}

var (
	slow = load{perSec: 1, ms: 40, blocks: 4000, rows: 20, wobble: 0.1}
	fast = load{perSec: 1, ms: 0.4, blocks: 25, rows: 20, wobble: 0.1}
)

func TestVerdicts(t *testing.T) {
	event := func(kind, object string, d time.Duration) Change {
		return Change{Kind: kind, Object: object, After: at(d), Before: at(d + 30*time.Minute)}
	}
	with := func(l load, f func(*load)) load { f(&l); return l }
	config := Fix{ID: "fix_1", Kind: SetConfig, Object: "work_mem", QueryIDs: []string{"7"}, AppliedAt: ptr(applied), AppliedSource: SourceCI, State: StateApplied}
	for _, c := range []struct {
		name          string
		fix           Fix
		check         string
		before, after load
		edit          func(*Request)
		verdict       string
		credit        string
		codes         []string
		without       string
	}{
		{name: "a useful index", before: slow, after: fast, verdict: Confirmed, credit: CreditOnly, codes: []string{"faster", "index_used", "index_size", "blocks_changed"}, without: "other_time_of_day"},
		{name: "after a day", check: "24h", before: slow, after: fast, verdict: Confirmed, credit: CreditOnly, codes: []string{"faster"}},
		{name: "after a week", check: "7d", before: slow, after: fast, verdict: Confirmed, credit: CreditOnly, codes: []string{"faster"}},
		{name: "a useless index", before: slow, after: slow, verdict: NoChange, codes: []string{"same_time"}},
		{name: "a useless index that is never scanned", before: slow, after: slow, edit: func(q *Request) { q.Index[0].Scans = ptr(int64(0)) }, verdict: NoChange, codes: []string{"same_time", "index_unused"}},
		{name: "slower", before: slow, after: with(slow, func(l *load) { l.ms, l.blocks = 90, 9000 }), verdict: Worse, credit: CreditOnly, codes: []string{"slower"}},
		{name: "ten percent is a normal day", before: slow, after: with(slow, func(l *load) { l.ms = 36 }), verdict: NoChange},
		{name: "microseconds", before: with(slow, func(l *load) { l.ms = 0.05 }), after: with(slow, func(l *load) { l.ms = 0.02 }), verdict: NoChange},
		{name: "low traffic", before: with(slow, func(l *load) { l.perSec = 0.02 }), after: with(fast, func(l *load) { l.perSec = 0.02 }), verdict: Inconclusive, codes: []string{"too_few_calls"}},
		{name: "did not run at all", before: load{}, after: load{}, verdict: Inconclusive, codes: []string{"not_seen"}},
		{name: "faster without a scan of the index", before: slow, after: fast, edit: func(q *Request) { q.Index[0].Scans = ptr(int64(0)) }, verdict: NoChange, codes: []string{"index_unused"}},
		{name: "nobody read the index", before: slow, after: fast, edit: func(q *Request) { q.Index = nil }, verdict: Inconclusive, codes: []string{"index_use_unknown"}},
		{name: "the index was read too soon", before: slow, after: fast, edit: func(q *Request) {
			q.Index = []IndexReading{{At: at(time.Minute), Scans: ptr(int64(0))}}
		}, verdict: Inconclusive, codes: []string{"index_use_unknown"}},
		{name: "scans before a statistics reset count", before: slow, after: fast, edit: func(q *Request) {
			q.Index = []IndexReading{{At: at(20 * time.Minute), Scans: ptr(int64(50))}, {At: at(50 * time.Minute), Scans: ptr(int64(0))}}
		}, verdict: Confirmed, credit: CreditOnly},
		{name: "faster because it reads from memory", before: slow, after: with(slow, func(l *load) { l.ms = 5 }), verdict: Inconclusive, codes: []string{"same_work"}},
		{name: "faster because it returns less", before: slow, after: with(fast, func(l *load) { l.rows = 2 }), verdict: Inconclusive, codes: []string{"rows_changed", "other_work"}},
		{name: "slower because it returns more", before: slow, after: with(slow, func(l *load) { l.rows, l.ms, l.blocks = 90, 160, 16000 }), verdict: Inconclusive, codes: []string{"rows_changed", "other_work"}},
		{name: "more calls are neither", before: slow, after: with(slow, func(l *load) { l.perSec = 9 }), verdict: NoChange, codes: []string{"calls_changed"}},
		{name: "fewer calls are neither", before: with(slow, func(l *load) { l.perSec = 9 }), after: with(slow, func(l *load) { l.perSec = 1 }), verdict: NoChange, codes: []string{"calls_changed"}},
		{name: "a setting", fix: config, before: slow, after: with(slow, func(l *load) { l.ms = 10 }), verdict: Confirmed, credit: CreditOnly},
		{name: "a setting while the traffic fell", fix: config, before: with(slow, func(l *load) { l.perSec = 9 }), after: with(slow, func(l *load) { l.ms = 10 }), verdict: Inconclusive, codes: []string{"other_traffic"}},
		{name: "a setting and an index", fix: config, before: slow, after: with(slow, func(l *load) { l.ms = 10 }), edit: func(q *Request) {
			q.Changes.Events = []Change{event("config.changed", "work_mem", -20*time.Minute), event("schema.index_created", "public.orders.x", -2*time.Hour)}
		}, verdict: Inconclusive, codes: []string{"other_change", "other_explanation"}},
		{name: "a setting that nobody watched", fix: config, before: slow, after: with(slow, func(l *load) { l.ms = 10 }), edit: func(q *Request) { q.Changes = nil }, verdict: Inconclusive, codes: []string{"changes_unknown"}},
		{name: "two indexes at once", before: slow, after: fast, edit: func(q *Request) {
			q.Changes.Events = []Change{event("schema.index_created", "public.orders.orders_customer_idx", -20*time.Minute), event("schema.index_created", "public.orders.orders_day_idx", -20*time.Minute)}
		}, verdict: Confirmed, credit: CreditShared, codes: []string{"other_change", "shared_credit"}},
		{name: "an index that nobody watched the rest of", before: slow, after: fast, edit: func(q *Request) { q.Changes.Watched = nil }, verdict: Confirmed, credit: CreditUnknown, codes: []string{"changes_unknown"}},
		{name: "a reset explains no speed", before: slow, after: fast, edit: func(q *Request) {
			q.Changes.Events = []Change{{Kind: "stats.reset", After: at(-20 * time.Hour), Before: at(-20 * time.Hour)}}
		}, verdict: Confirmed, credit: CreditOnly, codes: []string{"other_change"}},
		{name: "dropped again", before: slow, after: slow, edit: func(q *Request) {
			q.Changes.Events = []Change{event("schema.index_dropped", "public.orders.orders_customer_idx", 10*time.Minute)}
		}, verdict: Inconclusive, codes: []string{"undone"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.fix.ID == "" {
				c.fix = indexFix()
			}
			if c.check == "" {
				c.check = "1h"
			}
			r := ask(t, c.fix, c.check, one(c.before), one(c.after), c.edit)
			if r.Verdict != c.verdict || r.Credit != c.credit {
				t.Errorf("%s %s\n%+v", r.Verdict, r.Credit, r.Reasons)
			}
			for _, code := range c.codes {
				if !r.has(code) {
					t.Errorf("no reason %s in %+v", code, r.Reasons)
				}
			}
			if c.without != "" && r.has(c.without) {
				t.Errorf("%s was not expected", c.without)
			}
		})
	}
}

// The periods are equal, a whole number of days apart, and clear of the change.
func TestPeriods(t *testing.T) {
	f := indexFix()
	f.BeganAt = ptr(applied.Add(-25 * time.Minute)) // seen by an inspection
	for _, c := range Defaults.Checks {
		for _, minutes := range []time.Time{{}, applied} {
			p, why := c.periods(&f, timeline.Kept{MinutesFrom: minutes})
			if c.Name == "1h" && !minutes.IsZero() {
				if why == nil || why.Code != "hourly_only" {
					t.Errorf("five minutes from hourly sums: %+v", why)
				}
				continue
			}
			if why != nil {
				t.Fatal(why)
			}
			if p.After.From.Sub(p.Before.From) != seconds(c.BackSeconds) || p.After.Seconds() != p.Before.Seconds() {
				t.Errorf("%s: %+v", c.Name, p)
			}
			if p.Before.To.After(f.BeganAt.Add(-5*time.Minute)) || p.After.From.Before(applied.Add(5*time.Minute)) || p.After.To.After(c.Due(&f)) {
				t.Errorf("%s runs into the change: %+v", c.Name, p)
			}
			if !minutes.IsZero() && (p.Resolution != 3600 || p.Before.From.Minute()+p.Before.To.Minute() != 0) {
				t.Errorf("%s splits an hour: %+v", c.Name, p)
			}
			if a := p.JustAhead; (a != nil) != (c.Name == "1h") || a != nil && (a.To.After(f.BeganAt.Add(-5*time.Minute)) || a.Seconds() != p.After.Seconds()) {
				t.Errorf("%s: just ahead %+v", c.Name, a)
			}
		}
	}
	f.BeganAt = ptr(applied.Add(-14 * time.Hour))
	if _, why := Defaults.Checks[1].periods(&f, timeline.Kept{}); why == nil || why.Code != "moment_unknown" {
		t.Errorf("%+v", why)
	}
}

func TestMissingIsNeverAnImprovement(t *testing.T) {
	gone := func(from int, l load) map[string]func(int) load {
		return map[string]func(int) load{"7": func(i int) load { x := l; x.missing = i >= from; return x }}
	}
	// Nothing after the first interval: the collector stopped.
	r := ask(t, indexFix(), "1h", one(slow), gone(2, fast), nil)
	if r.Verdict != Inconclusive || !r.has("not_observed") || !r.has("coverage_after") || len(r.Observed.After.Gaps) != 1 || r.Observed.After.Ratio > 0.2 {
		t.Errorf("%s %+v", r.Verdict, r.Reasons)
	}
	// The day before is not there: the time just ahead is used, and that is said.
	r = ask(t, indexFix(), "1h", gone(0, slow), one(fast), func(q *Request) {
		p, _ := Defaults.Checks[0].periods(&q.Fix, q.Kept)
		for i := range 11 {
			q.JustAhead.Intervals = append(q.JustAhead.Intervals, Interval{At: p.JustAhead.From.Add(time.Duration(5*i) * time.Minute), StatementSeconds: ptr(300.0),
				Counters: []timeline.CounterRow{{QueryID: "7", TopLevel: true, Calls: 300, TotalMS: 12000 + float64(i), Rows: 6000, SharedHit: 1200000}}})
		}
	})
	if r.Verdict != Confirmed || !r.has("other_time_of_day") || r.Observed.SameTime || r.Observed.Compared != "just_ahead" {
		t.Errorf("%s %+v", r.Verdict, r.Reasons)
	}
	// Neither is there, and for a day there is no substitute.
	for _, check := range []string{"1h", "24h"} {
		r = ask(t, indexFix(), check, gone(0, slow), one(fast), func(q *Request) { q.JustAhead = nil })
		if r.Verdict != Inconclusive || r.Observed.Before.CoveredSeconds != 0 || r.State != StateApplied {
			t.Errorf("%s: %s %+v", check, r.Verdict, r.Reasons)
		}
	}
	// Seconds that nobody knows are not observed.
	r = ask(t, indexFix(), "1h", one(slow), one(fast), func(q *Request) {
		for i := range q.After.Intervals {
			q.After.Intervals[i].StatementSeconds = nil
		}
	})
	if r.Verdict != Inconclusive || r.Observed.After.CoveredSeconds != 0 {
		t.Errorf("%s %+v", r.Verdict, r.Observed.After)
	}
	// Counters that began again: the interval is left out and named.
	r = ask(t, indexFix(), "1h", one(slow), map[string]func(int) load{"7": func(i int) load { x := slow; x.partial = i%2 == 0; return x }}, nil)
	if r.Verdict != NoChange || r.Observed.Statements[0].Restarted != 6 || !r.has("counters_restarted") {
		t.Errorf("%s %+v", r.Verdict, r.Observed.Statements)
	}
	// One quick interval among slow ones, and a few slow ones that hold the time.
	r = ask(t, indexFix(), "1h", one(slow), map[string]func(int) load{"7": func(i int) load {
		x := fast
		if i >= 8 {
			x = slow
			x.ms = 160
		}
		return x
	}}, nil)
	if r.Verdict != Inconclusive || !r.has("uneven") && !r.has("too_noisy") {
		t.Errorf("%s %+v", r.Verdict, r.Reasons)
	}
}

func TestReturnReopens(t *testing.T) {
	f := indexFix()
	f.State = StateConfirmed
	back := func(from int) map[string]func(int) load {
		return map[string]func(int) load{"7": func(i int) load {
			if i >= from {
				return slow
			}
			return fast
		}}
	}
	if r := ask(t, f, "24h", one(slow), one(slow), nil); r.State != StateReopened || r.Verdict != NoChange || !r.has("reopened") {
		t.Errorf("%s %s", r.State, r.Verdict)
	}
	// Gone for the last day only: the week as a whole still looks faster.
	if r := ask(t, f, "7d", one(slow), back(140), nil); r.State != StateReopened || r.Verdict != NoChange || !r.has("returned") {
		t.Errorf("%s %s %+v", r.State, r.Verdict, r.Reasons)
	}
	// A missing sample is no return.
	silent := map[string]func(int) load{"7": func(int) load { return load{missing: true} }}
	if r := ask(t, f, "24h", one(slow), silent, nil); r.State != StateConfirmed || r.Verdict != Inconclusive {
		t.Errorf("%s %s", r.State, r.Verdict)
	}
	for _, x := range [][3]string{{StateApplied, Confirmed, StateConfirmed}, {StateApplied, NoChange, StateNotConfirmed}, {StateApplied, Worse, StateNotConfirmed}, {StateApplied, Inconclusive, StateApplied},
		{StateNotConfirmed, Confirmed, StateConfirmed}, {StateNotConfirmed, Inconclusive, StateNotConfirmed}, {StateConfirmed, Worse, StateReopened}, {StateConfirmed, Inconclusive, StateConfirmed},
		{StateReopened, Confirmed, StateReopened}, {StateReopened, NoChange, StateReopened}, {StateProposed, Confirmed, StateProposed}} {
		if got := Next(x[0], x[1]); got != x[2] {
			t.Errorf("%s, %s: %s", x[0], x[1], got)
		}
	}
}

func TestSeveralStatements(t *testing.T) {
	f := indexFix()
	f.QueryIDs = []string{"7", "8"}
	rare := load{perSec: 1, ms: 0.5, blocks: 5, rows: 1}
	r := ask(t, f, "1h", map[string]func(int) load{"7": always(slow), "8": always(rare)}, map[string]func(int) load{"7": always(fast), "8": always(rare)}, nil)
	if r.Verdict != Confirmed || r.Statements[1].Outcome != NoChange {
		t.Errorf("%s %+v", r.Verdict, r.Statements)
	}
	r = ask(t, f, "1h", map[string]func(int) load{"7": always(rare), "8": always(slow)}, map[string]func(int) load{"7": always(load{perSec: 1, ms: 0.1, blocks: 1, rows: 1}), "8": always(slow)}, nil)
	if r.Verdict != NoChange || r.Statements[0].Outcome != Confirmed {
		t.Errorf("a small statement spoke for the large one: %s %+v", r.Verdict, r.Statements)
	}
	worse := rare
	worse.ms, worse.blocks = 5, 50
	r = ask(t, f, "1h", map[string]func(int) load{"7": always(slow), "8": always(rare)}, map[string]func(int) load{"7": always(fast), "8": always(worse)}, nil)
	if r.Verdict != Worse {
		t.Errorf("a statement that got slower is hidden: %s", r.Verdict)
	}
}

func TestRewriteAndWrites(t *testing.T) {
	f := Fix{ID: "fix_2", Kind: Rewrite, QueryIDs: []string{"7"}, ReplacedBy: map[string]string{"7": "70"}, AppliedAt: ptr(applied), AppliedSource: SourceCI}
	r := ask(t, f, "1h", one(slow), map[string]func(int) load{"70": always(fast)}, nil)
	if r.Verdict != Confirmed || r.Observed.Statements[0].NewQueryID != "70" || !slices.Equal(r.Read.QueryIDs, []string{"7", "70"}) {
		t.Errorf("%s %+v", r.Verdict, r.Read)
	}
	put := load{perSec: 2, ms: 0.2, blocks: 6, rows: 1, wal: 300}
	more := put
	more.ms, more.wal = 0.3, 450
	r = ask(t, indexFix(), "1h", map[string]func(int) load{"7": always(slow), "9": always(put)}, map[string]func(int) load{"7": always(fast), "9": always(more)}, nil)
	if r.Verdict != Confirmed || !slices.Equal(r.Read.WriteQueryIDs, []string{"9"}) || len(r.Observed.Writes) != 1 {
		t.Fatalf("%s %+v", r.Verdict, r.Read)
	}
	if w := r.Observed.Writes[0]; math.Abs(*w.Before.WALPerCall-300) > 1 || math.Abs(*w.After.WALPerCall-450) > 1 || math.Abs(*w.After.MeanMS-0.3) > 0.01 {
		t.Errorf("%+v", w)
	}
	r = ask(t, indexFix(), "1h", one(slow), one(fast), func(q *Request) { q.Statements = q.Statements[:1] })
	if !slices.ContainsFunc(r.Observed.Unknown, func(s string) bool { return strings.HasPrefix(s, "what writes cost") }) {
		t.Errorf("%q", r.Observed.Unknown)
	}
}

func TestOtherChangesAreListedOnce(t *testing.T) {
	other := Fix{ID: "fix_9", Kind: CreateIndex, Object: "public.orders_day_idx", QueryIDs: []string{"8"}, AppliedAt: ptr(at(-2 * time.Hour)), AppliedSource: SourceUser}
	quiet := Fix{ID: "fix_8", Kind: SetReloption, Object: "public.orders", QueryIDs: []string{"8"}, AppliedAt: ptr(at(-30 * time.Hour)), AppliedSource: SourceUser}
	inside := quiet
	inside.ID, inside.AppliedAt = "fix_7", ptr(at(-3*time.Hour))
	r := ask(t, indexFix(), "1h", one(slow), one(fast), func(q *Request) {
		q.OtherFixes = []Fix{other, quiet, inside, indexFix()}
		e := func(kind, object string, d time.Duration) Change {
			return Change{Kind: kind, Object: object, After: at(d), Before: at(d + 30*time.Minute)}
		}
		q.Changes.Events = []Change{e("schema.index_created", "public.orders.orders_customer_idx", -10*time.Minute), e("schema.index_created", "public.orders.orders_day_idx", -130*time.Minute),
			e("schema.table_created", "public.audit", -5*time.Hour), e("schema.column_created", "public.audit.id", -5*time.Hour), e("config.changed", "work_mem", 10*time.Minute),
			e("schema.index_dropped", "public.orders.old", -40*time.Hour), {Kind: "server.restarted", After: at(-23*time.Hour - 30*time.Minute), Before: at(-23*time.Hour - 30*time.Minute)}}
	})
	var got []string
	for _, x := range r.Observed.Changes {
		s := x.Kind + " " + x.Object + " " + x.Where + " " + x.FixID
		if x.CouldExplain {
			s += "!"
		}
		got = append(got, s)
	}
	want := []string{"server.restarted  before !", "schema.column_created public.audit.id between ", "schema.table_created public.audit between ", "fix.applied public.orders between fix_7!",
		"schema.index_created public.orders.orders_day_idx between fix_9!", "config.changed work_mem after !"}
	if !slices.Equal(got, want) {
		t.Errorf("%q\nwant %q", got, want)
	}
}

func TestProposedIsFoundInTheEvents(t *testing.T) {
	for object, want := range map[string]bool{"public.orders.orders_customer_idx": true, "public.orders_customer_idx": true, "orders_customer_idx": true, "app.orders_customer_idx": false,
		"public.items.orders_customer_idx": false, "public.customer_idx": false, "": false} {
		f := indexFix()
		f.Object, f.Table, f.State, f.AppliedAt, f.AppliedSource, f.ProposedAt = object, "", StateProposed, nil, "", ptr(at(-3*time.Hour))
		c := Change{Kind: "schema.index_created", Object: "public.orders.orders_customer_idx", After: at(-30 * time.Minute), Before: applied}
		old := c
		old.After, old.Before = at(-9*time.Hour), at(-8*time.Hour)
		r, err := Evaluate(Request{Now: at(0), Fix: f, Changes: &Changes{Events: []Change{old, c}}})
		if err != nil {
			t.Fatal(err)
		}
		if (r.Applied != nil) != want || want && (!r.Applied.At.Equal(applied) || r.Applied.Table != "public.orders" || r.State != StateApplied || r.Applied.Source != SourceEvent) {
			t.Errorf("%q: %+v %s", object, r.Applied, r.State)
		}
	}
}

func TestDueAndInvalid(t *testing.T) {
	f := indexFix()
	r, err := Evaluate(Request{Now: at(59 * time.Minute), Fix: f, Check: "1h"})
	if err != nil || r.Due || r.Verdict != "" || r.Periods == nil || !r.DueAt.Equal(at(time.Hour)) {
		t.Errorf("%+v %v", r, err)
	}
	for name, edit := range map[string]func(*Request){
		"no time":           func(q *Request) { q.Now = time.Time{} },
		"no check":          func(q *Request) { q.Check = "" },
		"no statement":      func(q *Request) { q.Fix.QueryIDs = nil },
		"unknown kind":      func(q *Request) { q.Fix.Kind = "magic" },
		"unknown source":    func(q *Request) { q.Fix.AppliedSource = "guess" },
		"began later":       func(q *Request) { q.Fix.BeganAt = ptr(at(time.Hour)) },
		"one period only":   func(q *Request) { q.After = &Rows{} },
		"a crooked step":    func(q *Request) { q.Before, q.After = &Rows{}, &Rows{Intervals: []Interval{{At: applied}}} },
		"an event in haste": func(q *Request) { q.Changes = &Changes{Events: []Change{{Kind: "x"}}} },
		"applied, no time":  func(q *Request) { q.Fix.AppliedAt = nil },
	} {
		q := Request{Now: at(2 * time.Hour), Fix: indexFix(), Check: "1h"}
		edit(&q)
		if _, err := Evaluate(q); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
