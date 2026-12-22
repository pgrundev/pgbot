package timeline

import (
	"errors"
	"fmt"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Bounds of a request. A store groups before it asks.
const (
	MaxRows    = 20000 // per list
	MaxBuckets = 50000 // of the resolution, in a period
)

// Request asks for a period, or for sections of it. The first question has no
// "observed"; its answer says what to read. The second repeats now, requested and
// kept, and adds the rows. A section is answered when its input is there.
type Request struct {
	Now       time.Time `json:"now"`
	Requested Range     `json:"requested"`
	Kept      Kept      `json:"kept"`
	Observed  *Observed `json:"observed,omitempty"`

	Load      *LoadRows      `json:"load,omitempty"`
	Waits     *WaitRows      `json:"waits,omitempty"`
	Queries   *QueryRows     `json:"queries,omitempty"`
	Statement *StatementRows `json:"statement,omitempty"`
	Blocking  *BlockRows     `json:"blocking,omitempty"`
	Logs      *LogRows       `json:"logs,omitempty"`
	Plans     *PlanRows      `json:"plans,omitempty"`
	Metrics   *[]SeriesRow   `json:"metrics,omitempty"`
	Host      *HostRows      `json:"host,omitempty"`
}

// Report is the answer.
type Report struct {
	Period    *Period          `json:"period"`
	Load      *Load            `json:"load,omitempty"`
	Waits     *Waits           `json:"waits,omitempty"`
	Queries   *Queries         `json:"queries,omitempty"`
	Statement []StatementPoint `json:"statement,omitempty"`
	Blocking  *Blocking        `json:"blocking,omitempty"`
	Logs      *LogCounts       `json:"logs,omitempty"`
	Plans     *[]Plan          `json:"plans,omitempty"`
	Metrics   *[]Series        `json:"metrics,omitempty"`
	Host      *HostState       `json:"host,omitempty"`
}

// Answer answers a request. Every error is the request's fault.
func Answer(q Request) (*Report, error) {
	if q.Now.IsZero() {
		return nil, errors.New("now is required")
	}
	if err := q.check(); err != nil {
		return nil, err
	}
	p, err := NewPeriod(q.Now, q.Requested, q.Kept)
	if err != nil {
		return nil, err
	}
	if n := int64(p.Range.Seconds()) / p.Resolution; n > MaxBuckets {
		return nil, fmt.Errorf("the period has %d buckets, limit %d", n, MaxBuckets)
	}
	out := &Report{Period: p}
	if q.Observed == nil {
		if q.Load != nil || q.Waits != nil || q.Queries != nil || q.Statement != nil || q.Metrics != nil {
			return nil, errors.New("a section needs observed: without it no average is known")
		}
		return out, nil
	}
	p.Observe(*q.Observed)
	if q.Load != nil {
		out.Load = p.Load(*q.Load)
	}
	if q.Waits != nil {
		q.Waits.Limit = or(q.Waits.Limit, Defaults.Limits.Waits)
		out.Waits = p.Waits(*q.Waits)
	}
	if q.Queries != nil {
		q.Queries.Limit = or(q.Queries.Limit, Defaults.Limits.Queries)
		if out.Queries, err = p.Queries(*q.Queries); err != nil {
			return nil, err
		}
	}
	if q.Statement != nil {
		out.Statement = p.Statement(*q.Statement)
	}
	if q.Blocking != nil {
		q.Blocking.Limit = or(q.Blocking.Limit, Defaults.Limits.Blocking)
		out.Blocking = Blocks(*q.Blocking)
	}
	if q.Logs != nil {
		out.Logs = Logs(*q.Logs)
	}
	if q.Plans != nil {
		plans := Plans(*q.Plans)
		out.Plans = &plans
	}
	if q.Metrics != nil {
		series := p.Metrics(*q.Metrics)
		out.Metrics = &series
	}
	if q.Host != nil {
		out.Host = Host(*q.Host)
	}
	return out, nil
}

func or(limit, def int) int {
	if limit <= 0 {
		return def
	}
	return limit
}

// CheckLoad and CheckCounters refuse too many rows and numbers no store can have
// measured.
func CheckLoad(name string, rows []LoadRow) error {
	if len(rows) > MaxRows {
		return fmt.Errorf("%s has %d rows, limit %d", name, len(rows), MaxRows)
	}
	for i, r := range rows {
		if !(r.Seconds >= 0) || r.Samples < 0 || !telemetry.WaitClasses[r.Class] {
			return fmt.Errorf("%s[%d]: negative seconds or unknown wait class %q", name, i, r.Class)
		}
	}
	return nil
}

func CheckCounters(name string, rows []CounterRow) error {
	if len(rows) > MaxRows {
		return fmt.Errorf("%s has %d rows, limit %d", name, len(rows), MaxRows)
	}
	for i, r := range rows {
		if r.Calls < 0 || !(r.TotalMS >= 0) {
			return fmt.Errorf("%s[%d]: a counter cannot be negative", name, i)
		}
	}
	return nil
}

// check bounds the lists and refuses numbers no store can have measured.
func (q *Request) check() error {
	var problem error
	size := func(name string, n int) {
		if n > MaxRows && problem == nil {
			problem = fmt.Errorf("%s has %d rows, limit %d", name, n, MaxRows)
		}
	}
	load := func(name string, rows []LoadRow) {
		if problem == nil {
			problem = CheckLoad(name, rows)
		}
	}
	counters := func(name string, rows []CounterRow) {
		if problem == nil {
			problem = CheckCounters(name, rows)
		}
	}
	if o := q.Observed; o != nil {
		size("observed.explain", len(o.Explain))
		if len(o.Rows) > MaxBuckets {
			problem = fmt.Errorf("observed.rows has %d rows, limit %d", len(o.Rows), MaxBuckets)
		}
	}
	if s := q.Load; s != nil {
		load("load.rows", s.Rows)
		load("load.previous", s.Previous)
	}
	if s := q.Waits; s != nil {
		load("waits.rows", s.Rows)
		load("waits.previous", s.Previous)
	}
	if s := q.Queries; s != nil {
		load("queries.load", s.Load)
		counters("queries.counters", s.Counters)
		counters("queries.previous", s.Previous)
	}
	if s := q.Statement; s != nil {
		for i := range s.Load { // one statement's load needs no class
			if s.Load[i].Class == "" {
				s.Load[i].Class = "none"
			}
		}
		load("statement.load", s.Load)
		counters("statement.counters", s.Counters)
	}
	if s := q.Blocking; s != nil {
		size("blocking.edges", len(s.Edges))
		size("blocking.sessions", len(s.Sessions))
	}
	if s := q.Logs; s != nil {
		size("logs.rows", len(s.Rows))
	}
	if s := q.Plans; s != nil {
		size("plans.rows", len(s.Rows))
		size("plans.before", len(s.Before))
	}
	if s := q.Metrics; s != nil {
		size("metrics", len(*s))
	}
	return problem
}
