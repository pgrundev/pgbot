package store

import (
	"database/sql"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

// Changes returns what stored runs saw change in a period: schema, settings,
// restarts, resets and the server's version, without the definitions. first and last
// are the runs between which a change would have been seen; nil when there are not two.
func (s *Store) Changes(fingerprint string, from, to time.Time) (events []model.Event, first, last *time.Time, err error) {
	// Beginning with the last run before the period: the next one is compared with it.
	rows, err := s.db.Query(`SELECT collected_at, coalesce(json_extract(context_json, '$.server.version_num'), 0) FROM snapshots
		WHERE fingerprint = ?1 AND collected_at <= ?3 AND collected_at >= coalesce((SELECT max(collected_at) FROM snapshots WHERE fingerprint = ?1 AND collected_at <= ?2), 0)
		ORDER BY collected_at`, fingerprint, from.Unix(), to.Unix())
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	version, n := int64(0), 0
	for rows.Next() {
		var at, v int64
		if err := rows.Scan(&at, &v); err != nil {
			return nil, nil, nil, err
		}
		t := time.Unix(at, 0).UTC()
		if version != 0 && v != 0 && v != version {
			events = append(events, model.Event{Kind: "server.version_changed", OccurredAfter: last, OccurredBefore: &t})
		}
		if v != 0 {
			version = v
		}
		if n++; n == 1 {
			first = &t
		}
		last = &t
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	if n < 2 {
		return nil, nil, nil, nil
	}
	found, err := s.db.Query(`SELECT DISTINCT kind, object, occurred_after, occurred_before FROM events
		WHERE target_id = ? AND occurred_before >= ? AND occurred_after <= ? ORDER BY occurred_before, kind, object LIMIT 1000`, fingerprint, from.Unix(), to.Unix())
	if err != nil {
		return nil, nil, nil, err
	}
	defer found.Close()
	for found.Next() {
		var e model.Event
		var object sql.NullString
		var after, before int64
		if err := found.Scan(&e.Kind, &object, &after, &before); err != nil {
			return nil, nil, nil, err
		}
		e.Object, e.OccurredAfter, e.OccurredBefore = object.String, fromUnix(&after), fromUnix(&before)
		events = append(events, e)
	}
	return events, first, last, found.Err()
}
