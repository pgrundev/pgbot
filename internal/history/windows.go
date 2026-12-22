package history

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// baselineFactor is how many times longer than the recent window the baseline
// may be. A longer baseline smooths a burst; a shorter one is used when
// collection has not run that long.
const baselineFactor = 4

// Window is one period of collected statements and load. It never reaches
// before the first kept sample or past the newest batch.
type Window struct {
	Range
	Coverage Coverage // of the activity polls, over Range
	Gaps     []Gap
	// StatementSeconds is the time for which pg_stat_statements movement was
	// measured: calls per second divide by it.
	StatementSeconds float64
	Queries          []telemetry.QueryDelta // one per query id, with its text
	Load             []telemetry.LoadSample
}

// OpenExisting opens a history file that is already there. It returns
// ErrNoHistory instead of creating one.
func OpenExisting(path string) (*Store, error) {
	if path == "" {
		var err error
		if path, err = DefaultPath(); err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, ErrNoHistory
	} else if err != nil {
		return nil, err
	}
	return Open(path, Limits{})
}

// Windows returns the last length of collected data up to now and the period
// just before it, or the reason why there are no two periods to compare.
func (s *Store) Windows(target string, now time.Time, length time.Duration) (baseline, current *Window, reason string, err error) {
	var first, last int64
	err = s.db.QueryRow(`SELECT max(t.first_at, coalesce(min(c.ts), 0) * 1000), t.last_at FROM targets t LEFT JOIN coverage c ON c.target = t.target
		WHERE t.target = ? GROUP BY t.target`, target).Scan(&first, &last)
	if err != nil {
		if _, terr := s.Target(target); terr != nil {
			return nil, nil, "", terr // ErrNoHistory
		}
		return nil, nil, "", err
	}
	length = max(length, time.Minute)
	started, to := time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
	if to.After(now) {
		to = now.UTC()
	}
	stamp := func(t time.Time) string { return t.Format("2006-01-02 15:04 MST") }
	// The newest minute is written when it is over, so a running collector is up
	// to a few minutes behind. Older than that, the data is not about now.
	if now.Sub(to) > max(length/2, 5*time.Minute) {
		return nil, nil, "it ends at " + stamp(to) + ", so it says nothing about now", nil
	}
	split, err := s.boundary(target, to.Add(-length))
	if err != nil {
		return nil, nil, "", err
	}
	if split.Sub(started) < length/2 {
		return nil, nil, fmt.Sprintf("it begins at %s, too late for a baseline before the last %s", stamp(started), short(length)), nil
	}
	from, err := s.boundary(target, split.Add(-baselineFactor*length))
	if err != nil {
		return nil, nil, "", err
	}
	if from.Before(started) {
		from = started
	}
	if baseline, err = s.window(target, Range{From: from, To: split}); err != nil {
		return nil, nil, "", err
	}
	if current, err = s.window(target, Range{From: split, To: to}); err != nil {
		return nil, nil, "", err
	}
	for _, w := range []struct {
		name string
		w    *Window
	}{{"the baseline period", baseline}, {"the recent period", current}} {
		switch {
		case w.w.Coverage.CoveredSeconds == 0 && w.w.StatementSeconds == 0:
			return nil, nil, "nothing was observed in " + w.name, nil
		case w.w.StatementSeconds == 0:
			return nil, nil, "it has no pg_stat_statements counters for " + w.name, nil
		}
	}
	return baseline, current, "", nil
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

// boundary moves t back to the start of the bucket that holds it, so that no
// bucket is split between two windows.
func (s *Store) boundary(target string, t time.Time) (time.Time, error) {
	hour := t.UTC().Truncate(time.Hour)
	var folded bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM coverage WHERE target = ? AND res = 3600 AND ts = ?)`, target, hour.Unix()).Scan(&folded)
	if folded {
		return hour, err
	}
	return t.UTC().Truncate(time.Minute), err
}

func (s *Store) window(target string, rg Range) (*Window, error) {
	res := time.Minute
	var folded bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM coverage WHERE target = ? AND res = 3600 AND ts + 3600 > ? AND ts < ?)`,
		target, rg.From.Unix(), rg.To.Unix()).Scan(&folded); err != nil {
		return nil, err
	}
	if folded {
		res = time.Hour
	}
	w := &Window{Range: rg}
	// Whole buckets for reading, the real bounds for what is claimed.
	buckets := Range{From: rg.From.Truncate(res), To: timeline.Ceil(rg.To, res)}
	covered, err := s.coverage(target, buckets, int64(res.Seconds()))
	if err != nil {
		return nil, err
	}
	w.Coverage, w.Gaps = timeline.Observe(buckets, res, rg.To, &buckets.From, timeline.Observed{Rows: covered})
	w.Coverage.WallSeconds = rg.Seconds()
	w.Coverage.CoveredSeconds = min(w.Coverage.CoveredSeconds, w.Coverage.WallSeconds)
	if w.Coverage.WallSeconds > 0 {
		w.Coverage.Ratio = w.Coverage.CoveredSeconds / w.Coverage.WallSeconds
	}
	if len(w.Gaps) > 0 && w.Gaps[0].From.Before(rg.From) {
		w.Gaps[0].From = rg.From
	}
	if err := s.db.QueryRow(`SELECT coalesce(sum(interval_s), 0) FROM metrics WHERE target = ? AND name = 'pg_statement_calls' AND ts >= ? AND ts < ?`,
		target, buckets.From.Unix(), buckets.To.Unix()).Scan(&w.StatementSeconds); err != nil {
		return nil, err
	}
	w.StatementSeconds = min(w.StatementSeconds, rg.Seconds())

	texts, err := s.queryTexts(target)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT query_id, sum(calls), sum(total_ms), sum(rows), sum(hit), sum(read), sum(temp), sum(wal), max(partial)
		FROM queries WHERE target = ? AND ts >= ? AND ts < ? GROUP BY 1 ORDER BY 1`, target, buckets.From.Unix(), buckets.To.Unix())
	if w.Queries, err = scan(rows, err, func(q *telemetry.QueryDelta) []any {
		return []any{&q.QueryID, &q.Calls, &q.TotalMS, &q.Rows, &q.SharedHit, &q.SharedRead, &q.TempBlocks, &q.WALBytes, &q.Partial}
	}); err != nil {
		return nil, err
	}
	for i := range w.Queries {
		q := &w.Queries[i]
		q.TopLevel, q.Text = true, texts[q.QueryID]
	}
	rows, err = s.db.Query(`SELECT wait_class, wait_event, query_id, sum(seconds), sum(samples) FROM load
		WHERE target = ? AND ts >= ? AND ts < ? GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, target, buckets.From.Unix(), buckets.To.Unix())
	w.Load, err = scan(rows, err, func(l *telemetry.LoadSample) []any {
		return []any{&l.WaitClass, &l.WaitEvent, &l.QueryID, &l.Seconds, &l.Samples}
	})
	return w, err
}

func (s *Store) queryTexts(target string) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT query_id, text FROM query_text WHERE target = ?`, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	texts := map[string]string{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		texts[id] = text
	}
	return texts, rows.Err()
}

// PlansAround returns, for every query with captured plans, the last one before
// split and the first of each structure in [from, split) and in [split, to).
func (s *Store) PlansAround(target string, from, split, to time.Time) ([]telemetry.PlanRecord, error) {
	return decodeAll[telemetry.PlanRecord](s, `SELECT record FROM (
		SELECT record, at,
			row_number() OVER (PARTITION BY query_id, at < ?2 ORDER BY at DESC, plan_id) AS newest,
			row_number() OVER (PARTITION BY query_id, structure_hash, at < ?2, at < ?1 ORDER BY at, plan_id) AS oldest
		FROM plans WHERE target = ?3 AND at < ?4 AND query_id <> '')
		WHERE at < ?2 AND newest = 1 OR at >= ?1 AND oldest = 1
		ORDER BY at DESC LIMIT 1000`, from.UnixMilli(), split.UnixMilli(), target, to.UnixMilli())
}

// Plan finds one captured plan by id or unique prefix; nil when there is none.
func (s *Store) Plan(id string) (*telemetry.PlanRecord, error) {
	recs, err := decodeAll[telemetry.PlanRecord](s, `SELECT record FROM plans WHERE substr(plan_id, 1, length(?1)) = ?1 LIMIT 2`, id)
	switch {
	case err != nil || len(recs) == 0 || id == "":
		return nil, err
	case len(recs) > 1:
		return nil, fmt.Errorf("%q matches more than one plan; use more characters", id)
	}
	return &recs[0], nil
}
