// Package sampler is the continuous collector behind `pgbot monitor run`. It
// polls a target at modest cadences and produces telemetry.Batch documents; it
// never writes to the target and never runs anything it read from it.
package sampler

import (
	"sort"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Proc is one process seen active in one poll.
type Proc struct{ Class, Event, QueryID string }

// Load turns activity polls into sampled database time.
//
// A poll stands for the time until the next one. When the next poll is late or
// never comes, the poll stands for one nominal interval only: time nobody
// observed is a gap, and a gap is neither load nor idleness.
type Load struct {
	nominal time.Duration
	at      time.Time // the open observation
	from    time.Time // start of its part not credited yet
	floor   time.Time // last cut: nothing before it may be credited again
	open    bool
	procs   []Proc

	covered float64
	seconds map[Proc]float64
	samples map[Proc]int
}

// NewLoad returns an accumulator for polls every nominal.
func NewLoad(nominal time.Duration) *Load {
	l := &Load{nominal: nominal}
	l.reset()
	return l
}

func (l *Load) reset() {
	l.covered, l.seconds, l.samples = 0, map[Proc]float64{}, map[Proc]int{}
}

// Observe records a successful poll at the source's clock.
func (l *Load) Observe(at time.Time, procs []Proc) {
	if l.open {
		if gap := at.Sub(l.at); gap > 0 && gap <= l.nominal*3/2 {
			l.credit(at)
		} else {
			l.Break(at)
		}
	}
	l.at, l.from, l.open, l.procs = at, at, true, procs
	if l.from.Before(l.floor) && l.floor.Sub(at) < l.nominal {
		l.from = l.floor // a poll that was in flight during the cut
	}
	for _, p := range procs {
		l.samples[p]++
	}
}

// Break ends the open observation without bridging to the next: a failed poll,
// a restart, a statistics reset, a clock step or a change of sampling interval.
func (l *Load) Break(at time.Time) {
	if !l.open {
		return
	}
	end := l.at.Add(l.nominal)
	if at.After(l.at) && at.Before(end) {
		end = at
	}
	l.credit(end)
	l.open, l.procs = false, nil
}

// SetNominal changes the sampling interval, which starts a new series.
func (l *Load) SetNominal(at time.Time, d time.Duration) {
	if d != l.nominal {
		l.Break(at)
		l.nominal = d
	}
}

func (l *Load) credit(end time.Time) {
	d := end.Sub(l.from).Seconds()
	if d <= 0 {
		return
	}
	l.covered += d
	for _, p := range l.procs {
		l.seconds[p] += d
	}
	l.from = end
}

// Cut returns everything observed before at and starts a new range there. The
// open observation is split exactly at the boundary.
func (l *Load) Cut(at time.Time) (samples []telemetry.LoadSample, covered float64) {
	if l.open {
		end := l.at.Add(l.nominal)
		if at.Before(end) {
			end = at
		}
		l.credit(end)
		if l.from.Before(at) {
			l.from = at
		}
	}
	for p := range l.samples {
		if _, ok := l.seconds[p]; !ok {
			l.seconds[p] = 0 // seen, but its whole interval lies after the cut
		}
	}
	for p, s := range l.seconds {
		samples = append(samples, telemetry.LoadSample{WaitClass: p.Class, WaitEvent: p.Event, QueryID: p.QueryID, Seconds: s, Samples: l.samples[p]})
	}
	sort.Slice(samples, func(i, j int) bool {
		a, b := samples[i], samples[j]
		if a.Seconds != b.Seconds {
			return a.Seconds > b.Seconds
		}
		return a.WaitClass+a.WaitEvent+a.QueryID < b.WaitClass+b.WaitEvent+b.QueryID
	})
	covered = l.covered
	l.floor = at
	l.reset()
	return samples, covered
}

// WaitClass maps a pg_stat_activity wait to one of telemetry.WaitClasses. No
// reported wait is "none": the process may be on CPU, but nothing measured that.
// WAL waits are split out of IO, LWLock and IPC because they share one cause; waits
// for a block count as IO (model.CountedWait). PostgreSQL 19 moved the buffer content
// lock from LWLock to the type Buffer. It stays in its class; BufferCleanup is the
// former BufferPin.
func WaitClass(typ, event string) (class, ev string) {
	typ, event = model.CountedWait(typ, event)
	switch {
	case typ == "":
		return "none", ""
	case strings.HasPrefix(strings.ToLower(event), "wal"):
		return "WAL", typ + ":" + event
	case typ == "Buffer" && event != "BufferCleanup":
		return "LWLock", typ + ":" + event
	case typ != "WAL" && typ != "none" && telemetry.WaitClasses[typ]:
		return typ, event
	}
	return "Other", typ + ":" + event
}
