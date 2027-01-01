package history

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// SchemaVersion versions the `pgbot history --json` document.
const SchemaVersion = "1.1.0"

// Sections of a report, in display order.
var Sections = []string{"overview", "incidents", "load", "waits", "queries", "blocking", "logs", "plans", "host"}

// The parts of a report that package timeline works out.
type (
	Range      = timeline.Range
	Coverage   = timeline.Coverage
	Gap        = timeline.Gap
	Previous   = timeline.Previous
	Load       = timeline.Load
	LoadBucket = timeline.LoadBucket
	WaitRow    = timeline.WaitRow
	Queries    = timeline.Queries
	Query      = timeline.Query
)

// Report is one range of history. A nil number means "not known"; it is never
// reported as zero.
type Report struct {
	SchemaVersion       string            `json:"history_schema_version"`
	Target              telemetry.Target  `json:"target"`
	Requested           Range             `json:"requested"`
	Range               Range             `json:"range"` // widened to whole buckets, ended at the newest batch
	ResolutionSeconds   int64             `json:"resolution_seconds"`
	CollectionStartedAt time.Time         `json:"collection_started_at"`
	LastBatchAt         time.Time         `json:"last_batch_at"`
	Coverage            Coverage          `json:"coverage"`
	Gaps                []Gap             `json:"gaps"`
	Previous            Previous          `json:"previous"`
	Collectors          []CollectorStatus `json:"collectors,omitempty"`
	Notes               []string          `json:"notes,omitempty"`

	Overview  []MetricSummary `json:"overview,omitempty"`
	Incidents []Incident      `json:"incidents,omitempty"`
	Load      *Load           `json:"load,omitempty"`
	Waits     []WaitRow       `json:"waits,omitempty"`
	Queries   *Queries        `json:"queries,omitempty"`
	Blocking  []BlockChain    `json:"blocking,omitempty"`
	Logs      *Logs           `json:"logs,omitempty"`
	Plans     []Plan          `json:"plans,omitempty"`
	Host      *Host           `json:"host,omitempty"`

	period *timeline.Period
}

// CollectorStatus is the newest status of one category.
type CollectorStatus = telemetry.CollectorStatus

// MetricSummary is one series over the range.
type MetricSummary struct {
	Name     string   `json:"name"`
	Dim      string   `json:"dim,omitempty"`
	Unit     string   `json:"unit"`
	Kind     string   `json:"kind"`
	Average  *float64 `json:"average,omitempty"`    // gauges
	Max      *float64 `json:"max,omitempty"`        // gauges
	Total    *float64 `json:"total,omitempty"`      // deltas
	PerSec   *float64 `json:"per_second,omitempty"` // deltas, over the seconds they were measured
	Previous *float64 `json:"previous,omitempty"`   // the same average or rate, one period earlier
}

// Logs is the classified server log for the range.
type Logs struct {
	Total         int64                `json:"total"`
	ByCategory    map[string]int64     `json:"by_category"`
	BySeverity    map[string]int64     `json:"by_severity"`
	ClusterHidden int64                `json:"cluster_events_hidden,omitempty"`
	Events        []telemetry.LogEvent `json:"events"` // newest first
	Truncated     bool                 `json:"truncated,omitempty"`
}

// Plan is one captured plan; Record is set when it was asked for by id.
type Plan struct {
	PlanID        string    `json:"plan_id"`
	ObservedAt    time.Time `json:"observed_at"`
	QueryID       string    `json:"query_id,omitempty"`
	Linkage       string    `json:"linkage"`
	Source        string    `json:"source"`
	Mode          string    `json:"mode"`
	StructureHash string    `json:"structure_hash"`
	DurationMS    *float64  `json:"duration_ms,omitempty"`
	// PreviousPlan is the plan the statement had before, when its shape differs.
	PreviousPlan string                `json:"previous_plan_id,omitempty"`
	Record       *telemetry.PlanRecord `json:"record,omitempty"`
}

// Host is the operator-mapped host. Unavailable targets say why.
type Host struct {
	Available bool                  `json:"available"`
	Reason    string                `json:"reason,omitempty"`
	Latest    *telemetry.HostSample `json:"latest,omitempty"`
	Metrics   []MetricSummary       `json:"metrics,omitempty"`
}

// Options select the target, the half-open range and what to read.
type Options struct {
	Target   string // fingerprint; "" when the store holds exactly one
	From, To time.Time
	Section  string // one of Sections, or "" for all
	Limit    int
	All      bool // include transaction control, SET and the like
	Cluster  bool // include log events not attributable to this database
	QueryID  string
	PlanID   string
	Category string
}

// ErrNoHistory means nothing was ever collected for the target.
var ErrNoHistory = errors.New("no collected history; start collecting with `pgbot monitor run`")

// Targets lists every target with its identity, newest activity first.
func (s *Store) Targets() ([]telemetry.Target, error) {
	rows, err := s.db.Query(`SELECT identity FROM targets ORDER BY last_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []telemetry.Target
	for rows.Next() {
		var raw string
		var t telemetry.Target
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Target finds a collected database by fingerprint; "" means the only one.
func (s *Store) Target(fingerprint string) (telemetry.Target, error) {
	all, err := s.Targets()
	if err != nil {
		return telemetry.Target{}, err
	}
	names := make([]string, len(all))
	for i, t := range all {
		if t.Fingerprint == fingerprint || fingerprint == "" && len(all) == 1 {
			return t, nil
		}
		names[i] = t.Fingerprint + " (" + t.Database + ")"
	}
	if len(all) == 0 || fingerprint != "" {
		return telemetry.Target{}, ErrNoHistory
	}
	return telemetry.Target{}, fmt.Errorf("history holds %d databases; choose one with --target: %s", len(all), strings.Join(names, ", "))
}

// Report reads one range.
func (s *Store) Report(o Options) (*Report, error) {
	target, err := s.Target(o.Target)
	if err != nil {
		return nil, err
	}
	o.Target = target.Fingerprint
	if o.Limit <= 0 {
		o.Limit = 20
	}
	if !o.To.After(o.From) {
		return nil, errors.New("the range is empty: --to must be after --from")
	}
	r := &Report{SchemaVersion: SchemaVersion, Requested: Range{From: o.From.UTC(), To: o.To.UTC()}, Gaps: []Gap{}}
	var identity string
	var first, last int64
	err = s.db.QueryRow(`SELECT identity, first_at, last_at FROM targets WHERE target = ?`, o.Target).Scan(&identity, &first, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoHistory
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(identity), &r.Target); err != nil {
		return nil, err
	}
	r.CollectionStartedAt, r.LastBatchAt = time.UnixMilli(first).UTC(), time.UnixMilli(last).UTC()

	// Minutes exist only for recent data; an older range is answered in hours.
	kept := timeline.Kept{StartedAt: &r.CollectionStartedAt, LastEnd: &r.LastBatchAt, From: s.now().Add(-s.limits.Retention)}
	if kept.MinutesFrom, err = s.minutesFrom(o.Target, o.To); err != nil {
		return nil, err
	}
	p, err := timeline.NewPeriod(s.now(), r.Requested, kept)
	if err != nil {
		return nil, err
	}
	if p.Resolution == hourRes {
		r.Notes = append(r.Notes, "part of this range is kept only as hourly summaries; sessions and blocking are not kept that long")
	}
	seen, err := s.observed(o.Target, p)
	if err != nil {
		return nil, err
	}
	p.Observe(seen)
	r.period, r.ResolutionSeconds, r.Range = p, p.Resolution, p.Range
	r.Coverage, r.Gaps, r.Previous = p.Coverage, p.Gaps, p.Previous
	if r.CollectionStartedAt.After(r.Range.From) {
		r.Notes = append(r.Notes, "the range begins before collection started")
	}
	var statuses string
	err = s.db.QueryRow(`SELECT collectors FROM batches WHERE target = ? AND end_at <= ? ORDER BY end_at DESC LIMIT 1`,
		o.Target, r.Range.To.UnixMilli()).Scan(&statuses)
	if err == nil {
		err = json.Unmarshal([]byte(statuses), &r.Collectors)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	for _, sec := range []struct {
		name string
		fill func(Options, *Report) error
	}{{"overview", s.overview}, {"incidents", s.incidents}, {"load", s.load}, {"waits", s.waits}, {"queries", s.queries}, {"blocking", s.blocking},
		{"logs", s.logs}, {"plans", s.plans}, {"host", s.host}} {
		if o.Section == "" || o.Section == sec.name {
			if err := sec.fill(o, r); err != nil {
				return nil, fmt.Errorf("%s: %w", sec.name, err)
			}
		}
	}
	return r, nil
}

// minutesFrom is the end of the newest folded hour before to; zero when there is none.
func (s *Store) minutesFrom(target string, to time.Time) (time.Time, error) {
	var end sql.NullInt64
	err := s.db.QueryRow(`SELECT max(ts) + 3600 FROM coverage WHERE target = ? AND res = 3600 AND ts < ?`, target, to.Unix()).Scan(&end)
	if err != nil || !end.Valid {
		return time.Time{}, err
	}
	return time.Unix(end.Int64, 0).UTC(), nil
}

// observed reads the coverage of a period and, when it is wanted, of the one before.
func (s *Store) observed(target string, p *timeline.Period) (o timeline.Observed, err error) {
	if o.Rows, err = s.coverage(target, p.Range, p.Resolution); err != nil || p.Previous.Code != "" {
		return o, err
	}
	rows, err := s.coverage(target, p.Previous.Range, int64(p.Previous.Seconds()))
	if len(rows) > 0 {
		o.Previous = &rows[0]
		for _, r := range rows[1:] { // the range need not begin at a multiple of its length
			o.Previous.Covered += r.Covered
			o.Previous.Polls, o.Previous.Failed = o.Previous.Polls+r.Polls, o.Previous.Failed+r.Failed
			o.Previous.Missed, o.Previous.Dropped = o.Previous.Missed+r.Missed, o.Previous.Dropped+r.Dropped
		}
	}
	return o, err
}

// coverage sums the coverage of rg in buckets of res seconds.
func (s *Store) coverage(target string, rg Range, res int64) ([]timeline.CoverageRow, error) {
	rows, err := s.db.Query(`SELECT ts / ?1 * ?1, sum(covered), sum(polls), sum(failed), sum(missed), sum(dropped), max(reason)
		FROM coverage WHERE target = ?2 AND ts >= ?3 AND ts < ?4 GROUP BY 1`, res, target, rg.From.Unix(), rg.To.Unix())
	return scan(rows, err, func(r *timeline.CoverageRow) []any {
		return []any{(*unixTime)(&r.At), &r.Covered, &r.Polls, &r.Failed, &r.Missed, &r.Dropped, &r.Reason}
	})
}

// unixTime scans unix seconds.
type unixTime time.Time

func (t *unixTime) Scan(v any) error {
	n, ok := v.(int64)
	if !ok {
		return fmt.Errorf("a time is stored as %T", v)
	}
	*t = unixTime(time.Unix(n, 0).UTC())
	return nil
}

// scan reads every row into a T whose fields the function names.
func scan[T any](rows *sql.Rows, err error, fields func(*T) []any) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := rows.Scan(fields(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// series sums the metric series of one range.
func (s *Store) series(target string, rg Range, host bool) ([]timeline.SeriesRow, error) {
	op := "NOT LIKE"
	if host {
		op = "LIKE"
	}
	type row struct {
		name, dim            string
		sum, max, n, seconds float64
	}
	rows, err := s.db.Query(`SELECT name, dim, sum(sum), max(max), sum(n), sum(interval_s) FROM metrics
		WHERE target = ? AND ts >= ? AND ts < ? AND name `+op+` 'host%' GROUP BY name, dim`, target, rg.From.Unix(), rg.To.Unix())
	got, err := scan(rows, err, func(r *row) []any { return []any{&r.name, &r.dim, &r.sum, &r.max, &r.n, &r.seconds} })
	var out []timeline.SeriesRow
	for _, r := range got {
		x := timeline.SeriesRow{Name: r.name, Value: &r.sum, Max: &r.max, Seconds: &r.seconds}
		if telemetry.Metrics[r.name].Kind == telemetry.KindGauge {
			mean := r.sum / r.n
			x.Value = &mean
		}
		for d := range telemetry.Metrics[r.name].Dims { // the file keeps the value only
			x.Dims = map[string]string{d: r.dim}
		}
		out = append(out, x)
	}
	return out, err
}

func (s *Store) summaries(o Options, r *Report, host bool) ([]MetricSummary, error) {
	rows, err := s.series(o.Target, r.Range, host)
	if err != nil {
		return nil, err
	}
	if r.Previous.Available {
		prev, err := s.series(o.Target, r.Previous.Range, host)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			for _, p := range prev {
				if p.Name == rows[i].Name && maps.Equal(p.Dims, rows[i].Dims) {
					rows[i].PreviousValue, rows[i].PreviousSeconds = p.Value, p.Seconds
				}
			}
		}
	}
	var out []MetricSummary
	for _, x := range r.period.Metrics(rows) {
		m := MetricSummary{Name: x.Name, Dim: x.Dim(), Unit: x.Unit, Kind: x.Kind, Max: x.Max, Total: x.Total, Previous: x.Previous}
		if x.PerSecond {
			m.PerSec = x.Average
		} else {
			m.Average = x.Average
		}
		out = append(out, m)
	}
	return out, nil
}

func (s *Store) overview(o Options, r *Report) (err error) {
	r.Overview, err = s.summaries(o, r, false)
	return err
}

// loadRows sums the load of a range by the given columns, from step, wait_class,
// wait_event and query_id; the others stay empty. A step is counted from the start.
func (s *Store) loadRows(target string, rg Range, step int64, by ...string) ([]timeline.LoadRow, error) {
	cols := []string{"0", "''", "''", "''"}
	for i, c := range []string{"step", "wait_class", "wait_event", "query_id"} {
		if slices.Contains(by, c) {
			cols[i] = c
		}
	}
	rows, err := s.db.Query(strings.Replace(`SELECT `+strings.Join(cols, ", ")+`, sum(seconds) FROM load WHERE target = ?1 AND ts >= ?2 AND ts < ?3
		GROUP BY 1, 2, 3, 4 ORDER BY 1, 2, 3, 4`, "step", fmt.Sprintf("(ts - ?2) / %d", step), 1), target, rg.From.Unix(), rg.To.Unix())
	return scan(rows, err, func(r *timeline.LoadRow) []any {
		return []any{&r.Step, &r.Class, &r.Event, &r.QueryID, &r.Seconds}
	})
}

func (s *Store) waits(o Options, r *Report) error {
	var in timeline.WaitRows
	var err error
	if in.Rows, err = s.loadRows(o.Target, r.Range, 1, "wait_class", "wait_event"); err != nil {
		return err
	}
	if r.Previous.Available {
		if in.Previous, err = s.loadRows(o.Target, r.Previous.Range, 1, "wait_class", "wait_event"); err != nil {
			return err
		}
	}
	r.Waits = r.period.Waits(in).Events
	return nil
}

func (s *Store) load(o Options, r *Report) error {
	var in timeline.LoadRows
	var err error
	if in.Rows, err = s.loadRows(o.Target, r.Range, r.period.Step, "step", "wait_class", "wait_event"); err != nil {
		return err
	}
	if r.Previous.Available {
		if in.Previous, err = s.loadRows(o.Target, r.Previous.Range, 1, "wait_class", "wait_event"); err != nil {
			return err
		}
	}
	r.Load = r.period.Load(in)
	return nil
}

// counters sums the statement counters of a range.
func (s *Store) counters(target string, rg Range) ([]timeline.CounterRow, error) {
	rows, err := s.db.Query(`SELECT query_id, top_level, sum(calls), sum(total_ms), sum(rows), sum(hit), sum(read), sum(temp), sum(wal), max(partial)
		FROM queries WHERE target = ? AND ts >= ? AND ts < ? GROUP BY 1, 2 ORDER BY 1, 2`, target, rg.From.Unix(), rg.To.Unix())
	return scan(rows, err, func(q *timeline.CounterRow) []any {
		return []any{&q.QueryID, &q.TopLevel, &q.Calls, &q.TotalMS, &q.Rows, &q.SharedHit, &q.SharedRead, &q.TempBlocks, &q.WALBytes, &q.Partial}
	})
}

func (s *Store) queries(o Options, r *Report) error {
	in := timeline.QueryRows{QueryID: o.QueryID, All: o.All, Limit: o.Limit}
	var err error
	if in.Counters, err = s.counters(o.Target, r.Range); err != nil {
		return err
	}
	if r.Previous.Available {
		if in.Previous, err = s.counters(o.Target, r.Previous.Range); err != nil {
			return err
		}
	}
	if in.Load, err = s.loadRows(o.Target, r.Range, 1, "wait_class", "wait_event", "query_id"); err != nil {
		return err
	}
	if in.Texts, err = s.queryTexts(o.Target); err != nil {
		return err
	}
	if r.Queries, err = r.period.Queries(in); err != nil {
		return err
	}
	if !r.Queries.StatementsAvailable {
		r.Notes = append(r.Notes, "no pg_stat_statements counters for this range: calls and execution time are unknown, load is sampled")
	}
	return nil
}

// decodeAll reads one JSON column.
func decodeAll[T any](s *Store, q string, args ...any) ([]T, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var raw string
		var v T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) blocking(o Options, r *Report) error {
	from, to := r.Range.From.UnixMilli(), r.Range.To.UnixMilli()
	edges, err := decodeAll[telemetry.BlockEdge](s, `SELECT edge FROM edges WHERE target = ? AND at >= ? AND at < ? ORDER BY at`, o.Target, from, to)
	if err != nil {
		return err
	}
	sessions, err := decodeAll[telemetry.SessionSample](s, `SELECT sample FROM sessions WHERE target = ? AND at >= ? AND at < ?`, o.Target, from, to)
	if err != nil {
		return err
	}
	r.Blocking = Chains(edges, sessions)
	return nil
}

func (s *Store) logs(o Options, r *Report) error {
	from, to := r.Range.From.UnixMilli(), r.Range.To.UnixMilli()
	rows, err := s.db.Query(`SELECT scope, category, severity, sum(n) FROM logs WHERE target = ?1 AND at >= ?2 AND at < ?3
		AND (?4 = '' OR category = ?4) GROUP BY 1, 2, 3`, o.Target, from, to, o.Category)
	counts, err := scan(rows, err, func(l *timeline.LogRow) []any { return []any{&l.Scope, &l.Category, &l.Severity, &l.Count} })
	if err != nil {
		return err
	}
	c := timeline.Logs(timeline.LogRows{Rows: counts, Cluster: o.Cluster})
	l := &Logs{Total: c.Total, ByCategory: c.ByCategory, BySeverity: c.BySeverity, ClusterHidden: c.ClusterHidden}
	r.Logs = l
	l.Events, err = decodeAll[telemetry.LogEvent](s, `SELECT event FROM logs WHERE target = ?1 AND at >= ?2 AND at < ?3
		AND (?4 OR scope = 'database') AND (?5 = '' OR category = ?5) ORDER BY at DESC, event_id LIMIT ?6`,
		o.Target, from, to, o.Cluster, o.Category, o.Limit+1)
	if len(l.Events) > o.Limit {
		l.Events, l.Truncated = l.Events[:o.Limit], true
	}
	return err
}

func (s *Store) plans(o Options, r *Report) error {
	from := r.Range.From.UnixMilli()
	recs, err := decodeAll[telemetry.PlanRecord](s, `SELECT record FROM plans WHERE target = ?1 AND at >= ?2 AND at < ?3
		AND (?4 = '' OR plan_id = ?4) AND (?5 = '' OR query_id = ?5) ORDER BY at DESC, plan_id LIMIT ?6`,
		o.Target, from, r.Range.To.UnixMilli(), o.PlanID, o.QueryID, o.Limit)
	if err != nil {
		return err
	}
	var in timeline.PlanRows
	oldest := map[string]time.Time{}
	for _, p := range recs {
		in.Rows = append(in.Rows, planRow(p))
		oldest[p.QueryID] = p.ObservedAt // newest first, so the last one stays
	}
	delete(oldest, "")
	for q, at := range oldest {
		before, err := decodeAll[telemetry.PlanRecord](s, `SELECT record FROM plans WHERE target = ? AND query_id = ? AND at < ? ORDER BY at DESC, plan_id LIMIT 1`,
			o.Target, q, at.UnixMilli())
		if err != nil {
			return err
		}
		for _, p := range before {
			in.Before = append(in.Before, planRow(p))
		}
	}
	r.Plans = []Plan{}
	for i, x := range timeline.Plans(in) {
		row := Plan{PlanID: x.PlanID, ObservedAt: x.ObservedAt, QueryID: x.QueryID, Linkage: x.Linkage, Source: x.Source,
			Mode: x.Mode, StructureHash: x.StructureHash, DurationMS: x.DurationMS, PreviousPlan: x.PreviousPlan}
		if o.PlanID != "" {
			row.Record = &recs[i]
		}
		r.Plans = append(r.Plans, row)
	}
	return nil
}

func planRow(p telemetry.PlanRecord) timeline.Plan {
	return timeline.Plan{PlanID: p.PlanID, ObservedAt: p.ObservedAt, QueryID: p.QueryID, StructureHash: p.StructureHash,
		Source: p.Source, Mode: p.Mode, Linkage: p.Linkage, DurationMS: p.DurationMS}
}

func (s *Store) host(o Options, r *Report) error {
	h := &Host{}
	r.Host = h
	latest, err := decodeAll[telemetry.HostSample](s, `SELECT sample FROM hosts WHERE target = ? AND at >= ? AND at < ? ORDER BY at DESC LIMIT 1`,
		o.Target, r.Range.From.UnixMilli(), r.Range.To.UnixMilli())
	if err != nil {
		return err
	}
	if h.Metrics, err = s.summaries(o, r, true); err != nil {
		return err
	}
	if len(latest) > 0 {
		h.Latest = &latest[0]
	}
	rows, err := s.db.Query(`SELECT DISTINCT coalesce(sample ->> '$.source', ''), coalesce(sample ->> '$.scope', '') FROM hosts WHERE target = ? AND at >= ? AND at < ?`,
		o.Target, r.Range.From.UnixMilli(), r.Range.To.UnixMilli())
	sources, err := scan(rows, err, func(h *timeline.HostSource) []any { return []any{&h.Source, &h.Scope} })
	if err != nil {
		return err
	}
	state := timeline.Host(timeline.HostRows{Sources: sources, Metrics: len(h.Metrics) > 0})
	if state.Mixed {
		r.Notes = append(r.Notes, "the host source changed during this period; its averages mix both")
	}
	if h.Available = state.Available; !h.Available {
		h.Reason = "no host source is mapped to this database for this range; host load is never inferred from sessions"
	}
	return nil
}
