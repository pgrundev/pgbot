package sampler

import (
	"testing"
	"time"
)

func snap(at float64, entries map[int64]StmtCounters) StmtSnapshot {
	s := StmtSnapshot{At: sec(at), Started: t0, Entries: map[StmtKey]StmtCounters{}}
	for id, c := range entries {
		s.Entries[StmtKey{DBID: 1, UserID: 10, TopLevel: true, QueryID: id}] = c
	}
	return s
}

func TestStatementsAdvance(t *testing.T) {
	base := map[int64]StmtCounters{1: {Calls: 100, TotalMS: 1000, Rows: 5}}
	reset1, inside := sec(1), sec(70)
	for _, c := range []struct {
		name    string
		prev    StmtSnapshot
		cur     StmtSnapshot
		ok      bool
		calls   int64
		ms      float64
		partial bool
	}{
		{"movement", snap(60, base), snap(120, map[int64]StmtCounters{1: {Calls: 110, TotalMS: 1500, Rows: 9}}), true, 10, 500, false},
		{"no movement", snap(60, base), snap(120, base), true, 0, 0, false},
		{"first sight of an entry", snap(60, nil), snap(120, base), true, 0, 0, false},
		{"entry reset", snap(60, base), snap(120, map[int64]StmtCounters{1: {Calls: 3, TotalMS: 30}}), true, 3, 30, true},
		{"created inside (17+)", snap(60, nil), snap(120, map[int64]StmtCounters{1: {Calls: 4, TotalMS: 40, Since: &inside}}), true, 4, 40, true},
		{"reset, then grew past the old value (17+)", snap(60, base), snap(120, map[int64]StmtCounters{1: {Calls: 200, TotalMS: 2000, Since: &inside}}), true, 200, 2000, true},
		{"long gap", snap(60, base), snap(6000, map[int64]StmtCounters{1: {Calls: 110}}), false, 0, 0, false},
		{"restart", snap(60, base), func() StmtSnapshot {
			s := snap(120, map[int64]StmtCounters{1: {Calls: 110, TotalMS: 1500}})
			s.Started = sec(90)
			return s
		}(), false, 0, 0, false},
		{"full reset", snap(60, base), func() StmtSnapshot {
			s := snap(120, map[int64]StmtCounters{1: {Calls: 110, TotalMS: 1500}})
			s.Reset = &reset1
			return s
		}(), false, 0, 0, false},
	} {
		var s Statements
		if _, _, ok := s.Advance(c.prev, 3*time.Minute); ok {
			t.Fatalf("%s: the first snapshot is not comparable to anything", c.name)
		}
		d, _, ok := s.Advance(c.cur, 3*time.Minute)
		var calls int64
		var ms float64
		partial := false
		for _, x := range d {
			calls, ms, partial = calls+x.Calls, ms+x.TotalMS, partial || x.Partial
		}
		if ok != c.ok || calls != c.calls || ms != c.ms || partial != c.partial {
			t.Errorf("%s: ok=%v calls=%d ms=%v partial=%v", c.name, ok, calls, ms, partial)
		}
	}
}

// Two roles running one statement are two entries, and so are its top-level and
// nested executions.
func TestStatementsKeepsIdentitiesApart(t *testing.T) {
	entries := func(calls int64) map[StmtKey]StmtCounters {
		m := map[StmtKey]StmtCounters{}
		for _, k := range []StmtKey{{1, 10, true, 7}, {1, 11, true, 7}, {1, 10, false, 7}} {
			m[k] = StmtCounters{Calls: calls * int64(k.UserID), TotalMS: 1}
		}
		return m
	}
	var s Statements
	s.Advance(StmtSnapshot{At: sec(0), Started: t0, Entries: entries(1)}, time.Hour)
	d, _, _ := s.Advance(StmtSnapshot{At: sec(60), Started: t0, Entries: entries(2)}, time.Hour)
	if len(d) != 3 {
		t.Fatalf("%d deltas, want 3", len(d))
	}
}
