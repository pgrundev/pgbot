package history

import (
	"fmt"
	"os"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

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
// just before it, or in Unavailable the reason why there are no two periods to
// compare. A length of zero is the default.
func (s *Store) Windows(target string, now time.Time, length time.Duration) (*analysis.WindowPair, error) {
	var first, last int64
	err := s.db.QueryRow(`SELECT max(t.first_at, coalesce(min(c.ts), 0) * 1000), t.last_at FROM targets t LEFT JOIN coverage c ON c.target = t.target
		WHERE t.target = ? GROUP BY t.target`, target).Scan(&first, &last)
	if err != nil {
		if _, terr := s.Target(target); terr != nil {
			return nil, terr // ErrNoHistory
		}
		return nil, err
	}
	started, end := time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
	q := analysis.WindowRequest{Now: now, Kept: timeline.Kept{StartedAt: &started, LastEnd: &end}, LengthSeconds: int64(length.Seconds())}
	if q.Kept.MinutesFrom, err = s.minutesFrom(target, now); err != nil {
		return nil, err
	}
	r, err := analysis.KeptWindows(q)
	if err != nil || r.Windows != nil {
		return windowsOf(r), err
	}
	if q.Baseline, err = s.windowRows(target, r.Baseline); err != nil {
		return nil, err
	}
	if q.Current, err = s.windowRows(target, r.Current); err != nil {
		return nil, err
	}
	r, err = analysis.KeptWindows(q)
	return windowsOf(r), err
}

func windowsOf(r *analysis.WindowReport) *analysis.WindowPair {
	if r == nil {
		return nil
	}
	return r.Windows
}

func (s *Store) windowRows(target string, w *analysis.WindowRange) (*analysis.WindowRows, error) {
	out, from, to := &analysis.WindowRows{StatementSeconds: new(float64)}, w.Read.From.Unix(), w.Read.To.Unix()
	var err error
	if out.Observed.Rows, err = s.coverage(target, w.Read, w.Resolution); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT coalesce(sum(interval_s), 0) FROM metrics WHERE target = ? AND name = 'pg_statement_calls' AND ts >= ? AND ts < ?`,
		target, from, to).Scan(out.StatementSeconds); err != nil {
		return nil, err
	}
	if out.Counters, err = s.counters(target, w.Read); err != nil {
		return nil, err
	}
	if out.Texts, err = s.queryTexts(target); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT wait_class, wait_event, query_id, sum(seconds), sum(samples) FROM load
		WHERE target = ? AND ts >= ? AND ts < ? GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, target, from, to)
	out.Load, err = scan(rows, err, func(l *timeline.LoadRow) []any {
		return []any{&l.Class, &l.Event, &l.QueryID, &l.Seconds, &l.Samples}
	})
	return out, err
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

// Waits returns what every statement waited for in [from, to), and who blocked
// whom. ErrNoHistory means the target was never collected.
func (s *Store) Waits(target string, from, to time.Time) (*analysis.WaitHistory, error) {
	if _, err := s.Target(target); err != nil {
		return nil, err
	}
	out := &analysis.WaitHistory{From: from.UTC(), To: to.UTC()}
	rows, err := s.db.Query(`SELECT wait_class, wait_event, query_id, sum(seconds), sum(samples) FROM load
		WHERE target = ? AND ts >= ? AND ts < ? AND query_id <> '' GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, target, from.Unix(), to.Unix())
	if out.Load, err = scan(rows, err, func(l *telemetry.LoadSample) []any {
		return []any{&l.WaitClass, &l.WaitEvent, &l.QueryID, &l.Seconds, &l.Samples}
	}); err != nil || len(out.Load) == 0 {
		return out, err
	}
	r := &Report{Range: Range{From: from, To: to}}
	if err := s.blocking(Options{Target: target}, r); err != nil {
		return nil, err
	}
	out.Blocking = r.Blocking
	return out, nil
}
