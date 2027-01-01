package analysis

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// kept is a request with rows: 15 minutes, and the hour before them.
func kept(change func(q *WindowRequest)) WindowRequest {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	started, split := now.Add(-24*time.Hour), now.Add(-15*time.Minute)
	rows := func(from time.Time, minutes int) *WindowRows {
		secs := float64(60 * minutes)
		w := &WindowRows{StatementSeconds: &secs, Counters: []timeline.CounterRow{{QueryID: "7", TopLevel: true, Calls: int64(100 * minutes), TotalMS: secs}}}
		for i := range minutes {
			w.Observed.Rows = append(w.Observed.Rows, timeline.CoverageRow{At: from.Add(time.Duration(i) * time.Minute), Covered: 60})
		}
		return w
	}
	q := WindowRequest{Now: now, Kept: timeline.Kept{StartedAt: &started, LastEnd: &now}, Baseline: rows(split.Add(-time.Hour), 60), Current: rows(split, 15)}
	if change != nil {
		change(&q)
	}
	return q
}

func TestKeptWindows(t *testing.T) {
	first, err := KeptWindows(kept(func(q *WindowRequest) { q.Baseline, q.Current = nil, nil }))
	if err != nil || first.Windows != nil || first.Baseline.Seconds() != 3600 || first.Current.Seconds() != 900 || first.Current.Read != first.Current.Range || first.Current.Resolution != 60 {
		t.Fatalf("%+v %v", first, err)
	}
	zero, half := 0.0, 600.0
	for name, x := range map[string]struct {
		change func(q *WindowRequest)
		reason string // or
		weak   string
		floor  float64 // -1: none
	}{
		"complete":               {nil, "", "", -1},
		"unknown is not guessed": {func(q *WindowRequest) { q.Baseline.StatementSeconds = nil }, "does not say how long pg_stat_statements was read in the baseline period", "", 0},
		"counters never read":    {func(q *WindowRequest) { q.Current.StatementSeconds = &zero }, "no pg_stat_statements counters for the recent period", "", 0},
		"nothing observed":       {func(q *WindowRequest) { *q.Current = WindowRows{} }, "nothing was observed in the recent period", "", 0},
		"read less often":        {func(q *WindowRequest) { q.Current.StatementSeconds = &half }, "", "67% of the period was observed (statement counters were not read all the time)", -1},
		"dropped":                {func(q *WindowRequest) { q.Current.Observed.Rows[2].Dropped = 1 }, "", "dropped records", 0},
		"added up": {func(q *WindowRequest) {
			q.Current.Counters = append(q.Current.Counters, timeline.CounterRow{QueryID: timeline.FoldedID, TopLevel: true, Calls: 9, TotalMS: 40}, timeline.CounterRow{QueryID: timeline.FoldedID, Calls: 9, TotalMS: 30})
			q.Current.Load = []timeline.LoadRow{{Class: "none", QueryID: timeline.FoldedID, Seconds: 1}, {Class: "none", Seconds: 1}}
		}, "", "added up as one", 40},
		"only a text": {func(q *WindowRequest) {
			q.Current.Counters = append(q.Current.Counters, timeline.CounterRow{QueryID: "8", TopLevel: true, Partial: true})
		}, "", "", -1},
	} {
		r, err := KeptWindows(kept(x.change))
		if err != nil {
			t.Fatal(name, err)
		}
		if x.reason != "" {
			if r.Windows == nil || r.Windows.Current != nil || !strings.Contains(r.Windows.Unavailable, x.reason) {
				t.Errorf("%s: %+v", name, r.Windows)
			}
			continue
		}
		w := r.Windows.Current
		if w == nil || len(w.Queries) != 1 || len(w.Load) != 0 || !strings.Contains(strings.Join(w.Weak, "; "), x.weak) || len(w.Weak) > 1 || (len(w.Weak) == 0) != (x.weak == "") {
			t.Errorf("%s: %+v", name, r.Windows)
		} else if floor := w.Floor; (floor == nil) != (x.floor < 0) || floor != nil && *floor != x.floor {
			t.Errorf("%s: floor %v", name, floor)
		}
		if err := r.Windows.validate(); err != nil {
			t.Error(name, err)
		}
	}
	for name, change := range map[string]func(q *WindowRequest){
		"no time":          func(q *WindowRequest) { q.Now = time.Time{} },
		"one window":       func(q *WindowRequest) { q.Current = nil },
		"negative counter": func(q *WindowRequest) { q.Current.Counters[0].Calls = -1 },
		"negative seconds": func(q *WindowRequest) { *q.Current.StatementSeconds = -1 },
	} {
		if _, err := KeptWindows(kept(change)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// A statement called by itself and from inside a function is two statements, as in
// a history report: nothing is added up twice, and each has advice of its own.
func TestNestedStatementsAreComparedApart(t *testing.T) {
	r, err := KeptWindows(kept(func(q *WindowRequest) {
		add := func(w *WindowRows, scale, ms float64) {
			w.Counters = append(w.Counters, timeline.CounterRow{QueryID: "7", Calls: int64(100 * scale), TotalMS: 100 * scale * ms},
				timeline.CounterRow{QueryID: "f", TopLevel: true, Calls: int64(100 * scale), TotalMS: 100 * scale * ms})
			w.Load = []timeline.LoadRow{{Class: "Lock", Event: "Lock:tuple", QueryID: "7", Seconds: 60, Samples: 12}}
		}
		add(q.Baseline, 60, 1)
		add(q.Current, 15, 5)
	}))
	if err != nil {
		t.Fatal(err)
	}
	cmpr := CompareQueries(r.Windows, nil)
	as, _ := Queries(&model.Context{}, cmpr)
	if len(cmpr.Changes) != 3 || len(as) != 2 || as[0].ID == as[1].ID {
		t.Fatalf("%+v\n%+v", cmpr.Changes, as)
	}
	for _, ch := range cmpr.Changes {
		want := map[string]string{"7 false": ChangeNone, "7 true": ChangeSlower, "f false": ChangeSlower}[fmt.Sprint(ch.QueryID, " ", ch.Nested)]
		// 0.9 s of its own and 7.5 s of the function are all there is.
		share := map[string]float64{"7 false": 900.0 / 8400, "7 true": 7500.0 / 8400, "f false": 7500.0 / 8400}[fmt.Sprint(ch.QueryID, " ", ch.Nested)]
		if ch.Kind != want || ch.Current.Share != roundSig(share) || (ch.Current.TopWait != "") != (ch.QueryID == "7" && !ch.Nested) {
			t.Errorf("%s nested %v: %s, share %v, waits %q", ch.QueryID, ch.Nested, ch.Kind, ch.Current.Share, ch.Current.TopWait)
		}
	}

	// A source that does not know the level leaves it out everywhere.
	for _, w := range []*QueryWindow{r.Windows.Baseline, r.Windows.Current} {
		w.Queries = []telemetry.QueryDelta{{QueryID: "7", Calls: 100, TotalMS: 100}}
	}
	if ch := CompareQueries(r.Windows, nil).Changes[0]; ch.Nested || ch.Current.Share != 1 {
		t.Errorf("%+v", ch)
	}
}
