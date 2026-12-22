package history

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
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
	if baseline, err = s.window(target, Range{from, split}); err != nil {
		return nil, nil, "", err
	}
	if current, err = s.window(target, Range{split, to}); err != nil {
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
	buckets := Range{rg.From.Truncate(res), ceil(rg.To, res)}
	var err error
	if w.Coverage, w.Gaps, err = s.coverage(target, buckets, res); err != nil {
		return nil, err
	}
	w.Coverage.WallSeconds = rg.seconds()
	w.Coverage.CoveredSeconds = min(w.Coverage.CoveredSeconds, w.Coverage.WallSeconds)
	if w.Coverage.WallSeconds > 0 {
		w.Coverage.Ratio = w.Coverage.CoveredSeconds / w.Coverage.WallSeconds
	}
	for i, g := range w.Gaps {
		if g.From.Before(rg.From) {
			w.Gaps[i].From = rg.From
		}
		if g.To.After(rg.To) {
			w.Gaps[i].To = rg.To
		}
	}
	if err := s.db.QueryRow(`SELECT coalesce(sum(interval_s), 0) FROM metrics WHERE target = ? AND name = 'pg_statement_calls' AND ts >= ? AND ts < ?`,
		target, buckets.From.Unix(), buckets.To.Unix()).Scan(&w.StatementSeconds); err != nil {
		return nil, err
	}
	w.StatementSeconds = min(w.StatementSeconds, rg.seconds())

	stats, err := s.queryStats(target, buckets)
	if err != nil {
		return nil, err
	}
	texts, err := s.queryTexts(target)
	if err != nil {
		return nil, err
	}
	for _, q := range stats {
		w.Queries = append(w.Queries, telemetry.QueryDelta{QueryID: q.QueryID, TopLevel: true, Text: texts[q.QueryID],
			Calls: q.Calls, TotalMS: q.TotalMS, Rows: q.Rows, SharedHit: q.SharedHit, SharedRead: q.SharedRead,
			TempBlocks: q.TempBlocks, WALBytes: q.WALBytes, Partial: q.Partial})
	}
	rows, err := s.db.Query(`SELECT wait_class, wait_event, query_id, sum(seconds), sum(samples) FROM load
		WHERE target = ? AND ts >= ? AND ts < ? GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, target, buckets.From.Unix(), buckets.To.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l telemetry.LoadSample
		if err := rows.Scan(&l.WaitClass, &l.WaitEvent, &l.QueryID, &l.Seconds, &l.Samples); err != nil {
			return nil, err
		}
		w.Load = append(w.Load, l)
	}
	return w, rows.Err()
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
