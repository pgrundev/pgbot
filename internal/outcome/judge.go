package outcome

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
	"github.com/pgrundev/pgbot/internal/verdict"
	"github.com/pgrundev/pgbot/internal/verifydoc"
)

// Evaluate answers a Request. Every error is the request's fault.
func Evaluate(q Request) (*Report, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	f := &q.Fix
	if f.State == "" || f.AppliedAt != nil && (f.State == StateProposed || f.State == StateVerified) {
		if f.State = StateProposed; f.AppliedAt != nil {
			f.State = StateApplied
		}
	}
	r := &Report{FixID: f.ID, State: f.State}
	if f.AppliedAt == nil {
		if f.State != StateProposed && f.State != StateVerified {
			return nil, fmt.Errorf("%w: a fix in state %s needs applied_at", ErrFix, f.State)
		}
		if r.Applied = q.seen(); r.Applied != nil {
			r.State = StateApplied
		}
		return r, nil
	}
	c, ok := CheckNamed(q.Check)
	if !ok {
		return nil, fmt.Errorf("unknown check %.20q", q.Check)
	}
	due := c.Due(f)
	r.Check, r.DueAt, r.Due = c.Name, &due, !q.Now.Before(due)
	p, why := c.periods(f, q.Kept)
	if why != nil {
		if r.Due {
			r.Verdict, r.Reasons = Inconclusive, []Reason{*why}
		}
		return r, nil
	}
	r.Periods, r.Read = p, &Read{QueryIDs: slices.Clone(f.QueryIDs), WriteQueryIDs: q.writers()}
	for _, id := range f.QueryIDs {
		if n := f.newID(id); !slices.Contains(r.Read.QueryIDs, n) {
			r.Read.QueryIDs = append(r.Read.QueryIDs, n)
		}
	}
	if !r.Due || q.Before == nil {
		return r, nil
	}
	return r, q.judge(r, c)
}

// writers are the statements that write to the table of the fix.
func (q *Request) writers() []string {
	out := []string{}
	for _, s := range q.Statements {
		if len(out) < maxWriting && !slices.Contains(out, s.QueryID) && s.QueryID != timeline.FoldedID && analysis.WritesTo(s.Text, q.Fix.Table) {
			out = append(out, s.QueryID)
		}
	}
	return out
}

// period is the rows of one period by step.
type period struct {
	coverage Coverage
	steps    []step
	dropped  int64
}

type step struct {
	covered float64
	usable  bool
	rows    map[string]timeline.CounterRow // both levels of a statement together
}

func (q *Request) read(name string, rg timeline.Range, stepSeconds int64, rows *Rows) (*period, error) {
	d := seconds(stepSeconds)
	n := int((rg.To.Sub(rg.From) + d - 1) / d)
	out := &period{steps: make([]step, n)}
	var seen timeline.Observed
	if rows == nil {
		rows = &Rows{}
	}
	for i, x := range rows.Intervals {
		at := int(x.At.Sub(rg.From) / d)
		if x.At.Before(rg.From) || at >= n || !x.At.Equal(rg.From.Add(time.Duration(at)*d)) {
			return nil, fmt.Errorf("%s.intervals[%d] does not begin with a step of the period", name, i)
		}
		s := &out.steps[at]
		if s.rows != nil {
			return nil, fmt.Errorf("%s.intervals[%d] is there twice", name, i)
		}
		if len(x.Counters) > telemetry.MaxItems {
			return nil, fmt.Errorf("%s.intervals[%d] has more than %d counters", name, i, telemetry.MaxItems)
		}
		if err := timeline.CheckCounters(fmt.Sprintf("%s.intervals[%d].counters", name, i), x.Counters); err != nil {
			return nil, err
		}
		s.rows = map[string]timeline.CounterRow{}
		for _, c := range x.Counters {
			o := s.rows[c.QueryID]
			c.Calls, c.TotalMS, c.Rows, c.Partial = c.Calls+o.Calls, c.TotalMS+o.TotalMS, c.Rows+o.Rows, c.Partial || o.Partial
			c.SharedHit, c.SharedRead, c.TempBlocks, c.WALBytes = c.SharedHit+o.SharedHit, c.SharedRead+o.SharedRead, c.TempBlocks+o.TempBlocks, c.WALBytes+o.WALBytes
			s.rows[c.QueryID] = c
		}
		wall := min(d, rg.To.Sub(x.At)).Seconds()
		if v := x.StatementSeconds; v != nil {
			if !(*v >= 0) || math.IsInf(*v, 0) {
				return nil, fmt.Errorf("%s.intervals[%d]: statement_seconds is not a number of seconds", name, i)
			}
			s.covered = min(*v, wall)
		}
		s.usable = s.covered >= minCoverage*wall
		out.dropped += x.Dropped
		reason := x.Reason
		if s.covered == 0 && reason == "" {
			reason = "the statement counters were not read, or were reset"
		}
		seen.Rows = append(seen.Rows, timeline.CoverageRow{At: x.At, Covered: s.covered, Dropped: x.Dropped, Reason: reason})
	}
	out.coverage.Range = rg
	out.coverage.Coverage, out.coverage.Gaps = timeline.Observe(rg, d, rg.To, q.Kept.StartedAt, seen)
	return out, nil
}

func (p *period) seen() bool { return p.coverage.Ratio >= minCoverage }

func (q *Request) judge(r *Report, c Check) error {
	f, p, o := &q.Fix, r.Periods, &Observed{Compared: "before", SameTime: true, Statements: []Measured{}}
	r.Observed = o
	say := func(code, id, format string, a ...any) {
		r.Reasons = append(r.Reasons, Reason{Code: code, QueryID: id, Text: fmt.Sprintf(format, a...)})
	}
	before, err := q.read("before", p.Before, p.StepSeconds, q.Before)
	if err != nil {
		return err
	}
	after, err := q.read("after", p.After, p.StepSeconds, q.After)
	if err != nil {
		return err
	}
	if !before.seen() && p.JustAhead != nil && q.JustAhead != nil {
		ahead, err := q.read("just_ahead", *p.JustAhead, p.StepSeconds, q.JustAhead)
		if err != nil {
			return err
		}
		if ahead.seen() {
			say("other_time_of_day", "", "%.0f%% of the same time a day earlier was observed, so the time directly ahead of the change is compared; its traffic can differ", 100*before.coverage.Ratio)
			before, o.Compared, o.SameTime = ahead, "just_ahead", false
		}
	}
	o.Before, o.After = &before.coverage, &after.coverage

	// What else changed, and what could not be seen.
	undone := false
	o.Changes, undone = q.others(before.coverage.Range, p.After)
	watched := false
	o.Watched, watched = q.watched(timeline.Range{From: before.coverage.From, To: p.After.To})
	o.Statements = q.measure(before, after, f.QueryIDs, f.newID)
	q.index(o, p, say)

	covered := true
	for _, x := range []struct {
		name string
		p    *period
	}{{"before", before}, {"after", after}} {
		if cov := x.p.coverage; cov.Ratio < 0.9 {
			why := "the statement counters were not read all the time"
			if len(cov.Gaps) > 0 {
				why = fmt.Sprintf("%d gap(s), the first at %s: %s", len(cov.Gaps), stamp(cov.Gaps[0].From), cov.Gaps[0].Reason)
			}
			say("coverage_"+x.name, "", "%.0f%% of the period %s the change was observed (%s)", 100*cov.Ratio, x.name, why)
			covered = covered && x.p.seen()
		}
		if x.p.dropped > 0 {
			o.Unknown = append(o.Unknown, "small statements in the period "+x.name+" the change: the collector dropped records at its limits")
		}
	}

	r.Verdict = Inconclusive
	if covered {
		all := q.statements(o.Statements, before, after, 0, say)
		r.Statements = all
		r.Verdict = combine(all, o.Statements)
		if r.Verdict == Inconclusive && len(all) > 1 {
			say("no_agreement", "", "the statements with a clear result hold less than half of the time")
		}
		if n := c.RecentSteps; n > 0 && (r.Verdict == Confirmed || r.Verdict == Inconclusive && f.State == StateConfirmed) {
			from := max(0, len(after.steps)-n)
			silent := func(string, string, string, ...any) {}
			tail := q.measureFrom(before, after, f.QueryIDs, f.newID, from)
			if v := combine(q.statements(tail, before, after, from, silent), tail); v == NoChange || v == Worse {
				say("returned", "", "the improvement is gone: in the last %d hours the statements took as long as before the change or longer", int64(n)*p.StepSeconds/3600)
				r.Verdict = v
			}
		}
	} else {
		say("not_observed", "", "less than half of a period was observed, so nothing is concluded")
	}
	q.credit(r, watched, undone, say)
	q.writes(o, before, after, say)
	r.State = Next(f.State, r.Verdict)
	if r.State == StateReopened && f.State == StateConfirmed {
		say("reopened", "", "the fix had helped; it is open again")
	}
	return nil
}

// credit holds the result against the other explanations.
func (q *Request) credit(r *Report, watched, undone bool, say func(string, string, string, ...any)) {
	f, o := &q.Fix, r.Observed
	index := f.Kind == CreateIndex
	var could []string
	for _, x := range o.Changes {
		text := strings.TrimSpace(strings.TrimPrefix(x.Kind, "schema.") + " " + x.Object)
		if x.CouldExplain {
			could = append(could, text)
		}
		moment := "at " + stamp(x.Before)
		if !x.After.Equal(x.Before) {
			moment = "between " + stamp(x.After) + " and " + stamp(x.Before)
		}
		say("other_change", "", "%s changed too, %s", text, moment)
	}
	if !watched {
		o.Unknown = append(o.Unknown, "what else changed: no inspection watched all of the time compared")
	}
	if undone {
		say("undone", "", "the change was taken back before the period ended")
		if r.Verdict == Confirmed || r.Verdict == NoChange {
			r.Verdict = Inconclusive
		}
	}
	if index && r.Verdict == Confirmed {
		switch use := o.Index; {
		case use == nil || use.Scans == nil:
			r.Verdict = Inconclusive
			say("index_use_unknown", "", "the statements are faster, but it is not known whether the index is used")
		case *use.Scans == 0:
			// It is known that the fix did nothing, whatever made the statements faster.
			r.Verdict = NoChange
			say("index_unused", "", "the statements are faster, but the index was never scanned, so it is not the reason")
		}
	} else if index && o.Index != nil && o.Index.Scans != nil && *o.Index.Scans == 0 {
		say("index_unused", "", "the index was never scanned")
	}
	if r.Verdict != Confirmed && r.Verdict != Worse {
		return
	}
	switch {
	case len(could) > 0:
		r.Credit = CreditShared
	case !watched:
		r.Credit = CreditUnknown
	default:
		r.Credit = CreditOnly
	}
	if r.Credit == CreditOnly || r.Verdict == Worse {
		return
	}
	// A new index that is scanned, with less read by each call, ties the result to the
	// fix whatever else happened. For any other change only the time does.
	switch {
	case index && r.Credit == CreditShared:
		say("shared_credit", "", "the index is used and each call reads less, but part of the improvement can come from: %s", strings.Join(could, ", "))
	case index:
		say("changes_unknown", "", "the index is used and each call reads less; whether something else changed too is not known")
	case r.Credit == CreditShared:
		r.Verdict, r.Credit = Inconclusive, ""
		say("other_explanation", "", "the statements are faster, but this can come from another change as well: %s", strings.Join(could, ", "))
	default:
		r.Verdict, r.Credit = Inconclusive, ""
		say("changes_unknown", "", "the statements are faster, but nobody watched what else changed")
	}
}

// index finds out whether a new index is used and how large it is.
func (q *Request) index(o *Observed, p *Periods, say func(string, string, string, ...any)) {
	f := &q.Fix
	if f.Kind != CreateIndex {
		return
	}
	o.Index = &Index{Object: f.Object}
	readings := slices.Clone(q.Index)
	slices.SortFunc(readings, func(a, b IndexReading) int { return a.At.Compare(b.At) })
	var total, last int64
	reset, known := false, false
	for _, x := range readings {
		if x.At.Before(f.began()) || x.At.After(q.Now) {
			continue
		}
		if x.Bytes != nil {
			o.Index.Bytes = x.Bytes
		}
		if x.Scans == nil {
			continue
		}
		if *x.Scans < last { // counting began again
			reset, last = true, 0
		}
		total, last, known = total+*x.Scans-last, *x.Scans, true
		o.Index.ReadAt = ptr(x.At.UTC())
	}
	for _, c := range o.Changes {
		reset = reset || c.Kind == evStatsReset && c.Before.After(f.began())
	}
	early := p.After.From.Add(time.Duration(minIndexObserved * float64(p.After.To.Sub(p.After.From))))
	switch {
	case !known:
		o.Unknown = append(o.Unknown, "whether the index is used: no inspection has read it since the change")
	case total == 0 && reset:
		o.Unknown = append(o.Unknown, "whether the index was used before the statistics were reset")
	case total == 0 && o.Index.ReadAt.Before(early):
		o.Unknown = append(o.Unknown, "whether the index is used: it was last read at "+stamp(*o.Index.ReadAt)+", too soon after the change")
	default:
		o.Index.Scans = &total
		if total > 0 {
			say("index_used", "", "the index was scanned %d times since it was created", total)
		}
	}
	if o.Index.Bytes == nil {
		o.Unknown = append(o.Unknown, "the size of the index")
	} else {
		say("index_size", "", "the index takes %s", size(*o.Index.Bytes))
	}
}

func (q *Request) measure(before, after *period, ids []string, now func(string) string) []Measured {
	return q.measureFrom(before, after, ids, now, 0)
}

// measureFrom adds up each statement from a step on. Only intervals observed on both
// sides count, so that both have the same hours of the day in them.
func (q *Request) measureFrom(before, after *period, ids []string, now func(string) string, from int) []Measured {
	out := make([]Measured, 0, len(ids))
	for _, id := range ids {
		m := Measured{QueryID: id}
		if n := now(id); n != id {
			m.NewQueryID = n
		}
		var b, a timeline.CounterRow
		var bs, as float64
		for i := from; i < len(after.steps) && i < len(before.steps); i++ {
			x, y := before.steps[i], after.steps[i]
			if !x.usable || !y.usable {
				continue
			}
			rx, ry := x.rows[id], y.rows[now(id)]
			if rx.Partial || ry.Partial {
				m.Restarted++
				continue
			}
			bs, as = bs+x.covered, as+y.covered
			sum(&b, rx)
			sum(&a, ry)
			if rx.Calls >= minIntervalCalls && ry.Calls >= minIntervalCalls {
				m.Intervals++
			}
		}
		m.Before, m.After = side(b, bs), side(a, as)
		out = append(out, m)
	}
	return out
}

func sum(to *timeline.CounterRow, r timeline.CounterRow) {
	to.Calls, to.TotalMS, to.Rows = to.Calls+r.Calls, to.TotalMS+r.TotalMS, to.Rows+r.Rows
	to.SharedHit, to.SharedRead, to.TempBlocks, to.WALBytes = to.SharedHit+r.SharedHit, to.SharedRead+r.SharedRead, to.TempBlocks+r.TempBlocks, to.WALBytes+r.WALBytes
}

func side(r timeline.CounterRow, secs float64) Side {
	s := Side{Calls: r.Calls, TotalMS: round(r.TotalMS)}
	if secs > 0 {
		s.CallsPerSec = ptr(round(float64(r.Calls) / secs))
	}
	if n := float64(r.Calls); n > 0 {
		per := func(v float64) *float64 { return ptr(round(v / n)) }
		s.MeanMS, s.RowsPerCall, s.BlksPerCall = per(r.TotalMS), per(float64(r.Rows)), per(float64(r.SharedHit+r.SharedRead))
		s.TempPerCall, s.WALPerCall = per(float64(r.TempBlocks)), per(float64(r.WALBytes))
	}
	return s
}

// statements judges each statement over the steps from a given one on.
func (q *Request) statements(ms []Measured, before, after *period, from int, say func(string, string, string, ...any)) []Judgement {
	out := make([]Judgement, 0, len(ms))
	for _, m := range ms {
		var x, y []float64
		for i := from; i < len(after.steps) && i < len(before.steps); i++ {
			b, a := before.steps[i], after.steps[i]
			rb, ra := b.rows[m.QueryID], a.rows[q.Fix.newID(m.QueryID)]
			if b.usable && a.usable && !rb.Partial && !ra.Partial && rb.Calls >= minIntervalCalls && ra.Calls >= minIntervalCalls {
				x, y = append(x, rb.TotalMS/float64(rb.Calls)), append(y, ra.TotalMS/float64(ra.Calls))
			}
		}
		out = append(out, q.statement(m, x, y, func(code, format string, a ...any) { say(code, m.QueryID, format, a...) }))
	}
	return out
}

func (q *Request) statement(m Measured, x, y []float64, say func(code, format string, a ...any)) Judgement {
	j := Judgement{QueryID: m.QueryID, Outcome: Inconclusive}
	b, a := m.Before, m.After
	if m.Restarted > 0 {
		say("counters_restarted", "%d interval(s) are left out: the statement's counters started again in them", m.Restarted)
	}
	switch {
	case b.Calls == 0 && a.Calls == 0:
		say("not_seen", "it did not run in either period, or was too small to be listed")
		return j
	case min(a.Calls, b.Calls) < minCalls:
		say("too_few_calls", "too few calls to compare: %d before, %d after, %d needed on each side", b.Calls, a.Calls, minCalls)
		return j
	case min(len(x), len(y)) < minIntervals:
		say("too_few_intervals", "it ran often enough in %d interval(s) of both periods, %d are needed", len(x), minIntervals)
		return j
	}
	bm, am := *b.MeanMS, *a.MeanMS
	e, ok := verdict.Paired(verifydoc.Policy{MinEffect: minEffect, MinAbsoluteMS: minAbsoluteMS, MinRounds: minIntervals, MinCalls: minCalls}, x, y, bm, am, int(min(a.Calls, b.Calls)), 1)
	if !ok {
		say("no_time", "its time per call is zero in most intervals")
		return j
	}
	j.ChangePct, j.CI95Pct = ptr(round(100*e.Change)), []float64{round(100 * e.Low), round(100 * e.High)}
	numbers := fmt.Sprintf("%s ms per call before, %s ms after (%s in the typical interval, 95%% range %s to %s, %d and %d calls)",
		number(bm), number(am), percent(e.Change), percent(e.Low), percent(e.High), b.Calls, a.Calls)
	// The typical interval and all calls together have to say the same.
	all := math.Inf(1)
	if bm > 0 {
		all = am/bm - 1
	}
	tiny := math.Abs(am-bm) < minAbsoluteMS
	switch {
	case e.Outcome == verifydoc.PerfImproved && all <= -minEffect:
		j.Outcome = Confirmed
		say("faster", "%s", numbers)
	case e.Outcome == verifydoc.PerfRegressed && all >= minEffect:
		j.Outcome = Worse
		say("slower", "%s", numbers)
	case e.Outcome == verifydoc.PerfUnchanged && (tiny || math.Abs(all) < minEffect):
		j.Outcome = NoChange
		say("same_time", "%s", numbers)
	case e.Outcome == verifydoc.PerfInconclusive:
		say("too_noisy", "the intervals differ too much from each other: %s", numbers)
	default:
		say("uneven", "a few intervals say something else than the others: %s", numbers)
	}
	q.traffic(&j, b, a, say)
	return j
}

// traffic takes back what other work can explain: fewer or more rows for each call,
// or a call rate that moved while each call did the same work.
func (q *Request) traffic(j *Judgement, b, a Side, say func(code, format string, a ...any)) {
	large := func(x, y, floor float64) bool { return math.Abs(x-y) >= floor && max(x, y) >= trafficRatio*min(x, y) }
	doubt := func(code, text string) {
		j.Outcome = Inconclusive
		say(code, "%s", text)
	}
	if rb, ra := *b.RowsPerCall, *a.RowsPerCall; large(rb, ra, 1) {
		say("rows_changed", "each call handles %s rows, %s before", number(ra), number(rb))
		if ra < rb && j.Outcome == Confirmed || ra > rb && j.Outcome == Worse || j.Outcome == NoChange {
			doubt("other_work", "the calls do not do the same work as before, so their time cannot be compared")
		}
	}
	wb, wa := *b.BlksPerCall+*b.TempPerCall, *a.BlksPerCall+*a.TempPerCall
	less, more := wa <= (1-minEffect)*wb && wb-wa >= 1, wa >= (1+minEffect)*wb && wa-wb >= 1
	if less || more {
		say("blocks_changed", "each call reads %s blocks, %s before", number(wa), number(wb))
	}
	if cb, ca := *b.CallsPerSec, *a.CallsPerSec; large(cb, ca, 0) {
		say("calls_changed", "%s calls per second, %s before", number(ca), number(cb))
		if j.Outcome == Confirmed && ca < cb && !less || j.Outcome == Worse && ca > cb && !more {
			doubt("other_traffic", "each call reads as much as before, so the changed traffic can explain the difference")
		}
	}
	if q.Fix.Kind == CreateIndex && j.Outcome == Confirmed && !less {
		doubt("same_work", "it is faster, but each call reads as many blocks as before, which a new index would have changed")
	}
}

// combine is the verdict over all statements. One that got worse decides, as a slower
// neighbour does in a test; for the rest, the time they took before the change.
func combine(js []Judgement, ms []Measured) string {
	var all float64
	share := map[string]float64{}
	for i, j := range js {
		if j.Outcome == Worse {
			return Worse
		}
		t := ms[i].Before.TotalMS
		all, share[j.Outcome] = all+t, share[j.Outcome]+t
	}
	for _, v := range []string{Confirmed, NoChange} {
		if all > 0 && share[v] >= minShare*all {
			return v
		}
	}
	return Inconclusive
}

// writes measures what the statements that write to the table pay.
func (q *Request) writes(o *Observed, before, after *period, say func(string, string, string, ...any)) {
	if q.Fix.Kind != CreateIndex && q.Fix.Kind != DropIndex {
		return
	}
	ids := q.writers()
	switch {
	case q.Fix.Table == "":
		o.Unknown = append(o.Unknown, "what writes cost: the table of the index is not known")
	case len(q.Statements) == 0:
		o.Unknown = append(o.Unknown, "what writes cost: no statement texts were given")
	case len(ids) == 0:
		o.Unknown = append(o.Unknown, "what writes cost: no statement that writes to "+q.Fix.Table+" was seen")
	}
	for _, m := range q.measure(before, after, ids, func(id string) string { return id }) {
		o.Writes = append(o.Writes, m)
		if min(m.Before.Calls, m.After.Calls) < minCalls {
			o.Unknown = append(o.Unknown, fmt.Sprintf("what statement %s, which writes to the table, pays: it ran too rarely", m.QueryID))
			continue
		}
		text := fmt.Sprintf("a write to %s takes %s ms, %s before", q.Fix.Table, number(*m.After.MeanMS), number(*m.Before.MeanMS))
		if *m.Before.WALPerCall > 0 || *m.After.WALPerCall > 0 {
			text += fmt.Sprintf(", and writes %s of WAL, %s before", size(int64(*m.After.WALPerCall)), size(int64(*m.Before.WALPerCall)))
		}
		say("write_cost", m.QueryID, "%s", text)
	}
}

// round keeps four significant digits; more would claim a precision nobody has.
func round(v float64) float64 {
	if v == 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0
	}
	p := math.Pow(10, 3-math.Floor(math.Log10(math.Abs(v))))
	if p < 1 {
		return math.Round(v) // whole numbers stay as they are
	}
	return math.Round(v*p) / p
}

func number(v float64) string {
	switch {
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 1:
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.3g", v)
}

func size(n int64) string {
	units, v, i := []string{"bytes", "kB", "MB", "GB", "TB"}, float64(n), 0
	for ; v >= 1024 && i < len(units)-1; i++ {
		v /= 1024
	}
	if i == 0 {
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// percent writes a relative change. What still takes time is not 100% faster, so near
// that a decimal is kept, and it is cut, not rounded.
func percent(change float64) string {
	if change < -0.99 && change > -1 {
		return fmt.Sprintf("%+.1f%%", math.Trunc(1000*change)/10)
	}
	return fmt.Sprintf("%+.0f%%", 100*change)
}
