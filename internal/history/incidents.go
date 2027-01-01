package history

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Incident is one episode of a problem that lasted.
type Incident struct {
	Kind           string          `json:"kind"`
	Key            string          `json:"key,omitempty"` // a root blocker or a query
	Episode        int             `json:"episode"`       // above 1: it came back within a day
	Severity       string          `json:"severity"`      // the highest of the episode
	Title          string          `json:"title"`
	Unit           string          `json:"unit"`
	OpenedAt       time.Time       `json:"opened_at"`
	SeenAt         time.Time       `json:"last_seen_at"`          // it is not known to have lasted longer
	ResolvedAt     *time.Time      `json:"resolved_at,omitempty"` // nil: not known to have ended
	ResolvedReason string          `json:"resolved_reason,omitempty"`
	Observed       float64         `json:"observed"` // last value
	Peak           float64         `json:"peak"`
	Expected       float64         `json:"expected"`
	ObservedText   string          `json:"observed_text"`
	ExpectedText   string          `json:"expected_text,omitempty"`
	Quality        string          `json:"quality"`
	NextStep       string          `json:"next_step"`
	Evidence       json.RawMessage `json:"evidence,omitempty"` // of the worst moment
	// Role is cause, symptom or independent; Links say what explains it, or what it
	// explains. They are conclusions. Incidents with one Message are one problem.
	Role    string          `json:"role,omitempty"`
	Links   json.RawMessage `json:"links,omitempty"`
	Message string          `json:"message,omitempty"`
}

// IncidentStep is one evaluation: Follow fills in State and Baselines, and the
// caller replaces them and lists the incidents that changed. This package only
// stores the documents, it does not read them.
type IncidentStep struct {
	State     json.RawMessage // nil before the first evaluation
	Baselines map[string]string
	Changed   []Incident
}

// Follow runs one evaluation for a target and stores its outcome, all or nothing.
func (s *Store) Follow(target string, evaluate func(*IncidentStep) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after Commit
	step := IncidentStep{Baselines: map[string]string{}}
	var state string
	switch err := tx.QueryRow(`SELECT doc FROM incident_state WHERE target = ?`, target).Scan(&state); {
	case err == nil:
		step.State = json.RawMessage(state)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	before := map[string]string{}
	rows, err := tx.Query(`SELECT key, doc FROM incident_baselines WHERE target = ?`, target)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, doc string
		if err := rows.Scan(&key, &doc); err != nil {
			return err
		}
		before[key], step.Baselines[key] = doc, doc
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := evaluate(&step); err != nil {
		return err
	}
	w := &writer{tx: tx}
	w.exec(`INSERT INTO incident_state VALUES (?, ?) ON CONFLICT(target) DO UPDATE SET doc = excluded.doc`, target, string(step.State))
	for key, doc := range step.Baselines {
		if before[key] != doc {
			w.exec(`INSERT INTO incident_baselines VALUES (?, ?, ?) ON CONFLICT(target, key) DO UPDATE SET doc = excluded.doc`, target, key, doc)
		}
	}
	for key := range before {
		if _, kept := step.Baselines[key]; !kept {
			w.exec(`DELETE FROM incident_baselines WHERE target = ? AND key = ?`, target, key)
		}
	}
	for _, in := range step.Changed {
		var ended, evidence any
		if in.ResolvedAt != nil {
			ended = in.ResolvedAt.UnixMilli()
		}
		if len(in.Evidence) > 0 {
			evidence = string(in.Evidence)
		}
		in.Evidence = nil
		doc, err := json.Marshal(in)
		if err != nil {
			return err
		}
		w.exec(`INSERT INTO incidents VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(target, kind, key, opened_at) DO UPDATE SET seen_at = excluded.seen_at,
			resolved_at = excluded.resolved_at, doc = excluded.doc, evidence = coalesce(excluded.evidence, evidence)`,
			target, in.Kind, in.Key, in.OpenedAt.UnixMilli(), in.SeenAt.UnixMilli(), ended, string(doc), evidence)
	}
	if w.err != nil {
		return w.err
	}
	return tx.Commit()
}

// incidents lists those that were open at some time in the range, newest first.
func (s *Store) incidents(o Options, r *Report) error {
	rows, err := s.db.Query(`SELECT doc, coalesce(evidence, '') FROM incidents WHERE target = ? AND opened_at < ? AND (resolved_at IS NULL OR resolved_at >= ?)
		ORDER BY opened_at DESC, kind, key LIMIT ?`, o.Target, o.To.UnixMilli(), o.From.UnixMilli(), o.Limit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var doc, evidence string
		if err := rows.Scan(&doc, &evidence); err != nil {
			return err
		}
		if len(r.Incidents) == o.Limit {
			r.Notes = append(r.Notes, fmt.Sprintf("only the newest %d incidents are listed", o.Limit))
			break
		}
		var in Incident
		if err := json.Unmarshal([]byte(doc), &in); err != nil {
			return err
		}
		in.Evidence = json.RawMessage(evidence)
		r.Incidents = append(r.Incidents, in)
	}
	return rows.Err()
}
