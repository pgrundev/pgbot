package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
)

// Bounds on stored advice: resolved entries expire, and one target cannot fill
// the store.
const (
	keepResolvedFor    = 90 * 24 * time.Hour
	maxAdvicePerTarget = 1000
	maxReasonBytes     = 500
)

// ErrNotFound marks a lookup by id that matched nothing.
var ErrNotFound = errors.New("not found in the local store")

// AdviceRecord is one recommendation with its history.
type AdviceRecord struct {
	Fingerprint string        `json:"fingerprint"`
	State       string        `json:"state"`
	FirstSeen   time.Time     `json:"first_seen"`
	LastSeen    time.Time     `json:"last_seen"`
	ChangedAt   time.Time     `json:"changed_at"`
	Reason      string        `json:"reason,omitempty"` // why it was dismissed
	Advice      advice.Advice `json:"advice"`
}

// adviceDigest covers what a reader acts on: severity, proof, statement.
func adviceDigest(a advice.Advice) string {
	h := sha256.Sum256([]byte(strings.Join([]string{a.Severity, a.Basis, a.SQL, a.Action}, "\x00")))
	return hex.EncodeToString(h[:8])
}

var severityRank = map[string]int{"info": 1, "warn": 2, "critical": 3}

// SyncAdvice records one evaluation and returns the state of each advice id.
// evaluated names the advisors that had the evidence to judge: only their
// earlier advice can become resolved, because silence for lack of data is not
// a fix. A dismissal holds until the same advice becomes more severe.
func (s *Store) SyncAdvice(fingerprint string, now time.Time, as []advice.Advice, evaluated map[string]bool) (map[string]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	type old struct{ advisor, state, severity, digest string }
	before := map[string]old{}
	rows, err := tx.Query(`SELECT advice_id, advisor, state, severity, digest FROM advice WHERE fingerprint = ?`, fingerprint)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var o old
		if err := rows.Scan(&id, &o.advisor, &o.state, &o.severity, &o.digest); err != nil {
			rows.Close()
			return nil, err
		}
		before[id] = o
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	states, at := map[string]string{}, now.UTC().Unix()
	for _, a := range as {
		doc, err := json.Marshal(a)
		if err != nil {
			return nil, err
		}
		digest, state := adviceDigest(a), advice.StateNew
		if o, seen := before[a.ID]; seen {
			switch {
			case o.state == advice.StateDismissed && severityRank[a.Severity] <= severityRank[o.severity]:
				state = advice.StateDismissed
				// Keep the severity it was dismissed at, so a slow climb still reopens it.
				a.Severity = o.severity
			case o.state == advice.StateDismissed, o.state == advice.StateResolved:
				state = advice.StateReopened
			case o.digest != digest:
				state = advice.StateChanged
			default:
				state = advice.StateOpen
			}
		}
		states[a.ID] = state
		if _, err := tx.Exec(`
			INSERT INTO advice (fingerprint, advice_id, advisor, state, severity, digest, doc, first_seen, last_seen, changed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (fingerprint, advice_id) DO UPDATE SET
			  changed_at = CASE WHEN digest <> excluded.digest OR state IN ('resolved') THEN excluded.changed_at ELSE changed_at END,
			  reason = CASE WHEN excluded.state = 'dismissed' THEN reason ELSE '' END,
			  advisor = excluded.advisor, state = excluded.state, severity = excluded.severity,
			  digest = excluded.digest, doc = excluded.doc, last_seen = excluded.last_seen`,
			fingerprint, a.ID, a.Advisor, state, a.Severity, digest, string(doc), at, at, at); err != nil {
			return nil, err
		}
	}
	for id, o := range before {
		if _, still := states[id]; still || !evaluated[o.advisor] || o.state == advice.StateResolved || o.state == advice.StateDismissed {
			continue
		}
		if _, err := tx.Exec(`UPDATE advice SET state = ?, changed_at = ? WHERE fingerprint = ? AND advice_id = ?`,
			advice.StateResolved, at, fingerprint, id); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`DELETE FROM advice WHERE fingerprint = ? AND state = 'resolved' AND changed_at < ?`,
		fingerprint, now.Add(-keepResolvedFor).Unix()); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM advice WHERE fingerprint = ? AND advice_id NOT IN (
		SELECT advice_id FROM advice WHERE fingerprint = ? ORDER BY last_seen DESC, advice_id LIMIT ?)`,
		fingerprint, fingerprint, maxAdvicePerTarget); err != nil {
		return nil, err
	}
	return states, tx.Commit()
}

const adviceColumns = `fingerprint, state, first_seen, last_seen, changed_at, reason, doc`

func scanAdvice(row interface{ Scan(...any) error }) (AdviceRecord, error) {
	var r AdviceRecord
	var first, last, changed int64
	var doc string
	if err := row.Scan(&r.Fingerprint, &r.State, &first, &last, &changed, &r.Reason, &doc); err != nil {
		return r, err
	}
	r.FirstSeen, r.LastSeen, r.ChangedAt = time.Unix(first, 0).UTC(), time.Unix(last, 0).UTC(), time.Unix(changed, 0).UTC()
	return r, json.Unmarshal([]byte(doc), &r.Advice)
}

// ListAdvice returns stored advice, newest first. fingerprint "" means every
// target; all includes dismissed and resolved entries.
func (s *Store) ListAdvice(fingerprint string, all bool, limit int) ([]AdviceRecord, error) {
	rows, err := s.db.Query(`SELECT `+adviceColumns+` FROM advice
		WHERE (? = '' OR fingerprint = ?) AND (? OR state NOT IN ('dismissed', 'resolved'))
		ORDER BY last_seen DESC, CASE severity WHEN 'critical' THEN 0 WHEN 'warn' THEN 1 ELSE 2 END, advice_id LIMIT ?`,
		fingerprint, fingerprint, all, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AdviceRecord{}
	for rows.Next() {
		r, err := scanAdvice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetAdvice loads one record. The id alone is enough unless two targets share
// the same issue, in which case the fingerprint is required.
func (s *Store) GetAdvice(fingerprint, id string) (*AdviceRecord, error) {
	rows, err := s.db.Query(`SELECT `+adviceColumns+` FROM advice
		WHERE advice_id = ? AND (? = '' OR fingerprint = ?) LIMIT 2`, id, fingerprint, fingerprint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AdviceRecord
	for rows.Next() {
		r, err := scanAdvice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	switch {
	case rows.Err() != nil:
		return nil, rows.Err()
	case len(out) == 0:
		return nil, fmt.Errorf("advice %s: %w (pgbot advise list shows what is stored)", id, ErrNotFound)
	case len(out) > 1:
		return nil, fmt.Errorf("advice %s exists for more than one database; pass --fingerprint", id)
	}
	return &out[0], nil
}

// SetAdviceState dismisses or reopens one stored recommendation.
func (s *Store) SetAdviceState(fingerprint, id, state, reason string, now time.Time) (*AdviceRecord, error) {
	r, err := s.GetAdvice(fingerprint, id)
	if err != nil {
		return nil, err
	}
	if len(reason) > maxReasonBytes {
		return nil, fmt.Errorf("reason is longer than %d bytes", maxReasonBytes)
	}
	_, err = s.db.Exec(`UPDATE advice SET state = ?, reason = ?, changed_at = ? WHERE fingerprint = ? AND advice_id = ?`,
		state, reason, now.UTC().Unix(), r.Fingerprint, id)
	r.State, r.Reason, r.ChangedAt = state, reason, now.UTC()
	return r, err
}

// ResolveFingerprint expands a unique prefix to a stored target.
func (s *Store) ResolveFingerprint(prefix string) (string, error) {
	if prefix == "" {
		return "", nil
	}
	var a string
	var n int
	err := s.db.QueryRow(`SELECT coalesce(min(fingerprint), ''), count(*) FROM (
		SELECT fingerprint FROM snapshots UNION SELECT fingerprint FROM advice)
		WHERE substr(fingerprint, 1, length(?)) = ?`, prefix, prefix).Scan(&a, &n)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return "", err
	case n == 0:
		return "", fmt.Errorf("target %q: %w (see pgbot baselines list)", prefix, ErrNotFound)
	case n > 1:
		return "", fmt.Errorf("%q matches %d targets; use more characters", prefix, n)
	}
	return a, nil
}

// DismissedAdvice returns the IDs set aside for a target.
func (s *Store) DismissedAdvice(fingerprint string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT advice_id FROM advice WHERE fingerprint = ? AND state = 'dismissed'`, fingerprint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
