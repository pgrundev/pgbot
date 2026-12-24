package timeline

import (
	"cmp"
	"slices"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

// LoadRow is sampled database time of one group. A section says which of the
// grouping fields it needs; rows that agree in those are added up.
type LoadRow struct {
	Step    int     `json:"step"` // counted from the start of the range
	Class   string  `json:"wait_class"`
	Event   string  `json:"wait_event"`
	QueryID string  `json:"query_id"` // "" = not attributable
	Seconds float64 `json:"seconds"`
	Samples int     `json:"samples,omitempty"` // how many polls saw it; only for query windows
}

// counted returns the class and event the row counts in. Rows of an older collector
// have waits for a block under IPC or LWLock.
func (r LoadRow) counted() (class, event string) { return model.CountedWait(r.Class, r.Event) }

// LoadRows is a load section's input: rows by step, class and event, and those of
// the previous period by class and event. Without the event of an IPC or LWLock row
// nobody can tell whether it was a wait for a block; the answer then has a remark.
type LoadRows struct {
	Rows     []LoadRow `json:"rows"`
	Previous []LoadRow `json:"previous,omitempty"`
}

// WaitRows is a waits section's input: rows by class and event, of both periods.
type WaitRows struct {
	Rows     []LoadRow `json:"rows"`
	Previous []LoadRow `json:"previous,omitempty"`
	Limit    int       `json:"limit,omitempty"`
}

// Load is sampled database time.
type Load struct {
	Seconds     float64      `json:"database_seconds"`
	AAS         *float64     `json:"average_active_sessions"` // Seconds / covered seconds
	PreviousAAS *float64     `json:"previous_average_active_sessions,omitempty"`
	Classes     []WaitRow    `json:"classes"`
	Buckets     []LoadBucket `json:"buckets"`
	Remark      string       `json:"remark,omitempty"` // what to know before the two periods are compared
}

const remarkNoEvent = "Some IPC or LWLock rows name no event. Older collectors counted waits for a block there, newer ones count them as IO: a move between these classes may be the collector's update and not the workload."

// LoadBucket is one point of the load series. AAS is nil when nothing was observed.
type LoadBucket struct {
	Start          time.Time          `json:"start"`
	CoveredSeconds float64            `json:"covered_seconds"`
	AAS            *float64           `json:"average_active_sessions"`
	Seconds        map[string]float64 `json:"seconds_by_class"`
}

// WaitRow is load attributed to one wait class or event. The class "none" is
// active with no reported wait; it is not measured CPU.
type WaitRow struct {
	Class       string   `json:"wait_class"`
	Event       string   `json:"wait_event,omitempty"`
	Seconds     float64  `json:"seconds"`
	Share       float64  `json:"share"`
	AAS         *float64 `json:"average_active_sessions"`
	PreviousAAS *float64 `json:"previous_average_active_sessions,omitempty"`
}

// Waits is the ranked list of wait events. Hidden counts those beyond the limit.
type Waits struct {
	Events []WaitRow `json:"events"`
	Hidden int       `json:"hidden"`
}

// Load makes the load section.
func (p *Period) Load(in LoadRows) *Load {
	l := &Load{Buckets: make([]LoadBucket, p.Points)}
	l.Classes, l.Seconds = p.rank(in.Rows, in.Previous, false)
	l.AAS = ratio(l.Seconds, p.Coverage.CoveredSeconds)
	if p.Previous.Available {
		l.PreviousAAS = ratio(total(in.Previous), p.Previous.Coverage.CoveredSeconds)
	}
	for _, r := range slices.Concat(in.Rows, in.Previous) {
		if p.Previous.Available && r.Event == "" && (r.Class == "IPC" || r.Class == "LWLock") {
			l.Remark = remarkNoEvent
		}
	}
	sums := make([]float64, p.Points)
	for i := range l.Buckets {
		l.Buckets[i] = LoadBucket{Start: p.start(i), CoveredSeconds: p.covered[i], Seconds: map[string]float64{}}
	}
	for _, r := range in.Rows {
		if r.Step >= 0 && r.Step < p.Points {
			class, _ := r.counted()
			l.Buckets[r.Step].Seconds[class] += r.Seconds
			sums[r.Step] += r.Seconds
		}
	}
	for i := range l.Buckets {
		l.Buckets[i].AAS = ratio(sums[i], p.covered[i])
	}
	return l
}

// Waits makes the waits section.
func (p *Period) Waits(in WaitRows) *Waits {
	w := &Waits{}
	w.Events, _ = p.rank(in.Rows, in.Previous, true)
	w.Events, w.Hidden = cut(w.Events, in.Limit)
	return w
}

// rank adds up the load by class, or by class and event, largest first.
func (p *Period) rank(rows, previous []LoadRow, events bool) ([]WaitRow, float64) {
	type key struct{ class, event string }
	keyOf := func(r LoadRow) key {
		class, event := r.counted()
		if events {
			return key{class, event}
		}
		return key{class: class}
	}
	out, at := []WaitRow{}, map[key]int{}
	for _, r := range rows {
		k := keyOf(r)
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, WaitRow{Class: k.class, Event: k.event})
		}
		out[i].Seconds += r.Seconds
	}
	before := map[key]float64{}
	for _, r := range previous {
		before[keyOf(r)] += r.Seconds
	}
	sum := total(rows)
	for i := range out {
		w := &out[i]
		w.AAS = ratio(w.Seconds, p.Coverage.CoveredSeconds)
		if sum > 0 {
			w.Share = w.Seconds / sum
		}
		if p.Previous.Available {
			w.PreviousAAS = ratio(before[key{w.Class, w.Event}], p.Previous.Coverage.CoveredSeconds)
		}
	}
	slices.SortFunc(out, func(a, b WaitRow) int {
		return cmp.Or(cmp.Compare(b.Seconds, a.Seconds), cmp.Compare(a.Class, b.Class), cmp.Compare(a.Event, b.Event))
	})
	return out, sum
}

// total adds in the order of the rows, so that equal input gives equal digits.
func total(rows []LoadRow) (sum float64) {
	for _, r := range rows {
		sum += r.Seconds
	}
	return sum
}
