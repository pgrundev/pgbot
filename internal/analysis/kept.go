package analysis

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// WindowPolicy chooses the two windows that kept history is compared over.
type WindowPolicy struct {
	// LengthSeconds of the recent window when nothing else is asked for.
	LengthSeconds int64 `json:"length_seconds"`
	// BaselineFactor is how many times longer than the recent window the baseline
	// may be. A longer baseline smooths a burst; a shorter one is used when
	// collection has not run that long.
	BaselineFactor int64 `json:"baseline_factor"`
	// StaleSeconds: older than this, or than half the length, history says nothing
	// about now. The newest minute is written when it is over.
	StaleSeconds int64 `json:"stale_seconds"`
}

// WindowDefaults is the policy in use.
var WindowDefaults = WindowPolicy{LengthSeconds: 900, BaselineFactor: 4, StaleSeconds: 300}

// WindowRequest asks to compare the newest statements of a store with those just
// before. Without rows the answer says what to read; asked again with the rows of
// both windows, it gives the query_windows of an analysis.
type WindowRequest struct {
	Now           time.Time     `json:"now"` // when the inspection ran
	Kept          timeline.Kept `json:"kept"`
	LengthSeconds int64         `json:"length_seconds,omitempty"`
	Baseline      *WindowRows   `json:"baseline,omitempty"`
	Current       *WindowRows   `json:"current,omitempty"`
}

// WindowRows is what a store has of one window, over its read range.
type WindowRows struct {
	Observed timeline.Observed `json:"observed"`
	// StatementSeconds is the time for which the movement of pg_stat_statements was
	// measured; it can be less than activity was sampled. Null is unknown.
	StatementSeconds *float64              `json:"statement_seconds"`
	Counters         []timeline.CounterRow `json:"counters"` // by statement and level
	Load             []timeline.LoadRow    `json:"load"`     // by statement, class and event, with samples
	Texts            map[string]string     `json:"texts,omitempty"`
}

// WindowRange is one window and the whole buckets to read for it.
type WindowRange struct {
	timeline.Range
	Read       timeline.Range `json:"read"`
	Resolution int64          `json:"resolution_seconds"`
}

// WindowReport is the answer. Windows is there when the comparison is ready, or
// when there is a reason that there is none.
type WindowReport struct {
	Baseline *WindowRange `json:"baseline,omitempty"`
	Current  *WindowRange `json:"current,omitempty"`
	Windows  *WindowPair  `json:"query_windows,omitempty"`
}

// KeptWindows answers a WindowRequest. Every error is the request's fault.
func KeptWindows(q WindowRequest) (*WindowReport, error) {
	switch {
	case q.Now.IsZero():
		return nil, errors.New("now is required")
	case q.LengthSeconds < 0:
		return nil, errors.New("length_seconds cannot be negative")
	case (q.Baseline == nil) != (q.Current == nil):
		return nil, errors.New("the rows of both windows are needed")
	}
	base, cur, reason := windowRanges(q)
	if reason != "" {
		return none(reason), nil
	}
	out := &WindowReport{Baseline: base, Current: cur}
	if q.Baseline == nil {
		return out, nil
	}
	pair := &WindowPair{Source: SourceHistory}
	for _, w := range []struct {
		name string
		rg   *WindowRange
		rows *WindowRows
		to   **QueryWindow
	}{{"baseline", base, q.Baseline, &pair.Baseline}, {"recent", cur, q.Current, &pair.Current}} {
		if err := w.rows.check(w.rg); err != nil {
			return nil, fmt.Errorf("the %s window: %w", w.name, err)
		}
		if *w.to, reason = w.rg.window(w.rows); reason != "" {
			return none(fmt.Sprintf(reason, "the "+w.name+" period")), nil
		}
	}
	out.Windows = pair
	return out, nil
}

func none(reason string) *WindowReport {
	return &WindowReport{Windows: &WindowPair{Unavailable: "the monitor history was not used: " + reason}}
}

func windowRanges(q WindowRequest) (baseline, current *WindowRange, reason string) {
	if q.Kept.StartedAt == nil || q.Kept.LastEnd == nil {
		return nil, nil, "it holds nothing yet"
	}
	length := time.Duration(max(60, cmp.Or(q.LengthSeconds, WindowDefaults.LengthSeconds))) * time.Second
	started, to := q.Kept.StartedAt.UTC(), q.Kept.LastEnd.UTC()
	if started.Before(q.Kept.From) {
		started = q.Kept.From.UTC()
	}
	if to.After(q.Now) {
		to = q.Now.UTC()
	}
	stamp := func(t time.Time) string { return t.Format("2006-01-02 15:04 MST") }
	if q.Now.Sub(to) > max(length/2, time.Duration(WindowDefaults.StaleSeconds)*time.Second) {
		return nil, nil, "it ends at " + stamp(to) + ", so it says nothing about now"
	}
	// A window begins with a bucket, so that none is split between the two.
	bucket := func(t time.Time) time.Duration {
		if t.Before(q.Kept.MinutesFrom) {
			return time.Hour
		}
		return time.Minute
	}
	begin := func(t time.Time) time.Time { return t.Truncate(bucket(t)) }
	split := begin(to.Add(-length))
	if split.Sub(started) < length/2 {
		return nil, nil, fmt.Sprintf("it begins at %s, too late for a baseline before the last %s", stamp(started), short(length))
	}
	from := begin(split.Add(-time.Duration(WindowDefaults.BaselineFactor) * length))
	if from.Before(started) {
		from = started
	}
	window := func(from, to time.Time) *WindowRange {
		res := bucket(from)
		return &WindowRange{Range: timeline.Range{From: from, To: to}, Resolution: int64(res.Seconds()),
			Read: timeline.Range{From: from.Truncate(res), To: timeline.Ceil(to, res)}}
	}
	return window(from, split), window(split, to), ""
}

func short(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

func (r *WindowRows) check(w *WindowRange) error {
	if n := int64(w.Read.Seconds()) / w.Resolution; n > timeline.MaxBuckets || len(r.Observed.Rows) > timeline.MaxBuckets {
		return fmt.Errorf("more than %d buckets", timeline.MaxBuckets)
	}
	if s := r.StatementSeconds; s != nil && !(*s >= 0) {
		return errors.New("statement_seconds cannot be negative")
	}
	return errors.Join(timeline.CheckLoad("load", r.Load), timeline.CheckCounters("counters", r.Counters))
}

// window puts one window together. A reason, which names the period with %s, says
// why it cannot be compared.
func (r *WindowRange) window(rows *WindowRows) (*QueryWindow, string) {
	covered, gaps := timeline.Observe(r.Read, time.Duration(r.Resolution)*time.Second, r.To, &r.Read.From, rows.Observed)
	switch s := rows.StatementSeconds; {
	case covered.CoveredSeconds == 0 && (s == nil || *s == 0):
		return nil, "nothing was observed in %s"
	case s == nil:
		return nil, "it does not say how long pg_stat_statements was read in %s"
	case *s == 0:
		return nil, "it has no pg_stat_statements counters for %s"
	}
	wall := r.Seconds()
	w := &QueryWindow{From: r.From, To: r.To, CoveredSeconds: min(*rows.StatementSeconds, wall)}
	// Below half, the comparison itself says so.
	if w.CoveredSeconds < 0.9*wall && w.CoveredSeconds >= minCoverage*wall {
		why := "statement counters were not read all the time"
		if len(gaps) > 0 {
			why = fmt.Sprintf("%d gap(s), the first: %s", len(gaps), gaps[0].Reason)
		}
		w.Weak = append(w.Weak, fmt.Sprintf("%.0f%% of the period was observed (%s)", 100*w.CoveredSeconds/wall, why))
	}
	if covered.Dropped > 0 {
		w.Floor = new(float64) // the list was cut at some point, so absence proves nothing
		w.Weak = append(w.Weak, "the collector dropped records at its limits, so small queries can be missing")
	}
	folded := -1.0
	all, _ := timeline.Count(timeline.Measured(rows.Counters))
	for _, q := range all {
		if q.QueryID == timeline.FoldedID {
			folded = max(folded, *q.TotalMS)
			continue
		}
		w.Queries = append(w.Queries, telemetry.QueryDelta{QueryID: q.QueryID, TopLevel: q.TopLevel, Text: rows.Texts[q.QueryID],
			Calls: *q.Calls, TotalMS: *q.TotalMS, Rows: q.Rows, SharedHit: q.SharedHit, SharedRead: q.SharedRead,
			TempBlocks: q.TempBlocks, WALBytes: q.WALBytes, Partial: q.Partial})
	}
	if folded >= 0 {
		w.Floor = &folded // no statement in it took longer than all of them
		w.Weak = append(w.Weak, "small queries were added up as one, so some can be missing")
	}
	slices.SortFunc(w.Queries, func(a, b telemetry.QueryDelta) int {
		return cmp.Or(cmp.Compare(a.QueryID, b.QueryID), cmp.Compare(level(a.TopLevel), level(b.TopLevel)))
	})
	for _, l := range rows.Load {
		if l.QueryID != "" && l.QueryID != timeline.FoldedID {
			w.Load = append(w.Load, telemetry.LoadSample{WaitClass: l.Class, WaitEvent: l.Event, QueryID: l.QueryID, Seconds: l.Seconds, Samples: l.Samples})
		}
	}
	return w, ""
}

// level sorts a statement's own calls before those from inside a function.
func level(top bool) int {
	if top {
		return 0
	}
	return 1
}
