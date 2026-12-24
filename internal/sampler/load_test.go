package sampler

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func sec(n float64) time.Time { return t0.Add(time.Duration(n * float64(time.Second))) }

func active(n int) []Proc {
	out := make([]Proc, n)
	for i := range out {
		out[i] = Proc{Class: "none", QueryID: "1"}
	}
	return out
}

func total(l *Load, at float64) (seconds, covered float64) {
	s, c := l.Cut(sec(at))
	for _, x := range s {
		seconds += x.Seconds
	}
	return seconds, c
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// The example the product is specified by: a gap must not look like idle time.
func TestLoadSpecExample(t *testing.T) {
	observedIdle := NewLoad(10 * time.Second)
	for i, n := range []int{3, 3, 0, 0, 0, 0} {
		observedIdle.Observe(sec(float64(i*10)), active(n))
	}
	s, c := total(observedIdle, 60)
	near(t, "seconds", s, 60)
	near(t, "covered", c, 60)
	near(t, "AAS", s/c, 1)

	missing := NewLoad(10 * time.Second)
	missing.Observe(sec(0), active(3))
	missing.Observe(sec(10), active(3))
	s, c = total(missing, 60)
	near(t, "seconds", s, 60)
	near(t, "AAS", s/c, 3)
	near(t, "coverage", c/60, 1.0/3)
}

func TestLoadNeverBridges(t *testing.T) {
	for _, c := range []struct {
		name          string
		run           func(*Load)
		cut, sec, cov float64
	}{
		{"outage", func(l *Load) { l.Observe(sec(0), active(1)); l.Observe(sec(600), active(1)) }, 610, 20, 20},
		{"jitter is not a gap", func(l *Load) { l.Observe(sec(0), active(1)); l.Observe(sec(12), active(1)) }, 22, 22, 22},
		{"failed poll", func(l *Load) { l.Observe(sec(0), active(1)); l.Break(sec(4)); l.Observe(sec(10), nil) }, 20, 4, 14},
		{"clock steps back", func(l *Load) { l.Observe(sec(100), active(1)); l.Observe(sec(50), active(1)) }, 60, 20, 20},
		{"mode change", func(l *Load) {
			l.Observe(sec(0), active(2))
			l.SetNominal(sec(5), time.Second)
			l.Observe(sec(20), active(2))
		}, 30, 12, 6},
	} {
		l := NewLoad(10 * time.Second)
		c.run(l)
		s, cov := total(l, c.cut)
		near(t, c.name+" seconds", s, c.sec)
		near(t, c.name+" covered", cov, c.cov)
	}
}

// Splitting a range must neither lose nor invent time.
func TestLoadCutClips(t *testing.T) {
	l := NewLoad(10 * time.Second)
	var s, c float64
	for i := 0; i < 12; i++ {
		l.Observe(sec(float64(i*10)+3), active(2))
		if i == 5 {
			s, c = total(l, 60)
			near(t, "first part", s, 114)
			near(t, "first coverage", c, 57)
		}
	}
	s2, c2 := total(l, 120)
	near(t, "second part", s2, 120)
	near(t, "second coverage", c2, 60)
}

func TestWaitClass(t *testing.T) {
	for _, c := range [][4]string{
		{"", "", "none", ""}, {"IO", "DataFileRead", "IO", "DataFileRead"}, {"IO", "WALSync", "WAL", "IO:WALSync"},
		{"IO", "WalSync", "WAL", "IO:WalSync"}, {"LWLock", "WALWrite", "WAL", "LWLock:WALWrite"},
		{"Timeout", "PgSleep", "Other", "Timeout:PgSleep"}, {"BufferPin", "BufferPin", "Other", "BufferPin:BufferPin"},
		{"Lock", "transactionid", "Lock", "transactionid"},
		{"IPC", "BufferIO", "IO", "IPC:BufferIO"}, {"IPC", "BufferIo", "IO", "IPC:BufferIo"},
		{"LWLock", "BufferIO", "IO", "LWLock:BufferIO"}, {"LWLock", "buffer_io", "IO", "LWLock:buffer_io"},
		{"LWLock", "BufferMapping", "LWLock", "BufferMapping"}, {"IPC", "ParallelFinish", "IPC", "ParallelFinish"},
		{"Buffer", "BufferExclusive", "LWLock", "Buffer:BufferExclusive"}, {"Buffer", "BufferCleanup", "Other", "Buffer:BufferCleanup"},
	} {
		if cl, ev := WaitClass(c[0], c[1]); cl != c[2] || ev != c[3] {
			t.Errorf("%s:%s → %s %s", c[0], c[1], cl, ev)
		}
	}
}
