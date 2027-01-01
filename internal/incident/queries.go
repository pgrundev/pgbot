package incident

import (
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

const (
	walKey   = "wal_bytes"
	callsKey = "statement_calls"

	// A rate is judged once its baseline holds this many intervals like the one at hand.
	rateIntervals = 20
	// queryFade: what a query's baseline keeps when it learns, so that it follows a
	// slow, normal drift. WAL follows the day instead: jobs run at night.
	queryFade  = 0.98
	walSeconds = 86400

	walFloor = 1 << 20 // bytes per second; less is no spike, whatever the average

	// A regression must cost something: a few microseconds more are not worth a
	// message, whatever the ratio.
	regressionMinMS    = 1    // per call
	regressionMinExtra = 1000 // milliseconds in all, per batch
)

// QueryKey names a statement: its id, who ran it and whether it was nested.
func QueryKey(q telemetry.QueryDelta) string {
	return q.QueryID + "/" + q.UserScope + "/" + strconv.FormatBool(q.TopLevel)
}

// learn adds an interval to a baseline after fading what it held.
func (s *step) learn(x Baseline, keep float64) {
	// fade rounds the product before the add, so arm64 cannot fuse the two and
	// learn a baseline that differs from amd64's in its last digits.
	fade := func(v float64) float64 { return float64(v * keep) }
	if old := s.baselines[x.Key]; old != nil {
		x.Calls, x.TotalMS, x.Seconds = fade(old.Calls)+x.Calls, fade(old.TotalMS)+x.TotalMS, fade(old.Seconds)+x.Seconds
		x.IOCalls, x.Reads, x.Temp = fade(old.IOCalls)+x.IOCalls, fade(old.Reads)+x.Reads, fade(old.Temp)+x.Temp
	}
	s.baselines[x.Key] = &x
}

// usual is a baseline's rate per second, if it has seen enough.
func (s *step) usual(key string, interval float64) (rate float64, ok bool) {
	b := s.baselines[key]
	if b == nil || b.Seconds < rateIntervals*interval || b.Seconds <= 0 || b.Calls <= 0 {
		return 0, false
	}
	return b.Calls / b.Seconds, true
}

func (s *step) wal(b *telemetry.Batch) []reading {
	w, ok := metric(b, "pg_wal_bytes")
	if !ok || w.seconds <= 0 {
		return nil
	}
	sample := Baseline{Key: walKey, Calls: w.sum, Seconds: w.seconds, At: &s.at}
	calm := s.active(id{WALSpike, walKey}) == nil
	var out []reading
	if usual, ok := s.usual(walKey, w.seconds); ok {
		rate := w.sum / w.seconds
		r := one(WALSpike, walKey, rate/max(usual, walFloor/10), map[string]any{"bytes_per_second": rate, "usual_bytes_per_second": usual})
		r.minor, r.sample = rate < walFloor, &sample
		calm = calm && (r.minor || r.high < s.rules[WALSpike].Threshold)
		out = append(out, r)
	}
	if calm {
		s.learn(sample, 1-math.Min(1, w.seconds/walSeconds))
	}
	return out
}

// queries judges each statement against fixed limits and against its own past,
// and teaches its baseline from calm intervals only.
//
// While sessions queue for locks, statements are slower for that reason. Then only
// two kinds are judged, and nothing is learned: one that did not wait for locks, and
// one that waits behind an open blocking incident, which will explain it.
func (s *step) queries(b *telemetry.Batch, blocked bool) (out []reading) {
	qs := slices.DeleteFunc(slices.Clone(b.Queries), func(q telemetry.QueryDelta) bool { return q.Partial || q.Calls <= 0 }) // a floor is no comparison
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].TotalMS > qs[j].TotalMS })
	qs = qs[:min(len(qs), telemetry.MaxQueries)]

	all, polled := metric(b, "pg_statement_calls")
	interval := s.wall
	if polled && all.seconds > 0 {
		interval = all.seconds
	}
	usualAll, okAll := s.usual(callsKey, interval)
	regressed, slow, spiking := s.rules[QueryRegression], s.rules[SlowQuery], s.rules[QueryCalls]
	loud := false // some statement's calls are out of the ordinary

	for _, q := range qs {
		if blocked && !s.judgeable(q.QueryID) {
			continue
		}
		key, calls := QueryKey(q), float64(q.Calls)
		mean, rate := q.TotalMS/calls, calls/interval
		sample := Baseline{Key: key, Calls: calls, TotalMS: q.TotalMS, Seconds: interval, At: &s.at,
			IOCalls: calls, Reads: float64(q.SharedRead), Temp: float64(q.TempBlocks)}
		slower := s.active(id{QueryRegression, key}) != nil
		calm := !slower && s.active(id{QueryCalls, key}) == nil

		if base := s.baselines[key]; base != nil && base.Calls >= float64(regressed.MinCalls)*3 && base.TotalMS > 0 {
			usual := base.TotalMS / base.Calls
			ratio := mean / usual
			if regressed.Enabled && ratio >= regressed.Threshold {
				calm = false
			}
			if calls >= float64(regressed.MinCalls) {
				r := one(QueryRegression, key, ratio, map[string]any{"query_id": q.QueryID, "mean_ms": mean, "baseline_mean_ms": usual, "calls": q.Calls, "baseline_calls": base.Calls,
					"extra_ms": (mean - usual) * calls, "rows_per_call": float64(q.Rows) / calls, "reads_per_call": float64(q.SharedRead) / calls, "temp_blocks": q.TempBlocks})
				r.title = "Query " + q.QueryID + " slower than usual"
				r.minor = mean-usual < regressionMinMS || (mean-usual)*calls < regressionMinExtra
				slower = slower || regressed.Enabled && !r.minor && ratio >= regressed.Threshold
				out = append(out, r)
			}
		}
		if usual, ok := s.usual(key, interval); ok && !blocked {
			growth := rate / usual
			if others := usualAll - usual; okAll && others > 0 { // more traffic is no loop
				growth /= max(1, (all.sum/interval-rate)/others)
			}
			r := one(QueryCalls, key, growth, map[string]any{"query_id": q.QueryID, "calls": q.Calls, "calls_per_second": rate, "usual_calls_per_second": usual})
			r.title = "Query " + q.QueryID + " called far more often than usual"
			r.minor, r.sample = calls < float64(spiking.MinCalls), &sample
			if spiking.Enabled && !r.minor && growth >= spiking.Threshold {
				calm, loud = false, true
			}
			out = append(out, r)
		}
		// Slower than usual says more than slow, so that is what is reported.
		if k := (id{SlowQuery, key}); calls >= float64(slow.MinCalls) && (!slower || s.active(k) != nil) {
			r := one(SlowQuery, key, mean, map[string]any{"query_id": q.QueryID, "mean_ms": mean, "calls": q.Calls, "total_ms": q.TotalMS,
				"rows_per_call": float64(q.Rows) / calls, "reads_per_call": float64(q.SharedRead) / calls, "temp_blocks": q.TempBlocks})
			r.title = "Query " + q.QueryID + " is slow"
			out = append(out, r)
		}
		if calm && !blocked {
			s.learn(sample, queryFade)
		}
	}
	if blocked {
		return out
	}
	if polled && !loud {
		s.learn(Baseline{Key: callsKey, Calls: all.sum, Seconds: interval, At: &s.at}, queryFade)
	}
	if polled && complete(b) { // a statement that is not listed was not called
		seen := listed(b)
		for _, k := range s.known(QueryCalls) {
			if !seen[k.key] {
				out = append(out, reading{id: k})
			}
		}
	}
	return out
}

// judgeable reports whether a statement's time says something while sessions queue
// for locks.
func (s *step) judgeable(query string) bool {
	if s.facts.load[query] <= 0 {
		return false // not known whether it waited
	}
	if s.facts.lock[query] == 0 {
		return true
	}
	rule := s.rules[Blocking]
	return slices.ContainsFunc(s.facts.chains, func(c *blockedBy) bool {
		return c.queries[query] > 0 && rule.Enabled && (c.longest >= rule.Threshold || s.active(c.id) != nil)
	})
}

func listed(b *telemetry.Batch) map[string]bool {
	seen := map[string]bool{}
	for _, q := range b.Queries {
		seen[QueryKey(q)] = true
	}
	return seen
}

// complete reports whether a statement that is not listed did not run.
func complete(b *telemetry.Batch) bool {
	return status(b, "statements") == telemetry.StatusOK && len(b.Queries) < telemetry.MaxQueries
}

// unseen ends what is known of a query that stopped running: nothing measures it
// any more, so it cannot recover either.
func (s *step) unseen(b *telemetry.Batch) {
	seen, proof := listed(b), complete(b)
	for _, kind := range []string{QueryRegression, SlowQuery} {
		for _, k := range s.known(kind) {
			x := s.signals[k]
			if x == nil {
				x = &Signal{Kind: k.kind, Key: k.key}
				s.signals[k] = x
			}
			switch {
			case seen[k.key]:
				x.QuietSeconds = 0
			case proof:
				x.QuietSeconds += s.seconds
			}
			if x.QuietSeconds < quietAfter.Seconds() {
				continue
			}
			delete(s.signals, k)
			if in := s.active(k); in != nil {
				s.resolve(k, value(in.Observed), NotSeen)
			}
		}
	}
}
