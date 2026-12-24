package history

import (
	"database/sql"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Memory returns the most sessions seen active and the latest measured memory of the
// host in the last week. Either is nil when nothing measured it.
func (s *Store) Memory(target string, now time.Time) (*model.ActivePeak, *model.HostMemory, error) {
	from := now.Add(-7 * 24 * time.Hour)
	var active sql.NullFloat64
	if err := s.db.QueryRow(`SELECT max(max) FROM metrics WHERE target = ? AND name = 'pg_sessions' AND dim = 'active' AND ts >= ? AND ts <= ?`,
		target, from.Unix(), now.Unix()).Scan(&active); err != nil {
		return nil, nil, err
	}
	var peak *model.ActivePeak
	if active.Valid {
		peak = &model.ActivePeak{Sessions: int(active.Float64), Source: model.PeakFromHistory}
		if err := s.db.QueryRow(`SELECT coalesce(sum(covered), 0) FROM coverage WHERE target = ? AND ts >= ? AND ts <= ?`,
			target, from.Unix(), now.Unix()).Scan(&peak.ObservedSeconds); err != nil {
			return nil, nil, err
		}
	}
	hosts, err := decodeAll[telemetry.HostSample](s, `SELECT sample FROM hosts WHERE target = ? AND at >= ? AND at <= ? ORDER BY at DESC LIMIT 1`,
		target, from.UnixMilli(), now.UnixMilli())
	if err != nil || len(hosts) == 0 || hosts[0].MemTotalBytes == nil {
		return peak, nil, err
	}
	return peak, &model.HostMemory{TotalBytes: int64(*hosts[0].MemTotalBytes), Scope: hosts[0].Scope, MeasuredAt: hosts[0].At}, nil
}
