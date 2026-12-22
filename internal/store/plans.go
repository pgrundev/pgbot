package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/workbook"
)

// Limits on stored documents. The oldest imports go first.
const (
	maxStoredPlans     = 500
	maxStoredWorkbooks = 200
)

// PlanItem is one row of `pgbot plan list`.
type PlanItem struct {
	PlanID        string    `json:"plan_id"`
	Fingerprint   string    `json:"fingerprint,omitempty"`
	ObservedAt    time.Time `json:"observed_at"`
	Source        string    `json:"source"`
	Mode          string    `json:"mode"`
	QueryID       string    `json:"query_id,omitempty"`
	StructureHash string    `json:"structure_hash"`
	Query         string    `json:"query,omitempty"`
}

// SavePlan stores a sanitized document. Importing the same capture again keeps
// the first row; fresh reports whether it was new.
func (s *Store) SavePlan(fingerprint string, d *plan.Document, now time.Time) (fresh bool, err error) {
	doc, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	res, err := s.db.Exec(`INSERT INTO plans
		(plan_id, fingerprint, observed_at, imported_at, source, mode, query_id, structure_hash, doc)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (plan_id) DO NOTHING`,
		d.PlanID, fingerprint, d.ObservedAt.UTC().Unix(), now.UTC().Unix(), d.Source, d.Mode, d.QueryID, d.StructureHash, string(doc))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	_, err = s.db.Exec(`DELETE FROM plans WHERE plan_id NOT IN (
		SELECT plan_id FROM plans ORDER BY imported_at DESC, rowid DESC LIMIT ?)`, maxStoredPlans)
	return n > 0, err
}

// ListPlans returns stored plans, newest observation first.
func (s *Store) ListPlans(fingerprint, queryID string, limit int) ([]PlanItem, error) {
	docs, fps, err := s.loadPlans(`WHERE (? = '' OR fingerprint = ?) AND (? = '' OR query_id = ?)
		ORDER BY observed_at DESC, plan_id LIMIT ?`, fingerprint, fingerprint, queryID, queryID, limit)
	if err != nil {
		return nil, err
	}
	out := []PlanItem{}
	for i, d := range docs {
		out = append(out, PlanItem{PlanID: d.PlanID, Fingerprint: fps[i], ObservedAt: d.ObservedAt, Source: d.Source, Mode: d.Mode,
			QueryID: d.QueryID, StructureHash: d.StructureHash, Query: d.Query})
	}
	return out, nil
}

// PlansFor returns the stored plans that may explain a target's queries: its
// own, and those imported without a target.
func (s *Store) PlansFor(fingerprint string) ([]*plan.Document, error) {
	docs, _, err := s.loadPlans(`WHERE fingerprint IN ('', ?) ORDER BY observed_at DESC, plan_id LIMIT 200`, fingerprint)
	return docs, err
}

// GetPlan loads one plan by id or unique prefix.
func (s *Store) GetPlan(id string) (*plan.Document, error) {
	docs, _, err := s.loadPlans(`WHERE substr(plan_id, 1, length(?)) = ? LIMIT 2`, id, id)
	switch {
	case err != nil:
		return nil, err
	case len(docs) == 0 || id == "":
		return nil, fmt.Errorf("plan %q: %w (pgbot plan list shows what is stored)", id, ErrNotFound)
	case len(docs) > 1:
		return nil, fmt.Errorf("%q matches more than one plan; use more characters", id)
	}
	return docs[0], nil
}

func (s *Store) loadPlans(where string, args ...any) (docs []*plan.Document, fingerprints []string, err error) {
	rows, err := s.db.Query(`SELECT fingerprint, doc FROM plans `+where, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var fp, raw string
		if err := rows.Scan(&fp, &raw); err != nil {
			return nil, nil, err
		}
		d, err := plan.DecodeDocument([]byte(raw))
		if err != nil {
			return nil, nil, fmt.Errorf("stored plan: %w", err)
		}
		docs, fingerprints = append(docs, d), append(fingerprints, fp)
	}
	return docs, fingerprints, rows.Err()
}

// SaveWorkbook registers a copy of a workbook, replacing an older one.
func (s *Store) SaveWorkbook(w *workbook.Workbook, now time.Time) error {
	doc, err := w.Encode()
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO workbooks (workbook_id, title, updated_at, doc) VALUES (?, ?, ?, ?)
		ON CONFLICT (workbook_id) DO UPDATE SET title = excluded.title, updated_at = excluded.updated_at, doc = excluded.doc`,
		w.ID, w.Title, now.UTC().Unix(), string(doc)); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM workbooks WHERE workbook_id NOT IN (
		SELECT workbook_id FROM workbooks ORDER BY updated_at DESC, rowid DESC LIMIT ?)`, maxStoredWorkbooks)
	return err
}

// WorkbookItem is one row of `pgbot workbook list`.
type WorkbookItem struct {
	ID        string    `json:"workbook_id"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) ListWorkbooks() ([]WorkbookItem, error) {
	rows, err := s.db.Query(`SELECT workbook_id, title, updated_at FROM workbooks ORDER BY updated_at DESC, workbook_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkbookItem{}
	for rows.Next() {
		var it WorkbookItem
		var at int64
		if err := rows.Scan(&it.ID, &it.Title, &at); err != nil {
			return nil, err
		}
		it.UpdatedAt = time.Unix(at, 0).UTC()
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) GetWorkbook(id string) (*workbook.Workbook, error) {
	var raw string
	err := s.db.QueryRow(`SELECT doc FROM workbooks WHERE workbook_id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("workbook %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	return workbook.Read([]byte(raw))
}
