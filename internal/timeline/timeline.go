// Package timeline turns stored measurements of one database into the sections of
// a history report: load, waits, statements, blocking, plans, log counts and metric
// series. Every store uses it, so the same measurements give the same report.
//
// It does no I/O and reads no clock. A store works in two steps: it asks for the
// Period, which says what to read and how to group it, and hands the grouped rows
// back. Rows are sums per step, wait, statement or series, never single samples;
// only blocking needs its edges one by one.
//
// A number that is not known is nil, never zero.
package timeline

import (
	"errors"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Policy is what all reports share. It is published by `pgbot evaluate --describe`.
type Policy struct {
	// Steps are the lengths of a point, in multiples of the resolution. The first
	// that gives at most MaxPoints is used, or the last.
	Steps     []int64 `json:"steps"`
	MaxPoints int     `json:"max_points"`
	// RunningSeconds: with a batch this recent the collector counts as running, and
	// what came after that batch is still being measured, not missing.
	RunningSeconds int64 `json:"running_seconds"`
	// HousekeepingShare: BEGIN, COMMIT, SET and the like are listed only with more
	// than this share of the load.
	HousekeepingShare float64 `json:"housekeeping_share"`
	// Limits of the lists, where the request names none.
	Limits Limits `json:"limits"`
	// GapReasons are the texts of the gap codes.
	GapReasons map[string]string `json:"gap_reasons"`
	// PreviousReasons say why there is no previous period to compare with.
	PreviousReasons map[string]string `json:"previous_reasons"`
}

// Limits are rows per list.
type Limits struct {
	Waits    int `json:"waits"`
	Queries  int `json:"queries"`
	Blocking int `json:"blocking"`
}

// Gap codes, besides the collector's own status values.
const (
	GapNoPoll     = "no_poll"
	GapNotRunning = "not_running"
	GapNotStarted = "not_started"
	GapExplained  = "explained" // by the store
)

// Reasons for having no previous period.
const (
	PreviousNotKept    = "not_kept"
	PreviousNotStarted = "not_started"
	PreviousHourly     = "hourly_only"
	PreviousUnobserved = "not_observed"
)

// Defaults is the policy in use.
var Defaults = Policy{
	Steps:     []int64{1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440},
	MaxPoints: 120, RunningSeconds: 180, HousekeepingShare: 0.01,
	Limits: Limits{Waits: 200, Queries: 50, Blocking: 200},
	GapReasons: map[string]string{
		telemetry.StatusDenied:      "the monitoring role may not read activity",
		telemetry.StatusUnreachable: "the database could not be reached",
		telemetry.StatusError:       "sampling failed",
		telemetry.StatusSkipped:     "sampling was skipped",
		telemetry.StatusUnsupported: "sampling is not supported",
		GapNoPoll:                   "no successful poll",
		GapNotRunning:               "the collector was not running",
		GapNotStarted:               "collection had not started",
	},
	PreviousReasons: map[string]string{
		PreviousNotKept:    "the previous period is older than the retention of this history",
		PreviousNotStarted: "collection had not started for all of the previous period",
		PreviousHourly:     "the previous period is kept only as hourly summaries",
		PreviousUnobserved: "nothing was observed in the previous period",
	},
}

// Range is half-open: [From, To).
type Range struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Seconds is the length of the range.
func (r Range) Seconds() float64 { return r.To.Sub(r.From).Seconds() }

// Coverage says how much of a range was observed.
type Coverage struct {
	WallSeconds    float64 `json:"wall_seconds"`
	CoveredSeconds float64 `json:"covered_seconds"`
	Ratio          float64 `json:"ratio"`
	Polls          int64   `json:"polls"`
	FailedPolls    int64   `json:"failed_polls,omitempty"`
	MissedPolls    int64   `json:"missed_polls,omitempty"`
	Dropped        int64   `json:"dropped,omitempty"`
}

// Gap is a stretch in which nothing was observed.
type Gap struct {
	Range
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// Previous is the equal period just before, when it can be compared.
type Previous struct {
	Range
	Available bool      `json:"available"`
	Code      string    `json:"code,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Coverage  *Coverage `json:"coverage,omitempty"`
}

// Kept is what a store holds of one database.
type Kept struct {
	StartedAt *time.Time `json:"started_at"` // null: nothing was ever collected
	LastEnd   *time.Time `json:"last_end"`   // end of the newest batch
	// From is the store's retention: no comparison reaches before it. With Clip the
	// period itself does not either.
	From time.Time `json:"from,omitzero"`
	Clip bool      `json:"clip,omitempty"`
	// MinutesFrom: before it only hours exist. A period longer than
	// MaxMinuteSeconds is read in hours too; 0 is no such limit.
	MinutesFrom      time.Time `json:"minutes_from,omitzero"`
	MaxMinuteSeconds int64     `json:"max_minute_seconds,omitempty"`
}

// Period is the frame of a report.
type Period struct {
	Requested  Range `json:"requested"`
	Range      Range `json:"range"` // whole buckets
	Resolution int64 `json:"resolution_seconds"`
	Step       int64 `json:"step_seconds"` // of the points; a multiple of the resolution
	Points     int   `json:"points"`
	// ObservedTo ends what could have been observed by now.
	ObservedTo time.Time `json:"observed_to"`
	Coverage   Coverage  `json:"coverage"`
	Gaps       []Gap     `json:"gaps"`
	// Previous without a code, before Observe: its rows are wanted.
	Previous Previous `json:"previous"`

	started *time.Time
	covered []float64 // seconds, by step
}

// NewPeriod chooses the range, resolution and step that answer a request at now.
func NewPeriod(now time.Time, requested Range, kept Kept) (*Period, error) {
	if kept.LastEnd != nil && kept.LastEnd.After(now) {
		now = *kept.LastEnd // the source's clock is ahead; what it measured is not the future
	}
	p := &Period{Requested: Range{requested.From.UTC(), requested.To.UTC()}, Gaps: []Gap{}, started: kept.StartedAt}
	want := Range{p.Requested.From, earlier(p.Requested.To, now.UTC())}
	if kept.Clip && want.From.Before(kept.From) {
		want.From = kept.From.UTC()
	}
	if !want.From.Before(want.To) {
		return nil, errors.New("the period must start before it ends, in the past and inside what is kept")
	}
	res := time.Minute
	if want.From.Before(kept.MinutesFrom) || kept.MaxMinuteSeconds > 0 && want.Seconds() > float64(kept.MaxMinuteSeconds) {
		res = time.Hour
	}
	p.Resolution = int64(res.Seconds())
	r := Range{want.From.Truncate(res), Ceil(want.To, res)}
	if kept.Clip && r.From.Before(kept.From) { // a bucket that began outside stays outside
		r.From = r.From.Add(res)
	}
	// The running collector has not delivered its open minute yet: that is no gap.
	seen := now.UTC()
	if kept.LastEnd != nil && now.Sub(*kept.LastEnd) < time.Duration(Defaults.RunningSeconds)*time.Second {
		seen = kept.LastEnd.UTC()
	}
	if end := Ceil(seen, res); r.To.After(end) && end.After(r.From) {
		r.To = end
	}
	if !r.From.Before(r.To) {
		return nil, errors.New("no whole bucket of the period is inside what is kept")
	}
	p.Range = r
	if p.ObservedTo = earlier(seen, r.To); p.ObservedTo.Before(r.From) {
		p.ObservedTo = r.From
	}
	for _, n := range Defaults.Steps {
		p.Step = p.Resolution * n
		if p.Points = int((int64(r.Seconds()) + p.Step - 1) / p.Step); p.Points <= Defaults.MaxPoints {
			break
		}
	}

	v := &p.Previous
	v.Range = Range{r.From.Add(-r.To.Sub(r.From)), r.From}
	switch {
	case v.From.Before(kept.From):
		v.refuse(PreviousNotKept)
	case kept.StartedAt == nil || v.From.Before(kept.StartedAt.Truncate(res)):
		v.refuse(PreviousNotStarted)
	case res == time.Minute && v.From.Before(kept.MinutesFrom):
		v.refuse(PreviousHourly)
	}
	return p, nil
}

func (v *Previous) refuse(code string) { v.Code, v.Reason = code, Defaults.PreviousReasons[code] }

// CoverageRow is the coverage of one bucket.
type CoverageRow struct {
	At      time.Time `json:"at"`
	Covered float64   `json:"covered"`
	Polls   int64     `json:"polls"`
	Failed  int64     `json:"failed"`
	Missed  int64     `json:"missed"`
	Dropped int64     `json:"dropped"`
	// Reason nothing was observed: a collector status, with detail after a colon.
	Reason string `json:"reason"`
}

// Explanation is what the store knows about a stretch no collector reported.
type Explanation struct {
	Range
	Reason string `json:"reason"`
}

// Observed is what was collected in a period.
type Observed struct {
	Rows []CoverageRow `json:"rows"` // one per bucket of the resolution
	// Previous is the sum over the previous period.
	Previous *CoverageRow  `json:"previous,omitempty"`
	Explain  []Explanation `json:"explain,omitempty"`
	// Absent replaces the text of not_running, for a store that cannot tell a
	// collector that stopped from one that could not deliver.
	Absent string `json:"absent,omitempty"`
}

// Observe fills in coverage and gaps, and decides whether there is a previous
// period to compare with. It comes before the sections.
func (p *Period) Observe(o Observed) {
	res := time.Duration(p.Resolution) * time.Second
	p.Coverage, p.Gaps = Observe(p.Range, res, p.ObservedTo, p.started, o)
	p.covered = make([]float64, p.Points)
	for _, r := range o.Rows {
		if i := p.stepOf(r.At); i >= 0 {
			p.covered[i] += r.Covered
		}
	}
	v := &p.Previous
	if v.Code != "" {
		return
	}
	c := Coverage{WallSeconds: v.Seconds()}
	if o.Previous != nil {
		c.add(*o.Previous)
	}
	c.rate()
	v.Coverage = &c
	if v.Available = c.CoveredSeconds > 0; !v.Available {
		v.refuse(PreviousUnobserved)
	}
}

func (p *Period) stepOf(t time.Time) int {
	if t.Before(p.Range.From) || !t.Before(p.Range.To) {
		return -1
	}
	return int(int64(t.Sub(p.Range.From).Seconds()) / p.Step)
}

func (p *Period) start(step int) time.Time {
	return p.Range.From.Add(time.Duration(int64(step)*p.Step) * time.Second)
}

func (c *Coverage) add(r CoverageRow) {
	c.CoveredSeconds += r.Covered
	c.Polls, c.FailedPolls, c.MissedPolls, c.Dropped = c.Polls+r.Polls, c.FailedPolls+r.Failed, c.MissedPolls+r.Missed, c.Dropped+r.Dropped
}

func (c *Coverage) rate() {
	if c.WallSeconds > 0 {
		c.Ratio = min(1, c.CoveredSeconds/c.WallSeconds)
	}
}

// Observe adds up the coverage of the buckets of rg and names the gaps up to seen.
// started nil says that nothing was ever collected.
func Observe(rg Range, res time.Duration, seen time.Time, started *time.Time, o Observed) (Coverage, []Gap) {
	c, gaps := Coverage{WallSeconds: max(0, seen.Sub(rg.From).Seconds())}, []Gap{}
	rows := make(map[int64]CoverageRow, len(o.Rows))
	for _, r := range o.Rows {
		c.add(r)
		rows[r.At.Unix()] = r
	}
	c.rate()
	for t := rg.From; t.Before(seen); t = t.Add(res) {
		r, reported := rows[t.Unix()]
		if r.Covered > 0 {
			continue
		}
		g := Gap{Range: Range{t, earlier(t.Add(res), seen)}}
		switch {
		case started == nil || !t.Add(res).After(*started):
			g.Code, g.Reason = GapNotStarted, Defaults.GapReasons[GapNotStarted]
		case reported:
			g.Code, g.Reason = statusReason(r.Reason)
		default:
			g.Code, g.Reason = GapNotRunning, Defaults.GapReasons[GapNotRunning]
			if o.Absent != "" {
				g.Reason = o.Absent
			}
			for _, x := range o.Explain {
				if x.From.Before(t.Add(res)) && x.To.After(t) {
					g.Code, g.Reason = GapExplained, x.Reason
					break
				}
			}
		}
		if n := len(gaps); n > 0 && gaps[n-1].To.Equal(g.From) && gaps[n-1].Reason == g.Reason {
			gaps[n-1].To = g.To
		} else {
			gaps = append(gaps, g)
		}
	}
	return c, gaps
}

// statusReason words a bare collector status; one with detail stays as it is.
func statusReason(stored string) (code, reason string) {
	code, detail, _ := strings.Cut(stored, ":")
	if code == "" {
		code = GapNoPoll
	}
	reason = Defaults.GapReasons[code]
	if reason == "" {
		return telemetry.StatusError, stored
	}
	if strings.TrimSpace(detail) != "" {
		reason = stored
	}
	return code, reason
}

// Ceil rounds up to whole multiples of d.
func Ceil(t time.Time, d time.Duration) time.Time {
	if f := t.Truncate(d); f.Before(t) {
		return f.Add(d)
	}
	return t
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// ratio is a/b, or nil when nothing was measured.
func ratio(a, b float64) *float64 {
	if b <= 0 {
		return nil
	}
	v := a / b
	return &v
}

// cut keeps the first limit elements and says how many it left out; 0 keeps all.
func cut[T any](xs []T, limit int) ([]T, int) {
	if limit <= 0 || len(xs) <= limit {
		return xs, 0
	}
	return xs[:limit], len(xs) - limit
}
