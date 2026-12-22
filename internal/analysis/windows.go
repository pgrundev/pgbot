package analysis

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/pgrundev/pgbot/internal/diff"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// QueryWindow is pg_stat_statements movement over one period.
type QueryWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// CoveredSeconds is how much of the period was observed; 0 means all of it.
	// Rates divide by it, so a collection gap is not read as idle time.
	CoveredSeconds float64                `json:"covered_seconds,omitempty"`
	Queries        []telemetry.QueryDelta `json:"queries"`
	// Load is sampled session time, used to tell lock waits from slow execution.
	Load []telemetry.LoadSample `json:"load,omitempty"`
	// Floor is the largest total an entry missing from Queries can have had: the
	// list was cut at that size. Absent means the list is complete.
	Floor *float64 `json:"floor_total_ms,omitempty"`
	// Weak carries reasons this window is an incomplete picture.
	Weak []string `json:"weak,omitempty"`
}

// Where the two windows of a comparison came from.
const (
	SourceHistory  = "monitor_history" // `pgbot monitor run`
	SourceInspects = "inspect_runs"    // stored `pgbot inspect` snapshots
)

// WindowPair is the comparison: baseline first, then the period in question.
type WindowPair struct {
	Source   string       `json:"source,omitempty"` // monitor_history | inspect_runs
	Baseline *QueryWindow `json:"baseline,omitempty"`
	Current  *QueryWindow `json:"current,omitempty"`
	// Unavailable says why there is nothing to compare.
	Unavailable string `json:"unavailable,omitempty"`
}

func (p *WindowPair) validate() error {
	if p.Unavailable != "" && (p.Baseline == nil || p.Current == nil) {
		return nil
	}
	if p.Baseline == nil || p.Current == nil {
		return errors.New("baseline and current are both required")
	}
	if p.Source != "" && p.Source != SourceHistory && p.Source != SourceInspects {
		return errors.New("unknown source")
	}
	for name, w := range map[string]*QueryWindow{"baseline": p.Baseline, "current": p.Current} {
		if !w.To.After(w.From) {
			return fmt.Errorf("%s ends before it starts", name)
		}
		if wall := w.To.Sub(w.From).Seconds(); w.CoveredSeconds < 0 || w.CoveredSeconds > wall+1 {
			return fmt.Errorf("%s covers more time than it spans", name)
		}
		if len(w.Queries) > telemetry.MaxItems || len(w.Load) > telemetry.MaxItems {
			return fmt.Errorf("%s has too many entries", name)
		}
		for i, q := range w.Queries {
			if q.QueryID == "" || q.Calls < 0 || !(q.TotalMS >= 0) || q.Rows < 0 {
				return fmt.Errorf("%s.queries[%d] is not a valid delta", name, i)
			}
		}
	}
	if p.Current.From.Before(p.Baseline.To) {
		return errors.New("the windows overlap")
	}
	return nil
}

func (w *QueryWindow) seconds() float64 {
	if w.CoveredSeconds > 0 {
		return w.CoveredSeconds
	}
	return w.To.Sub(w.From).Seconds()
}

func (w *QueryWindow) coverage() float64 {
	if wall := w.To.Sub(w.From).Seconds(); wall > 0 {
		return min(1, w.seconds()/wall)
	}
	return 0
}

// WindowsFromSnapshots turns cumulative snapshots into two windows. With older,
// the baseline is older→prev; without it, everything counted up to prev since
// the last statistics reset. The current window is always prev→now.
func WindowsFromSnapshots(older, prev, now *model.Context) *WindowPair {
	none := func(s string) *WindowPair { return &WindowPair{Unavailable: s} }
	has := func(c *model.Context) bool {
		return c.Queries != nil && c.Queries.Enabled && c.Queries.Exactness != model.ExactnessUnavailable
	}
	switch {
	case !has(now):
		return none("this run has no pg_stat_statements data")
	case prev == nil:
		return none("no earlier run to compare with; run pgbot inspect again later")
	case !has(prev):
		return none("the earlier run has no pg_stat_statements data")
	case resetBetween(prev, now) != "":
		return none(resetBetween(prev, now))
	}
	cur := deltaWindow(prev, now)
	if older != nil && has(older) && resetBetween(older, prev) == "" {
		return &WindowPair{Source: SourceInspects, Baseline: deltaWindow(older, prev), Current: cur}
	}
	from := prev.CollectedAt
	if w := statsWindow(prev); w != nil {
		from = w.From
	}
	// The query counters may be younger than the database's.
	if r := prev.Queries.PgssResetAt; r != nil && r.After(from) {
		from = *r
	}
	if !from.Before(prev.CollectedAt) {
		return none("statistics were reset just before the earlier run, so it holds no baseline")
	}
	base := &QueryWindow{From: from.UTC(), To: prev.CollectedAt.UTC(), Floor: listFloor(prev)}
	for _, q := range prev.Queries.Top {
		base.Queries = append(base.Queries, delta(model.QueryStat{}, q))
	}
	base.Weak = append(base.Weak, "the baseline is an average since statistics began, so older behaviour weighs in")
	return &WindowPair{Source: SourceInspects, Baseline: base, Current: cur}
}

func resetBetween(a, b *model.Context) string {
	if r := diff.StatsResetBetween(a, b); r != "" {
		return r
	}
	x, y := a.Queries.PgssResetAt, b.Queries.PgssResetAt
	if y != nil && (x == nil || y.After(*x)) && y.After(a.CollectedAt) {
		return "pg_stat_statements was reset between the runs; no comparison available"
	}
	return ""
}

// listFloor bounds what a query outside the stored top list can have used.
func listFloor(c *model.Context) *float64 {
	top := c.Queries.Top
	if len(top) == 0 || c.Queries.PgssCount <= len(top) && c.Queries.PgssCount > 0 {
		return nil
	}
	f := top[len(top)-1].TotalMS
	return &f
}

func deltaWindow(a, b *model.Context) *QueryWindow {
	w := &QueryWindow{From: a.CollectedAt.UTC(), To: b.CollectedAt.UTC(), Floor: listFloor(b)}
	type key struct {
		id   int64
		text string
	}
	// One query ID can have an entry per role, so rows are matched and summed.
	before := map[key]model.QueryStat{}
	for _, q := range a.Queries.Top {
		before[key{q.QueryID, q.Query}] = addStat(before[key{q.QueryID, q.Query}], q)
	}
	after, order := map[key]model.QueryStat{}, []key{}
	for _, q := range b.Queries.Top {
		k := key{q.QueryID, q.Query}
		if _, seen := after[k]; !seen {
			order = append(order, k)
		}
		after[k] = addStat(after[k], q)
	}
	floor := listFloor(a)
	for _, k := range order {
		now, was := after[k], before[k]
		_, seen := before[k]
		switch {
		case !seen && now.StatsSince != nil && now.StatsSince.After(a.CollectedAt):
			w.Queries = append(w.Queries, delta(model.QueryStat{}, now)) // the entry itself is new
		case !seen && floor != nil:
			// It existed or not, but below the old list's cut: the movement is at
			// least total − cut. Everything shrinks alike, so its means stay those of
			// all its calls.
			d := delta(model.QueryStat{}, now)
			d.Partial = true
			if d.TotalMS > 0 {
				part := max(0, d.TotalMS-*floor) / d.TotalMS
				d.TotalMS *= part
				for _, n := range []*int64{&d.Calls, &d.Rows, &d.SharedHit, &d.SharedRead, &d.TempBlocks, &d.WALBytes} {
					*n = int64(math.Round(float64(*n) * part))
				}
			}
			w.Queries = append(w.Queries, d)
		case now.Calls < was.Calls || now.TotalMS < was.TotalMS-0.01:
			// Evicted and re-entered: the counters restarted, so this is a floor.
			d := delta(model.QueryStat{}, now)
			d.Partial = true
			w.Queries = append(w.Queries, d)
		default:
			w.Queries = append(w.Queries, delta(was, now))
		}
	}
	if ev := b.Queries.PgssDealloc - a.Queries.PgssDealloc; ev > 0 {
		w.Weak = append(w.Weak, fmt.Sprintf("pg_stat_statements evicted entries %d time(s) in this period, so some calls are missing (raise pg_stat_statements.max)", ev))
	}
	return w
}

func addStat(a, b model.QueryStat) model.QueryStat {
	sum := func(x, y *int64) *int64 {
		if x == nil {
			return y
		}
		if y == nil {
			return x
		}
		n := *x + *y
		return &n
	}
	b.Calls, b.TotalMS, b.Rows, b.WALBytes = a.Calls+b.Calls, a.TotalMS+b.TotalMS, a.Rows+b.Rows, a.WALBytes+b.WALBytes
	b.SharedHit, b.SharedRead, b.TempBlocks = sum(a.SharedHit, b.SharedHit), sum(a.SharedRead, b.SharedRead), sum(a.TempBlocks, b.TempBlocks)
	return b
}

func delta(was, now model.QueryStat) telemetry.QueryDelta {
	sub := func(a, b *int64) int64 {
		if b == nil {
			return 0
		}
		if a == nil {
			return *b
		}
		return max(0, *b-*a)
	}
	return telemetry.QueryDelta{
		QueryID: strconv.FormatInt(now.QueryID, 10), TopLevel: true, Text: now.Query,
		Calls: now.Calls - was.Calls, TotalMS: max(0, now.TotalMS-was.TotalMS), Rows: now.Rows - was.Rows,
		SharedHit: sub(was.SharedHit, now.SharedHit), SharedRead: sub(was.SharedRead, now.SharedRead),
		TempBlocks: sub(was.TempBlocks, now.TempBlocks), WALBytes: now.WALBytes - was.WALBytes,
	}
}

func (w *QueryWindow) queries() []telemetry.QueryDelta {
	if w == nil {
		return nil
	}
	return w.Queries
}

// Observed reports whether at least half of both periods was seen.
func (p *WindowPair) Observed() bool {
	return p != nil && p.Baseline != nil && p.Current != nil &&
		p.Baseline.coverage() >= minCoverage && p.Current.coverage() >= minCoverage
}
