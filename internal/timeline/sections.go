package timeline

import (
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// SeriesRow is one metric series, aggregated by the store. The meaning of a value
// follows the kind in the telemetry catalog: a gauge's is the mean of its samples, a
// delta's is the increase, with the seconds it was measured over beside it.
type SeriesRow struct {
	Name            string            `json:"name"`
	Dims            map[string]string `json:"dims,omitempty"`
	Value           *float64          `json:"value"`
	Max             *float64          `json:"max,omitempty"` // gauges
	Seconds         *float64          `json:"seconds,omitempty"`
	PreviousValue   *float64          `json:"previous_value,omitempty"`
	PreviousSeconds *float64          `json:"previous_seconds,omitempty"`
	Points          []*float64        `json:"points,omitempty"` // by step
	PointSeconds    []*float64        `json:"point_seconds,omitempty"`
}

// Series is one metric over the period. Points has one element per step; null is
// a gap. A delta's points and averages are per second of measured time.
type Series struct {
	Name      string            `json:"name"`
	Dims      map[string]string `json:"dims,omitempty"`
	Unit      string            `json:"unit"`
	Kind      string            `json:"kind"`
	Average   *float64          `json:"average"`
	Max       *float64          `json:"max,omitempty"`   // gauges
	Total     *float64          `json:"total,omitempty"` // deltas
	Previous  *float64          `json:"previous,omitempty"`
	Points    []*float64        `json:"points"`
	PerSecond bool              `json:"per_second,omitempty"`
}

// Metrics makes the metric series, by name. A name outside the catalog is left out,
// and so is a series seen only in the previous period.
func (p *Period) Metrics(rows []SeriesRow) []Series {
	out := []Series{}
	for _, r := range rows {
		def, ok := telemetry.Metrics[r.Name]
		if !ok || r.Value == nil {
			continue
		}
		s := Series{Name: r.Name, Dims: r.Dims, Unit: def.Unit, Kind: def.Kind, Points: make([]*float64, p.Points)}
		value := func(v, _ *float64) *float64 { return v }
		if def.Kind == telemetry.KindDelta {
			s.Total, s.PerSecond = r.Value, true
			value = func(v, sec *float64) *float64 {
				if v == nil || sec == nil {
					return nil
				}
				return ratio(*v, *sec)
			}
		} else {
			s.Max = r.Max
		}
		s.Average = value(r.Value, r.Seconds)
		if p.Previous.Available {
			s.Previous = value(r.PreviousValue, r.PreviousSeconds)
		}
		for i := range min(len(r.Points), p.Points) {
			var sec *float64
			if i < len(r.PointSeconds) {
				sec = r.PointSeconds[i]
			}
			s.Points[i] = value(r.Points[i], sec)
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Series) int { return strings.Compare(a.Name+a.Dim(), b.Name+b.Dim()) })
	return out
}

// Dim is the value of the series' dimension; no metric has more than one.
func (s Series) Dim() string {
	for _, v := range s.Dims {
		return v
	}
	return ""
}

// BlockRows is a blocking section's input: the edges of the period, and samples of
// the sessions in them.
type BlockRows struct {
	Edges    []telemetry.BlockEdge     `json:"edges"`
	Sessions []telemetry.SessionSample `json:"sessions"`
	Limit    int                       `json:"limit,omitempty"`
}

// Blocking is the list of blocking trees, oldest first. Hidden counts those beyond
// the limit.
type Blocking struct {
	Chains []BlockChain `json:"chains"`
	Hidden int          `json:"hidden"`
}

// Blocks makes the blocking section.
func Blocks(in BlockRows) *Blocking {
	b := &Blocking{}
	b.Chains, b.Hidden = cut(Chains(in.Edges, in.Sessions), in.Limit)
	return b
}

// LogRow counts events of one scope, category and severity.
type LogRow struct {
	Scope    string `json:"scope"`
	Category string `json:"category"`
	Severity string `json:"severity"`
	Count    int64  `json:"count"`
}

// LogRows is a log section's input. The rows are those the caller's filters keep.
type LogRows struct {
	Rows []LogRow `json:"rows"`
	// Cluster: also count events that name no database.
	Cluster bool `json:"cluster,omitempty"`
}

// LogCounts sums up the server log.
type LogCounts struct {
	Total         int64            `json:"total"`
	ByCategory    map[string]int64 `json:"by_category"`
	BySeverity    map[string]int64 `json:"by_severity"`
	ClusterHidden int64            `json:"cluster_events_hidden"`
}

// Logs makes the log counts.
func Logs(in LogRows) *LogCounts {
	c := &LogCounts{ByCategory: map[string]int64{}, BySeverity: map[string]int64{}}
	for _, r := range in.Rows {
		if r.Scope != "database" && !in.Cluster {
			c.ClusterHidden += r.Count
			continue
		}
		c.Total += r.Count
		c.ByCategory[r.Category] += r.Count
		c.BySeverity[r.Severity] += r.Count
	}
	return c
}

// Plan is one captured plan without its tree.
type Plan struct {
	PlanID        string    `json:"plan_id"`
	ObservedAt    time.Time `json:"observed_at"`
	QueryID       string    `json:"query_id,omitempty"`
	StructureHash string    `json:"structure_hash"`
	Source        string    `json:"source"`
	Mode          string    `json:"mode"` // estimated | executed
	Linkage       string    `json:"linkage"`
	DurationMS    *float64  `json:"duration_ms"`
	// PreviousPlan is the plan the statement had before, when its shape differs.
	PreviousPlan string `json:"previous_plan_id,omitempty"`
}

// PlanRows is a plans section's input: the plans to list, in order, and for each
// statement among them the last plan before the oldest one listed.
type PlanRows struct {
	Rows   []Plan `json:"rows"`
	Before []Plan `json:"before,omitempty"`
}

// Plans marks where a statement's plan changed its shape.
func Plans(in PlanRows) []Plan {
	byQuery := map[string][]Plan{}
	for _, x := range slices.Concat(in.Rows, in.Before) {
		if x.QueryID != "" { // a plan without a statement has no predecessor
			byQuery[x.QueryID] = append(byQuery[x.QueryID], x)
		}
	}
	for _, xs := range byQuery { // newest first
		slices.SortFunc(xs, func(a, b Plan) int {
			if c := b.ObservedAt.Compare(a.ObservedAt); c != 0 {
				return c
			}
			return strings.Compare(a.PlanID, b.PlanID)
		})
	}
	out := make([]Plan, 0, len(in.Rows))
	for _, x := range in.Rows {
		x.PreviousPlan = ""
		xs := byQuery[x.QueryID]
		i := slices.IndexFunc(xs, func(o Plan) bool { return o.ObservedAt.Before(x.ObservedAt) })
		if i >= 0 && xs[i].StructureHash != x.StructureHash {
			x.PreviousPlan = xs[i].PlanID
		}
		out = append(out, x)
	}
	return out
}

// HostRows is a host section's input: who measured the host in the period, and
// whether there are numbers.
type HostRows struct {
	Sources []HostSource `json:"sources"`
	Metrics bool         `json:"metrics"`
}

// HostSource is one place host numbers came from.
type HostSource struct {
	Source string `json:"source"`
	Scope  string `json:"scope"`
}

// HostState says whether a host can be shown. Host load is never inferred from
// sessions.
type HostState struct {
	Available bool `json:"available"`
	Mixed     bool `json:"mixed"` // the source changed, so averages mix both
}

// Host judges the mapping.
func Host(in HostRows) *HostState {
	h := &HostState{Available: in.Metrics || len(in.Sources) > 0}
	for _, s := range in.Sources {
		h.Mixed = h.Mixed || s != in.Sources[0]
	}
	return h
}
