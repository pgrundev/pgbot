package timeline

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// FoldedID is the statement id under which a store adds up what it does not keep,
// or does not send, one by one. It counts in the totals and is never listed.
const FoldedID = "other"

// CounterRow is the movement of pg_stat_statements for one group.
type CounterRow struct {
	Step    int    `json:"step"` // only for a statement over time
	QueryID string `json:"query_id"`
	// TopLevel false: called from inside a function. Its time is part of the
	// caller's, so it never adds to a total.
	TopLevel   bool    `json:"top_level"`
	Calls      int64   `json:"calls"`
	TotalMS    float64 `json:"total_ms"`
	Rows       int64   `json:"rows"`
	SharedHit  int64   `json:"shared_blks_hit"`
	SharedRead int64   `json:"shared_blks_read"`
	TempBlocks int64   `json:"temp_blks"`
	WALBytes   int64   `json:"wal_bytes"`
	Partial    bool    `json:"partial"`
}

// QueryRows is a queries section's input: load by statement, class and event, and
// counters by statement and level, the latter also of the previous period.
type QueryRows struct {
	Load     []LoadRow         `json:"load"`
	Counters []CounterRow      `json:"counters"`
	Previous []CounterRow      `json:"previous,omitempty"`
	Texts    map[string]string `json:"texts"`

	QueryID string `json:"query_id,omitempty"` // only this one
	All     bool   `json:"all,omitempty"`      // housekeeping too
	Sort    string `json:"sort,omitempty"`     // load (default), total_ms, mean_ms or calls
	Limit   int    `json:"limit,omitempty"`
}

// Queries lists statements, by represented database time if not asked otherwise.
type Queries struct {
	// StatementsAvailable: pg_stat_statements counters exist for the range.
	StatementsAvailable bool    `json:"statements_available"`
	LoadSeconds         float64 `json:"load_seconds"`
	TotalMS             float64 `json:"total_ms"` // of top-level statements
	Top                 []Query `json:"top"`
	// Unattributed load has no statement id; Remainder is what is not listed.
	UnattributedSeconds float64 `json:"unattributed_load_seconds"`
	RemainderSeconds    float64 `json:"remainder_load_seconds"`
	RemainderMS         float64 `json:"remainder_ms"`
	HiddenHousekeeping  int     `json:"hidden_housekeeping"`
}

// Query is one statement. Load is sampled; calls and times are from
// pg_stat_statements and cover completed calls. Without those, Calls, TotalMS and
// MeanMS are nil and the other counters mean nothing.
type Query struct {
	QueryID        string   `json:"query_id"`
	TopLevel       bool     `json:"top_level"`
	Text           string   `json:"text,omitempty"`
	LoadSeconds    float64  `json:"load_seconds"`
	LoadShare      float64  `json:"load_share"`
	TopWait        string   `json:"top_wait,omitempty"`
	Calls          *int64   `json:"calls"`
	TotalMS        *float64 `json:"total_ms"`
	MeanMS         *float64 `json:"mean_ms"` // TotalMS / Calls, never an average of means
	Rows           int64    `json:"rows"`
	SharedHit      int64    `json:"shared_blks_hit"`
	SharedRead     int64    `json:"shared_blks_read"`
	TempBlocks     int64    `json:"temp_blks"`
	WALBytes       int64    `json:"wal_bytes"`
	Partial        bool     `json:"partial,omitempty"`
	PreviousMeanMS *float64 `json:"previous_mean_ms,omitempty"`
	PreviousCalls  *int64   `json:"previous_calls,omitempty"`
}

var reHousekeeping = regexp.MustCompile(`(?i)^\s*(set|show|reset|begin|start|commit|rollback|abort|end|savepoint|release|discard|deallocate)\b`)

// Statement is one statement at one level: called by itself, or from inside a
// function. The two are never added up, because a function's time contains that of
// the statements inside it.
type Statement struct {
	ID       string
	TopLevel bool
}

// Owner finds the statement that sampled load belongs to. Sampling cannot tell the
// levels apart; the caller's own is the likelier.
func Owner(all map[Statement]*Query, id string) *Query {
	if q := all[Statement{id, true}]; q != nil {
		return q
	}
	return all[Statement{id, false}]
}

// Queries makes the queries section.
func (p *Period) Queries(in QueryRows) (*Queries, error) {
	by := map[string]func(*Query) float64{
		"":         func(q *Query) float64 { return q.LoadSeconds },
		"load":     func(q *Query) float64 { return q.LoadSeconds },
		"total_ms": func(q *Query) float64 { return deref(q.TotalMS) },
		"mean_ms":  func(q *Query) float64 { return deref(q.MeanMS) },
		"calls":    func(q *Query) float64 { return float64(deref(q.Calls)) },
	}[in.Sort]
	if by == nil {
		return nil, fmt.Errorf("queries.sort %q: want load, total_ms, mean_ms or calls", in.Sort)
	}
	out := &Queries{Top: []Query{}}
	all, stats := Count(Measured(in.Counters))
	out.StatementsAvailable = len(all) > 0
	for _, q := range all {
		if q.TopLevel {
			out.TotalMS += *q.TotalMS
		}
	}
	waits := map[*Query]map[string]float64{}
	for _, r := range in.Load {
		out.LoadSeconds += r.Seconds
		if r.QueryID == "" {
			out.UnattributedSeconds += r.Seconds
			continue
		}
		q := Owner(stats, r.QueryID)
		if q == nil {
			q = &Query{QueryID: r.QueryID, TopLevel: true}
			stats[Statement{r.QueryID, true}] = q
			all = append(all, q)
		}
		q.LoadSeconds += r.Seconds
		if r.Class != "none" {
			if waits[q] == nil {
				waits[q] = map[string]float64{}
			}
			class, event := r.counted()
			waits[q][class+":"+strings.TrimPrefix(event, class+":")] += r.Seconds
		}
	}
	_, before := Count(Measured(in.Previous))
	var listed []*Query
	for _, q := range all {
		if q.QueryID == FoldedID || in.QueryID != "" && q.QueryID != in.QueryID {
			continue
		}
		q.Text = in.Texts[q.QueryID]
		// COMMIT is noise until it is where the time goes, waiting for the WAL.
		if !in.All && in.QueryID == "" && reHousekeeping.MatchString(q.Text) && q.LoadSeconds <= Defaults.HousekeepingShare*out.LoadSeconds {
			out.HiddenHousekeeping++
			continue
		}
		if out.LoadSeconds > 0 {
			q.LoadShare = q.LoadSeconds / out.LoadSeconds
		}
		for w, s := range waits[q] {
			if best := waits[q][q.TopWait]; q.TopWait == "" || s > best || s == best && w < q.TopWait {
				q.TopWait = w
			}
		}
		if b := before[Statement{q.QueryID, q.TopLevel}]; b != nil && p.Previous.Available {
			q.PreviousMeanMS, q.PreviousCalls = b.MeanMS, b.Calls
		}
		listed = append(listed, q)
	}
	slices.SortFunc(listed, func(a, b *Query) int {
		level := 0
		if a.TopLevel != b.TopLevel {
			if level = 1; a.TopLevel {
				level = -1
			}
		}
		return cmp.Or(cmp.Compare(by(b), by(a)), cmp.Compare(deref(b.TotalMS), deref(a.TotalMS)), cmp.Compare(a.QueryID, b.QueryID), level)
	})
	listed, _ = cut(listed, in.Limit)
	out.RemainderSeconds, out.RemainderMS = out.LoadSeconds-out.UnattributedSeconds, out.TotalMS
	for _, q := range listed {
		out.RemainderSeconds -= q.LoadSeconds
		if q.TopLevel {
			out.RemainderMS -= deref(q.TotalMS)
		}
		out.Top = append(out.Top, *q)
	}
	out.RemainderSeconds, out.RemainderMS = max(0, out.RemainderSeconds), max(0, out.RemainderMS)
	return out, nil
}

// Measured leaves out entries without a completed call. They only carried the
// statement's text.
func Measured(rows []CounterRow) []CounterRow {
	return slices.DeleteFunc(slices.Clone(rows), func(r CounterRow) bool { return r.Calls <= 0 })
}

// Count adds up counters by statement and level, in the order of the rows.
func Count(rows []CounterRow) ([]*Query, map[Statement]*Query) {
	var all []*Query
	at := map[Statement]*Query{}
	for _, r := range rows {
		k := Statement{r.QueryID, r.TopLevel}
		q := at[k]
		if q == nil {
			q = &Query{QueryID: r.QueryID, TopLevel: r.TopLevel, Calls: new(int64), TotalMS: new(float64)}
			at[k] = q
			all = append(all, q)
		}
		*q.Calls += r.Calls
		*q.TotalMS += r.TotalMS
		q.Rows, q.SharedHit, q.SharedRead = q.Rows+r.Rows, q.SharedHit+r.SharedHit, q.SharedRead+r.SharedRead
		q.TempBlocks, q.WALBytes, q.Partial = q.TempBlocks+r.TempBlocks, q.WALBytes+r.WALBytes, q.Partial || r.Partial
	}
	for _, q := range all {
		q.MeanMS = ratio(*q.TotalMS, float64(*q.Calls))
	}
	return all, at
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// StatementRows is the input of one statement over time: rows by step.
type StatementRows struct {
	Load     []LoadRow    `json:"load"`
	Counters []CounterRow `json:"counters"`
}

// StatementPoint is one step of a statement's course.
type StatementPoint struct {
	Start          time.Time `json:"start"`
	CoveredSeconds float64   `json:"covered_seconds"`
	AAS            *float64  `json:"average_active_sessions"`
	Calls          *int64    `json:"calls"`
	TotalMS        *float64  `json:"total_ms"`
	MeanMS         *float64  `json:"mean_ms"`
}

// Statement makes the course of one statement.
func (p *Period) Statement(in StatementRows) []StatementPoint {
	out := make([]StatementPoint, p.Points)
	load := make([]float64, p.Points)
	for _, r := range in.Load {
		if r.Step >= 0 && r.Step < p.Points {
			load[r.Step] += r.Seconds
		}
	}
	for _, r := range in.Counters {
		if r.Step < 0 || r.Step >= p.Points || r.Calls <= 0 {
			continue
		}
		x := &out[r.Step]
		if x.Calls == nil {
			x.Calls, x.TotalMS = new(int64), new(float64)
		}
		*x.Calls += r.Calls
		*x.TotalMS += r.TotalMS
	}
	for i := range out {
		x := &out[i]
		x.Start, x.CoveredSeconds, x.AAS = p.start(i), p.covered[i], ratio(load[i], p.covered[i])
		if x.Calls != nil {
			x.MeanMS = ratio(*x.TotalMS, float64(*x.Calls))
		}
	}
	return out
}
