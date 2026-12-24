package history

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// Fix is what was done about a problem, and how it was judged.
type Fix struct {
	outcome.Fix
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Verdict is that of the newest check, Check its name.
	Verdict string     `json:"verdict,omitempty"`
	Check   string     `json:"check,omitempty"`
	Checks  []FixCheck `json:"checks,omitempty"`
}

// FixCheck is one judgement, kept as it was given.
type FixCheck struct {
	Name   string          `json:"check"`
	At     time.Time       `json:"at"`
	Report *outcome.Report `json:"report"`
}

// ErrNoFix means that no fix has this id.
var ErrNoFix = errors.New("no such fix; `pgbot fix list` shows them")

// Fixes lists the fixes of a database, newest first, with their checks.
func (s *Store) Fixes(target string) ([]Fix, error) {
	fixes, err := decodeAll[Fix](s, `SELECT doc FROM fixes WHERE target = ? ORDER BY created_at DESC, id`, target)
	if err != nil || len(fixes) == 0 {
		return fixes, err
	}
	type row struct {
		fix, name, report string
		at                int64
	}
	rows, err := s.db.Query(`SELECT fix_id, name, at, report FROM fix_checks WHERE target = ? ORDER BY at, name`, target)
	checks, err := scan(rows, err, func(r *row) []any { return []any{&r.fix, &r.name, &r.at, &r.report} })
	if err != nil {
		return nil, err
	}
	for _, c := range checks {
		x := FixCheck{Name: c.name, At: time.UnixMilli(c.at).UTC()}
		if err := json.Unmarshal([]byte(c.report), &x.Report); err != nil {
			return nil, err
		}
		for i := range fixes {
			if fixes[i].ID == c.fix {
				fixes[i].Checks = append(fixes[i].Checks, x)
			}
		}
	}
	return fixes, nil
}

// Fix finds one fix by its id.
func (s *Store) Fix(target, id string) (*Fix, error) {
	fixes, err := s.Fixes(target)
	if err != nil {
		return nil, err
	}
	for i := range fixes {
		if fixes[i].ID == id {
			return &fixes[i], nil
		}
	}
	return nil, ErrNoFix
}

// AddFix keeps a new fix.
func (s *Store) AddFix(target string, f outcome.Fix) error {
	if err := f.Validate(); err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	doc, err := json.Marshal(Fix{Fix: f, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO fixes VALUES (?, ?, ?, ?)`, target, f.ID, now.UnixMilli(), string(doc))
	return err
}

// ChangeFix edits a fix, all or nothing: the collector and a person can do it at the
// same time. A fix that was applied at another moment is judged anew.
func (s *Store) ChangeFix(target, id string, change func(*Fix) error) (*Fix, error) {
	return s.changeFix(target, id, func(_ *writer, f *Fix) error { return change(f) })
}

func (s *Store) changeFix(target, id string, change func(*writer, *Fix) error) (*Fix, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after Commit
	w := &writer{tx: tx}
	// Written first, so that nobody else can write between the read and the change.
	if w.exec(`UPDATE fixes SET doc = doc WHERE target = ? AND id = ?`, target, id) == 0 {
		if w.err != nil {
			return nil, w.err
		}
		return nil, ErrNoFix
	}
	var raw string
	var f Fix
	if err := tx.QueryRow(`SELECT doc FROM fixes WHERE target = ? AND id = ?`, target, id).Scan(&raw); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return nil, err
	}
	same := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	at, began, state := f.AppliedAt, f.BeganAt, f.State
	if err := change(w, &f); err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	switch moved := !same(at, f.AppliedAt) || !same(began, f.BeganAt); {
	case moved:
		f.Verdict, f.Check = "", ""
		w.exec(`DELETE FROM fix_checks WHERE target = ? AND fix_id = ?`, target, id)
	case at != nil && f.State == outcome.StateApplied:
		f.State = state // marked again: what was judged stands
	}
	f.UpdatedAt = s.now().UTC().Truncate(time.Millisecond)
	doc, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	w.exec(`UPDATE fixes SET doc = ? WHERE target = ? AND id = ?`, string(doc), target, id)
	if w.err != nil {
		return nil, w.err
	}
	return &f, tx.Commit()
}

// SaveCheck keeps a judgement and the state that follows from it. It keeps nothing,
// and says so, when the fix was changed while it was judged.
func (s *Store) SaveCheck(target string, judged *Fix, at time.Time, r *outcome.Report) (kept bool, err error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return false, err
	}
	stale := errors.New("changed")
	_, err = s.changeFix(target, judged.ID, func(w *writer, f *Fix) error {
		if !f.UpdatedAt.Equal(judged.UpdatedAt) {
			return stale
		}
		f.State, f.Verdict, f.Check = r.State, r.Verdict, r.Check
		w.exec(`INSERT OR REPLACE INTO fix_checks VALUES (?, ?, ?, ?, ?)`, target, f.ID, r.Check, at.UnixMilli(), string(raw))
		return nil
	})
	if errors.Is(err, stale) {
		return false, nil
	}
	return err == nil, err
}

// AddIndexReading keeps what an inspection said about the index of a fix.
func (s *Store) AddIndexReading(target, fix string, at time.Time, scans, bytes int64) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO fix_indexes VALUES (?, ?, ?, ?, ?)`, target, fix, at.UnixMilli(), scans, bytes)
	return err
}

// FindIncident returns the newest episode of a kind; key may be empty for any.
func (s *Store) FindIncident(target, kind, key string) (*outcome.IncidentRef, error) {
	var doc string
	err := s.db.QueryRow(`SELECT doc FROM incidents WHERE target = ?1 AND kind = ?2 AND (?3 = '' OR key = ?3) ORDER BY opened_at DESC LIMIT 1`, target, kind, key).Scan(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no incident %s in this history; `pgbot history incidents` lists them", kind)
	}
	if err != nil {
		return nil, err
	}
	var in Incident
	if err := json.Unmarshal([]byte(doc), &in); err != nil {
		return nil, err
	}
	return &outcome.IncidentRef{Kind: in.Kind, Key: in.Key, Episode: in.Episode}, nil
}

// Statements lists every statement whose text is kept.
func (s *Store) Statements(target string) ([]outcome.Statement, error) {
	texts, err := s.queryTexts(target)
	if err != nil {
		return nil, err
	}
	var out []outcome.Statement
	for id, text := range texts {
		out = append(out, outcome.Statement{QueryID: id, Text: text})
	}
	return out, nil
}

// JudgeFix makes one check of an applied fix from what is kept.
func (s *Store) JudgeFix(target string, f *Fix, check string, now time.Time, changes *outcome.Changes) (*outcome.Report, error) {
	q := outcome.Request{Now: now, Fix: f.Fix, Check: check, Changes: changes}
	var first, last int64
	if err := s.db.QueryRow(`SELECT first_at, last_at FROM targets WHERE target = ?`, target).Scan(&first, &last); err != nil {
		return nil, err
	}
	started, end := time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()
	q.Kept = timeline.Kept{StartedAt: &started, LastEnd: &end}
	var err error
	if q.Kept.MinutesFrom, err = s.minutesFrom(target, now); err != nil {
		return nil, err
	}
	if q.Statements, err = s.Statements(target); err != nil {
		return nil, err
	}
	others, err := s.Fixes(target)
	if err != nil {
		return nil, err
	}
	for _, o := range others {
		q.OtherFixes = append(q.OtherFixes, o.Fix)
	}
	rows, err := s.db.Query(`SELECT at, scans, bytes FROM fix_indexes WHERE target = ? AND fix_id = ? ORDER BY at`, target, f.ID)
	if q.Index, err = scan(rows, err, func(x *outcome.IndexReading) []any { return []any{(*unixMilli)(&x.At), &x.Scans, &x.Bytes} }); err != nil {
		return nil, err
	}
	r, err := outcome.Evaluate(q)
	if err != nil || !r.Due || r.Periods == nil {
		return r, err
	}
	ids := append(append([]string{}, r.Read.QueryIDs...), r.Read.WriteQueryIDs...)
	if q.Before, err = s.fixRows(target, r.Periods.Before, r.Periods.StepSeconds, ids); err != nil {
		return nil, err
	}
	if q.After, err = s.fixRows(target, r.Periods.After, r.Periods.StepSeconds, ids); err != nil {
		return nil, err
	}
	if a := r.Periods.JustAhead; a != nil {
		if q.JustAhead, err = s.fixRows(target, *a, r.Periods.StepSeconds, ids); err != nil {
			return nil, err
		}
	}
	return outcome.Evaluate(q)
}

// unixMilli scans unix milliseconds.
type unixMilli time.Time

func (t *unixMilli) Scan(v any) error {
	n, ok := v.(int64)
	if !ok {
		return fmt.Errorf("a time is stored as %T", v)
	}
	*t = unixMilli(time.UnixMilli(n).UTC())
	return nil
}

// fixRows reads one period in steps counted from its start.
func (s *Store) fixRows(target string, rg Range, step int64, ids []string) (*outcome.Rows, error) {
	out, from, to := &outcome.Rows{}, rg.From.Unix(), rg.To.Unix()
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	at := map[int64]int{}
	type seen struct {
		step, dropped int64
		reason        string
		seconds       float64
	}
	rows, err := s.db.Query(`SELECT (c.ts - ?2) / ?4 AS step, sum(c.dropped), max(c.reason), coalesce((SELECT sum(m.interval_s) FROM metrics m
			WHERE m.target = ?1 AND m.name = 'pg_statement_calls' AND m.dim = '' AND m.ts >= ?2 + (c.ts - ?2) / ?4 * ?4 AND m.ts < min(?3, ?2 + ((c.ts - ?2) / ?4 + 1) * ?4)), 0)
		FROM coverage c WHERE c.target = ?1 AND c.ts >= ?2 AND c.ts < ?3 GROUP BY step ORDER BY step`, target, from, to, step)
	covered, err := scan(rows, err, func(x *seen) []any { return []any{&x.step, &x.dropped, &x.reason, &x.seconds} })
	if err != nil {
		return nil, err
	}
	for _, x := range covered {
		at[x.step] = len(out.Intervals)
		secs := x.seconds
		if secs > 0 {
			x.reason = "" // of another category than the statements
		}
		out.Intervals = append(out.Intervals, outcome.Interval{At: time.Unix(from+x.step*step, 0).UTC(), StatementSeconds: &secs, Dropped: x.dropped, Reason: x.reason, Counters: []timeline.CounterRow{}})
	}
	rows, err = s.db.Query(`SELECT (ts - ?2) / ?4, query_id, top_level, sum(calls), sum(total_ms), sum(rows), sum(hit), sum(read), sum(temp), sum(wal), max(partial)
		FROM queries WHERE target = ?1 AND ts >= ?2 AND ts < ?3 AND query_id IN (SELECT value FROM json_each(?5)) GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, target, from, to, step, string(list))
	counters, err := scan(rows, err, func(q *timeline.CounterRow) []any {
		return []any{&q.Step, &q.QueryID, &q.TopLevel, &q.Calls, &q.TotalMS, &q.Rows, &q.SharedHit, &q.SharedRead, &q.TempBlocks, &q.WALBytes, &q.Partial}
	})
	if err != nil {
		return nil, err
	}
	for _, c := range counters {
		if i, ok := at[int64(c.Step)]; ok {
			c.Step = 0
			out.Intervals[i].Counters = append(out.Intervals[i].Counters, c)
		}
	}
	return out, nil
}
