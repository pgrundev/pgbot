package sampler

import "time"

// StmtKey identifies one pg_stat_statements entry.
type StmtKey struct {
	DBID, UserID uint32
	TopLevel     bool
	QueryID      int64
}

// StmtCounters are the cumulative counters of one entry.
type StmtCounters struct {
	Calls, Rows, Hit, Read, Temp int64
	TotalMS, WAL                 float64
	Since                        *time.Time // stats_since, PostgreSQL 17+
}

// StmtSnapshot is one read of pg_stat_statements for one database.
type StmtSnapshot struct {
	At      time.Time
	Started time.Time  // postmaster start
	Reset   *time.Time // pg_stat_statements_info.stats_reset, PostgreSQL 14+
	Entries map[StmtKey]StmtCounters
}

// StmtDelta is the movement of one entry between two snapshots.
type StmtDelta struct {
	Key StmtKey
	StmtCounters
	Partial bool // a floor: the entry was reset or created inside the interval
}

// Statements derives deltas from successive snapshots.
type Statements struct{ prev *StmtSnapshot }

// Forget drops the previous snapshot: the next one only sets a new base.
func (s *Statements) Forget() { s.prev = nil }

// Advance returns the movement since the previous snapshot. It returns ok=false,
// and nothing else, when the two are not comparable: the first snapshot, a server
// restart, a full reset, or a gap longer than maxGap.
//
// An entry not seen before is not a delta: its counters may describe days of
// earlier work (it was evicted, or this role just gained access). The exception
// is PostgreSQL 17+, whose stats_since proves that the entry began after the
// previous snapshot; such a row is returned as Partial.
func (s *Statements) Advance(cur StmtSnapshot, maxGap time.Duration) (deltas []StmtDelta, interval time.Duration, ok bool) {
	prev := s.prev
	s.prev = &cur
	if prev == nil || !prev.Started.Equal(cur.Started) || !sameTime(prev.Reset, cur.Reset) {
		return nil, 0, false
	}
	interval = cur.At.Sub(prev.At)
	if interval <= 0 || interval > maxGap {
		return nil, 0, false
	}
	for k, c := range cur.Entries {
		p, seen := prev.Entries[k]
		// Entry creation times and snapshots come from the same server clock.
		bornInside := c.Since != nil && c.Since.After(prev.At)
		d := StmtDelta{Key: k, StmtCounters: c}
		switch {
		case !seen && !bornInside:
			continue
		case !seen, bornInside, c.Calls < p.Calls, c.TotalMS < p.TotalMS-1e-6:
			// Counting restarted from zero inside the interval, so the current
			// value is what happened since then.
			d.Partial = true
		default:
			d.Calls -= p.Calls
			d.Rows = max(0, c.Rows-p.Rows)
			d.Hit = max(0, c.Hit-p.Hit)
			d.Read = max(0, c.Read-p.Read)
			d.Temp = max(0, c.Temp-p.Temp)
			d.TotalMS = max(0, c.TotalMS-p.TotalMS)
			d.WAL = max(0, c.WAL-p.WAL)
		}
		if d.Calls > 0 {
			deltas = append(deltas, d)
		}
	}
	return deltas, interval, true
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
