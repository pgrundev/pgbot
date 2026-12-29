package analysis

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// Thresholds of the query comparison.
const (
	minCallsPerWindow = 20   // fewer calls on either side: the mean is an anecdote
	latencyRatio      = 1.3  // per-call change that counts
	minLatencyMS      = 0.05 // and at least this much, so microseconds stay quiet
	volumeRatio       = 1.5  // change in calls per second that counts
	perCallRatio      = 1.5  // change in rows, blocks or spill per call that counts
	minExtraShare     = 0.05 // extra time as a share of the current window's query time
	minCoverage       = 0.5
	lockShareStep     = 0.2 // share of the query's sampled time spent waiting on locks
	spillBlocks       = 128 // 1 MB per call
)

const evExtraTime = "extra execution time"

// Change kinds.
const (
	ChangeSlower    = "slower_per_call"
	ChangeFaster    = "faster_per_call"
	ChangeMoreCalls = "more_calls"
	ChangeNew       = "new_load"
	ChangeNone      = "unchanged"
	ChangeWeak      = "not_comparable"
)

// Causes that can accompany a change, strongest evidence first.
const (
	CausePlan  = "plan_change"
	CauseLocks = "lock_waits"
	CauseSpill = "spills"
	CauseIO    = "more_io"
	CauseRows  = "more_rows"
)

// QuerySide is one window's total for a query. Means are total ÷ calls.
type QuerySide struct {
	Calls        int64   `json:"calls"`
	CallsPerSec  float64 `json:"calls_per_sec"`
	TotalMS      float64 `json:"total_ms"`
	MeanMS       float64 `json:"mean_ms"`
	RowsPerCall  float64 `json:"rows_per_call"`
	BlksPerCall  float64 `json:"shared_blks_per_call"`
	ReadsPerCall float64 `json:"shared_reads_per_call"`
	TempPerCall  float64 `json:"temp_blks_per_call"`
	Share        float64 `json:"share"`                // of the execution time of all listed top-level queries
	LockShare    float64 `json:"lock_share,omitempty"` // of this query's sampled session time
	TopWait      string  `json:"top_wait,omitempty"`   // the wait most of that time went to; empty = none, or not sampled
	sampled      bool
	partial      bool
	secs         float64
	hit, read    int64
	temp, rows   int64
}

// QueryChange explains one query's movement. ExtraMS is the difference between
// the current window and the baseline's rate over the same time, and splits
// exactly into VolumeMS (more or fewer calls) and LatencyMS (each call's cost).
type QueryChange struct {
	QueryID string `json:"query_id"`
	// Nested: called from inside a function, so its time is also the caller's.
	Nested    bool       `json:"nested,omitempty"`
	Text      string     `json:"text,omitempty"`
	Kind      string     `json:"kind"`
	Causes    []string   `json:"causes,omitempty"`
	ExtraMS   float64    `json:"extra_ms"`
	VolumeMS  float64    `json:"volume_ms"`
	LatencyMS float64    `json:"latency_ms"`
	Baseline  *QuerySide `json:"baseline,omitempty"`
	Current   *QuerySide `json:"current,omitempty"`
	Weak      []string   `json:"weak,omitempty"` // why to trust this less, or not at all
	PlanFrom  string     `json:"plan_from,omitempty"`
	PlanTo    string     `json:"plan_to,omitempty"`
	// Plans are the captured plans on either side of the current window's start.
	Plans *PlanEvidence `json:"plans,omitempty"`
}

// QueryComparison ranks every change by extra execution time.
type QueryComparison struct {
	Source      string         `json:"source,omitempty"` // monitor_history | inspect_runs
	Baseline    *advice.Window `json:"baseline,omitempty"`
	Current     *advice.Window `json:"current,omitempty"`
	Unavailable string         `json:"unavailable,omitempty"`
	Weak        []string       `json:"weak,omitempty"` // applies to the whole comparison
	Changes     []QueryChange  `json:"changes"`
}

// CompareQueries explains pair query by query. Plans add plan-change evidence
// when they carry the same query ID.
func CompareQueries(pair *WindowPair, plans []*plan.Document) *QueryComparison {
	out := &QueryComparison{Changes: []QueryChange{}}
	if pair == nil || pair.Baseline == nil || pair.Current == nil {
		out.Unavailable = "no two windows to compare"
		if pair != nil && pair.Unavailable != "" {
			out.Unavailable = pair.Unavailable
		}
		return out
	}
	b, c := pair.Baseline, pair.Current
	out.Source = pair.Source
	window := func(w *QueryWindow) *advice.Window {
		cov := roundSig(w.coverage())
		return &advice.Window{From: w.From, To: w.To, Coverage: &cov}
	}
	out.Baseline, out.Current = window(b), window(c)
	for _, w := range []struct {
		name string
		w    *QueryWindow
	}{{"baseline", b}, {"current", c}} {
		for _, r := range w.w.Weak {
			out.Weak = append(out.Weak, w.name+": "+r)
		}
		if cov := w.w.coverage(); cov < minCoverage {
			out.Weak = append(out.Weak, fmt.Sprintf("%s: only %.0f%% of the period was observed", w.name, cov*100))
		}
	}
	if r := b.seconds() / c.seconds(); r > 20 || r < 0.05 {
		out.Weak = append(out.Weak, fmt.Sprintf("the windows differ in length (%s and %s), so daily or weekly patterns can look like changes",
			shortDur(b.seconds()), shortDur(c.seconds())))
	}

	// Windows from a source that does not know the level have it nowhere.
	top := func(q telemetry.QueryDelta) bool { return q.TopLevel }
	leveled := slices.ContainsFunc(b.Queries, top) || slices.ContainsFunc(c.Queries, top)
	base, cur := sides(b, leveled), sides(c, leveled)
	keys := slices.SortedFunc(maps.Keys(cur), func(x, y timeline.Statement) int {
		return cmp.Or(cmp.Compare(x.ID, y.ID), cmp.Compare(level(x.TopLevel), level(y.TopLevel)))
	})
	for _, k := range keys {
		id := k.ID
		ch := compareOne(id, base[k], cur[k], b)
		if ch.Nested = !k.TopLevel; ch.Nested {
			ch.Weak = append(ch.Weak, "it runs inside a function, so this time is also part of the caller's")
		}
		if ch.Kind != ChangeWeak {
			ch.PlanFrom, ch.PlanTo = planChange(plans, id, b, c)
			if ch.PlanFrom != "" {
				ch.Causes = append([]string{CausePlan}, ch.Causes...)
			}
			if ch.Kind == ChangeSlower || ch.Kind == ChangeMoreCalls {
				ch.Plans = plansAround(plans, id, b, c)
			}
		}
		ch.Text = texts(id, c, b)
		out.Changes = append(out.Changes, ch)
	}
	slices.SortStableFunc(out.Changes, func(x, y QueryChange) int {
		return cmp.Or(cmp.Compare(y.ExtraMS, x.ExtraMS), cmp.Compare(x.QueryID, y.QueryID))
	})
	return out
}

func texts(id string, ws ...*QueryWindow) string {
	for _, w := range ws {
		for _, q := range w.Queries {
			if q.QueryID == id && q.Text != "" {
				return conn.ScrubQueryText(q.Text)
			}
		}
	}
	return ""
}

// sides sums a window by statement and level, as a history report does.
func sides(w *QueryWindow, leveled bool) map[timeline.Statement]*QuerySide {
	rows := make([]timeline.CounterRow, len(w.Queries))
	for i, q := range w.Queries {
		rows[i] = timeline.CounterRow{QueryID: q.QueryID, TopLevel: q.TopLevel || !leveled, Calls: q.Calls, TotalMS: q.TotalMS, Rows: q.Rows,
			SharedHit: q.SharedHit, SharedRead: q.SharedRead, TempBlocks: q.TempBlocks, Partial: q.Partial}
	}
	list, stats := timeline.Count(rows)
	out, secs, all := map[timeline.Statement]*QuerySide{}, w.seconds(), 0.0
	for _, q := range list {
		out[timeline.Statement{ID: q.QueryID, TopLevel: q.TopLevel}] = &QuerySide{secs: secs, Calls: *q.Calls, TotalMS: *q.TotalMS,
			rows: q.Rows, hit: q.SharedHit, read: q.SharedRead, temp: q.TempBlocks, partial: q.Partial}
		if q.TopLevel {
			all += *q.TotalMS
		}
	}
	load, lock := map[string]float64{}, map[string]float64{}
	samples := map[string]int{}
	waits := map[string]map[string]float64{}
	for _, l := range w.Load {
		load[l.QueryID] += l.Seconds
		samples[l.QueryID] += l.Samples
		if waits[l.QueryID] == nil {
			waits[l.QueryID] = map[string]float64{}
		}
		waits[l.QueryID][waitLabel(l)] += l.Seconds
		if l.WaitClass == "Lock" {
			lock[l.QueryID] += l.Seconds
		}
	}
	for k, s := range out {
		id := k.ID
		if all > 0 {
			s.Share = roundSig(s.TotalMS / all)
		}
		if n := float64(s.Calls); n > 0 {
			s.MeanMS, s.RowsPerCall = roundSig(s.TotalMS/n), roundSig(float64(s.rows)/n)
			s.BlksPerCall, s.ReadsPerCall = roundSig(float64(s.hit+s.read)/n), roundSig(float64(s.read)/n)
			s.TempPerCall = roundSig(float64(s.temp) / n)
		}
		s.TotalMS = roundSig(s.TotalMS)
		s.CallsPerSec = roundSig(float64(s.Calls) / secs)
		if q := timeline.Owner(stats, id); q.TopLevel == k.TopLevel && samples[id] >= 10 && load[id] > 0 {
			s.sampled, s.LockShare = true, roundSig(lock[id]/load[id])
			top := ""
			for w, sec := range waits[id] {
				if best := waits[id][top]; top == "" || sec > best || sec == best && w < top {
					top = w
				}
			}
			if top != noWait {
				s.TopWait = top
			}
		}
	}
	return out
}

const noWait = "none"

// waitLabel names a wait as pg_stat_activity does: class:event.
func waitLabel(l telemetry.LoadSample) string {
	class, event := model.CountedWait(l.WaitClass, l.WaitEvent)
	if class == noWait || class == "" {
		return noWait
	}
	if e := strings.TrimPrefix(event, class+":"); e != "" {
		return class + ":" + e
	}
	return class
}

func compareOne(id string, b, c *QuerySide, bw *QueryWindow) QueryChange {
	ch := QueryChange{QueryID: id, Baseline: b, Current: c}
	if b == nil {
		ch.ExtraMS = c.TotalMS
		if bw.Floor != nil { // it may have run before, below the baseline list's cut
			ch.ExtraMS = c.TotalMS - *bw.Floor/bw.seconds()*c.secs
			ch.Weak = append(ch.Weak, "it was not among the baseline's stored queries, which is not proof that it is new")
		}
		ch.ExtraMS = roundSig(math.Max(0, ch.ExtraMS))
		ch.VolumeMS, ch.Kind = ch.ExtraMS, ChangeNew
		if ch.ExtraMS == 0 {
			ch.Kind = ChangeWeak
		}
		return ch
	}
	if c.partial || b.partial {
		ch.Weak = append(ch.Weak, "the statistics entry restarted inside a window (eviction or reset), so its counts are a minimum")
	}
	if b.Calls < minCallsPerWindow || c.Calls < minCallsPerWindow {
		ch.Weak = append(ch.Weak, fmt.Sprintf("too few calls to compare (%d before, %d now; %d needed)", b.Calls, c.Calls, minCallsPerWindow))
		ch.Kind = ChangeWeak
		return ch
	}
	bMean, cMean := b.TotalMS/float64(b.Calls), c.TotalMS/float64(c.Calls)
	// Baseline calls over the current window's length. The conversion rounds the
	// product, so arm64 cannot fuse it into the subtraction below and answer
	// differently from amd64.
	bCalls := float64(float64(b.Calls) / b.secs * c.secs)
	ch.VolumeMS = roundSig((float64(c.Calls) - bCalls) * bMean)
	ch.LatencyMS = roundSig(float64(c.Calls) * (cMean - bMean))
	ch.ExtraMS = roundSig(ch.VolumeMS + ch.LatencyMS)

	slower := cMean >= latencyRatio*bMean && cMean-bMean >= minLatencyMS
	busier := float64(c.Calls) >= volumeRatio*bCalls && !b.partial
	faster := cMean*latencyRatio <= bMean && bMean-cMean >= minLatencyMS
	switch {
	case slower && (!busier || ch.LatencyMS >= ch.VolumeMS):
		ch.Kind = ChangeSlower
	case faster && ch.ExtraMS <= 0: // more calls, yet less time in total
		ch.Kind = ChangeFaster
	case busier:
		ch.Kind = ChangeMoreCalls
	case faster:
		ch.Kind = ChangeFaster
	default:
		ch.Kind = ChangeNone
	}
	grew := func(before, now, floor float64) bool { return now >= perCallRatio*before && now-before >= floor }
	if c.sampled && c.LockShare-b.LockShare >= lockShareStep {
		ch.Causes = append(ch.Causes, CauseLocks)
	}
	if grew(b.TempPerCall, c.TempPerCall, spillBlocks/8) {
		ch.Causes = append(ch.Causes, CauseSpill)
	}
	if grew(b.BlksPerCall, c.BlksPerCall, 10) || grew(b.ReadsPerCall, c.ReadsPerCall, 10) {
		ch.Causes = append(ch.Causes, CauseIO)
	}
	if grew(b.RowsPerCall, c.RowsPerCall, 1) {
		ch.Causes = append(ch.Causes, CauseRows)
	}
	return ch
}

// planChange compares the plan structures seen for a query in each window. One
// clear structure per side is required; a mix proves nothing about the change.
func planChange(plans []*plan.Document, id string, b, c *QueryWindow) (from, to string) {
	dominant := func(w *QueryWindow) string {
		hash := ""
		for _, p := range plans {
			if p.QueryID != id || p.Linkage != plan.LinkQueryID || p.ObservedAt.Before(w.From) || !p.ObservedAt.Before(w.To) {
				continue
			}
			if hash != "" && hash != p.StructureHash {
				return ""
			}
			hash = p.StructureHash
		}
		return hash
	}
	from, to = dominant(b), dominant(c)
	if from == "" || to == "" || from == to {
		return "", ""
	}
	return from, to
}

// Queries turns the comparison into advice, plus what one snapshot alone shows.
func Queries(c *model.Context, cmpr *QueryComparison) (out []advice.Advice, notes []string) {
	add := func(a advice.Advice) {
		a.Advisor, a.Basis = advice.AdvisorQuery, advice.BasisWorkload
		a.Limitations = append(a.Limitations, "pg_stat_statements keeps totals, not percentiles: a few very slow calls can hide in a mean")
		out = append(out, finish(a))
	}
	if cmpr.Unavailable != "" {
		notes = append(notes, "query: "+cmpr.Unavailable)
	}
	var window float64
	for _, ch := range cmpr.Changes {
		if ch.Current != nil && !ch.Nested {
			window += ch.Current.TotalMS
		}
	}
	weak := 0
	for _, ch := range cmpr.Changes {
		if ch.Kind == ChangeWeak {
			weak++
		}
		if a, ok := changeAdvice(ch, cmpr, window); ok {
			add(a)
		}
	}
	if weak > 0 {
		notes = append(notes, fmt.Sprintf("query: %d of %d queries had too few calls or restarted counters and were not judged", weak, len(cmpr.Changes)))
	}
	for _, a := range spills(c) {
		add(a)
	}
	return out, notes
}

func changeAdvice(ch QueryChange, cmpr *QueryComparison, windowMS float64) (advice.Advice, bool) {
	if ch.ExtraMS <= 0 || windowMS <= 0 || ch.ExtraMS < minExtraShare*windowMS {
		return advice.Advice{}, false
	}
	a := advice.Advice{
		QueryID: ch.QueryID, Severity: model.SeverityWarn, Window: cmpr.Current, Comparison: cmpr.Baseline,
		Limitations: append(slices.Clone(cmpr.Weak), ch.Weak...),
		Rollback:    "nothing is changed by this advice",
		Verify:      advice.Verify{Reason: "needs a rewritten query or an index to test; this step is a diagnosis"},
	}
	if ch.Nested {
		a.Object = "inside a function" // the same statement can also be called by itself
	}
	a.Evidence = []advice.Evidence{num(evExtraTime, ch.ExtraMS/1000, "s", model.ExactnessCumulative)}
	conf := 0.75
	if ch.Kind == ChangeNew {
		// Only a sizeable share of the load deserves a line of its own.
		if ch.ExtraMS < 0.2*windowMS || ch.Current.Calls < minCallsPerWindow {
			return a, false
		}
		a.Rule, a.Severity = "query.new_load", model.SeverityInfo
		a.Title = fmt.Sprintf("A query not seen in the baseline now takes %.0f%% of execution time", 100*ch.ExtraMS/windowMS)
		a.Evidence = append(a.Evidence, num("calls", float64(ch.Current.Calls), "calls", model.ExactnessCumulative),
			num("mean time per call", ch.Current.MeanMS, "ms", model.ExactnessCumulative))
		a.Action = "Check whether a deploy or a job introduced it, then look at its plan."
		a.Confidence = confidence(0.6, len(a.Limitations))
		return a, true
	}
	b, c := ch.Baseline, ch.Current
	a.Evidence = append(a.Evidence,
		num("from more calls", ch.VolumeMS/1000, "s", model.ExactnessCumulative),
		num("from slower calls", ch.LatencyMS/1000, "s", model.ExactnessCumulative),
		versus("mean time per call", b.MeanMS, c.MeanMS, "ms", model.ExactnessCumulative),
		versus("share of execution time", b.Share, c.Share, "ratio", model.ExactnessCumulative),
		versus("calls per second", b.CallsPerSec, c.CallsPerSec, "calls/s", model.ExactnessCumulative),
		versus("rows per call", b.RowsPerCall, c.RowsPerCall, "rows", model.ExactnessCumulative),
		versus("blocks per call", b.BlksPerCall, c.BlksPerCall, "blocks", model.ExactnessCumulative))
	if b.TempPerCall > 0 || c.TempPerCall > 0 {
		a.Evidence = append(a.Evidence, versus("temporary blocks per call", b.TempPerCall, c.TempPerCall, "blocks", model.ExactnessCumulative))
	}
	if c.sampled {
		a.Evidence = append(a.Evidence, versus("share of time waiting on locks", b.LockShare, c.LockShare, "ratio", model.ExactnessSampled))
	}
	if b.TopWait != "" || c.TopWait != "" {
		a.Evidence = append(a.Evidence, text("mostly waiting on", cmp.Or(b.TopWait, "nothing")+" -> "+cmp.Or(c.TopWait, "nothing")))
	}
	if ch.PlanFrom != "" {
		a.Evidence = append(a.Evidence, text("plan structure", ch.PlanFrom+" -> "+ch.PlanTo))
	}
	if ch.Plans != nil {
		a.Evidence = append(a.Evidence, text("captured plans", ch.Plans.Summary))
	}
	switch ch.Kind {
	case ChangeSlower:
		a.Rule = "query.slower_per_call"
		a.Title = fmt.Sprintf("Each call is %.1f times slower (%s to %s ms)", c.MeanMS/max(b.MeanMS, 1e-4), ms(b.MeanMS), ms(c.MeanMS))
		a.Action = nextStep(ch.Causes)
	case ChangeMoreCalls:
		a.Rule = "query.more_calls"
		speed := "each call costs about the same"
		if c.MeanMS*latencyRatio <= b.MeanMS {
			speed = "each call is faster than before"
		} else if ch.LatencyMS > 0 && c.MeanMS >= latencyRatio*b.MeanMS {
			speed = "each call is also slower"
		}
		// From the counts: the shown rate of a rare query rounds to zero.
		a.Title = fmt.Sprintf("Runs %.1f times as often; %s", float64(c.Calls)/c.secs/(float64(b.Calls)/b.secs), speed)
		a.Action = "Look at the caller, not the SQL: a retry loop, a missing cache, one query per row, or real growth."
	default:
		return a, false
	}
	if ch.Plans != nil {
		a.Command = ch.Plans.Diff
	}
	if len(ch.Causes) > 0 {
		names := make([]string, len(ch.Causes))
		for i, k := range ch.Causes {
			names[i] = strings.ReplaceAll(k, "_", " ")
		}
		a.Evidence = append(a.Evidence, text("moved together with", strings.Join(names, ", ")))
	}
	if ch.ExtraMS < 0.2*windowMS {
		a.Severity = model.SeverityInfo
	}
	a.Assumptions = []string{"the same query ID did the same kind of work in both windows; parameter values are not visible"}
	a.Confidence = confidence(conf, len(a.Limitations))
	return a, true
}

// confidence drops with every reason to doubt the comparison.
func confidence(base float64, reasons int) float64 {
	return math.Max(0.2, base-0.15*float64(reasons))
}

func nextStep(causes []string) string {
	if len(causes) == 0 {
		return "Rows, blocks and spills per call did not move. Look at a plan (pgbot sql explain, or auto_explain), lock waits and CPU pressure."
	}
	switch causes[0] {
	case CausePlan:
		return "The plan changed between the windows. Check statistics and dropped indexes."
	case CauseLocks:
		return "The time goes to waiting on locks, not to execution. Find the blocking sessions; a new index or rewrite will not help."
	case CauseSpill:
		return "Sorts or hashes now spill to disk. Check row growth and estimates first; then consider work_mem for this role or query only."
	case CauseIO:
		return "Each call touches more blocks. Look for a lost index, a changed plan or a table that has grown."
	}
	return "Each call returns more rows. Check for a missing LIMIT or filter in the caller before tuning the database."
}

// spills needs only one snapshot: a query writing temporary files on every call.
func spills(c *model.Context) (out []advice.Advice) {
	if c.Queries == nil {
		return nil
	}
	for _, q := range c.Queries.Top {
		if q.TempBlocks == nil || q.Calls < minCallsPerWindow || q.TotalMS < 0.05*c.Queries.TotalExecMS {
			continue
		}
		per := float64(*q.TempBlocks) / float64(q.Calls)
		if per < spillBlocks {
			continue
		}
		out = append(out, advice.Advice{
			Rule: "query.spills_every_call", Severity: model.SeverityInfo, QueryID: fmt.Sprint(q.QueryID), Confidence: 0.6,
			Title:  fmt.Sprintf("Writes about %s of temporary files per call", bytesText(int64(per)*8192/2)),
			Window: statsWindow(c),
			Evidence: []advice.Evidence{
				num("temporary blocks per call", per, "blocks", model.ExactnessCumulative),
				num("calls", float64(q.Calls), "calls", model.ExactnessCumulative),
				num("mean time per call", q.MeanMS, "ms", model.ExactnessCumulative),
				text("work_mem", cmp.Or(param(c, "work_mem"), "unknown")),
			},
			Assumptions: []string{"every spilled block is written once and read once"},
			Limitations: []string{"which sort or hash spills is only visible in a plan"},
			Action:      "Look at the plan first: a sort an index could supply, or a join that produces far more rows than needed. Raise work_mem only for this role or transaction.",
			Risks:       []string{"work_mem applies to every sort and hash of every session; raising it globally can exhaust memory"},
			Rollback:    "reset work_mem for the role or session",
			Verify:      advice.Verify{Reason: "needs a rewrite or an index to test"},
		})
	}
	return out
}

func ms(v float64) string {
	switch {
	case v >= 100:
		return fmt.Sprintf("%.0f", v)
	case v >= 1:
		return fmt.Sprintf("%.1f", v)
	}
	return fmt.Sprintf("%.3f", v)
}

func shortDur(sec float64) string {
	return strings.TrimSuffix(time.Duration(sec*float64(time.Second)).Round(time.Second).String(), "0s")
}

func naptime(c *model.Context) time.Duration {
	s := strings.NewReplacer("min", "m", " ", "").Replace(param(c, "autovacuum_naptime"))
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return time.Minute
}
