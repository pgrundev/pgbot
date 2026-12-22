package history

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// SchemaVersion versions the `pgbot history --json` document.
const SchemaVersion = "1.0.0"

// Sections of a report, in display order.
var Sections = []string{"overview", "load", "waits", "queries", "blocking", "logs", "plans", "host"}

// Range is half-open: [From, To).
type Range struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (r Range) seconds() float64 { return r.To.Sub(r.From).Seconds() }

// Coverage says how much of a range was observed.
type Coverage struct {
	WallSeconds    float64 `json:"wall_seconds"`
	CoveredSeconds float64 `json:"covered_seconds"`
	Ratio          float64 `json:"ratio"`
	Polls          int64   `json:"polls"`
	FailedPolls    int64   `json:"failed_polls,omitempty"`
	MissedPolls    int64   `json:"missed_polls,omitempty"`
	Dropped        int64   `json:"dropped,omitempty"`
}

// Gap is a stretch in which nothing was observed.
type Gap struct {
	Range
	Reason string `json:"reason"`
}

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

	Overview []MetricSummary `json:"overview,omitempty"`
	Load     *Load           `json:"load,omitempty"`
	Waits    []WaitRow       `json:"waits,omitempty"`
	Queries  *Queries        `json:"queries,omitempty"`
	Blocking []BlockChain    `json:"blocking,omitempty"`
	Logs     *Logs           `json:"logs,omitempty"`
	Plans    []Plan          `json:"plans,omitempty"`
	Host     *Host           `json:"host,omitempty"`
}

// CollectorStatus is the newest status of one category.
type CollectorStatus = telemetry.CollectorStatus

// Previous is the equal period just before, when it was collected.
type Previous struct {
	Range
	Available bool      `json:"available"`
	Reason    string    `json:"reason,omitempty"`
	Coverage  *Coverage `json:"coverage,omitempty"`
}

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

// Load is sampled database time.
type Load struct {
	Seconds     float64      `json:"database_seconds"`
	AAS         *float64     `json:"average_active_sessions"` // Seconds / covered seconds
	PreviousAAS *float64     `json:"previous_average_active_sessions,omitempty"`
	Classes     []WaitRow    `json:"classes"`
	Buckets     []LoadBucket `json:"buckets"`
}

// LoadBucket is one point of the load series. AAS is nil when nothing was observed.
type LoadBucket struct {
	Start          time.Time          `json:"start"`
	CoveredSeconds float64            `json:"covered_seconds"`
	AAS            *float64           `json:"average_active_sessions"`
	Seconds        map[string]float64 `json:"seconds_by_class,omitempty"`
}

// WaitRow is load attributed to one wait class or event.
type WaitRow struct {
	Class       string   `json:"wait_class"`
	Event       string   `json:"wait_event,omitempty"`
	Seconds     float64  `json:"seconds"`
	Share       float64  `json:"share"`
	AAS         *float64 `json:"average_active_sessions,omitempty"`
	PreviousAAS *float64 `json:"previous_average_active_sessions,omitempty"`
}

// Queries lists statements by represented database time, then by execution time.
type Queries struct {
	// StatementsAvailable: pg_stat_statements counters exist for the range.
	StatementsAvailable bool    `json:"statements_available"`
	LoadSeconds         float64 `json:"load_seconds"`
	TotalMS             float64 `json:"total_ms"`
	Top                 []Query `json:"top"`
	// Unattributed load has no statement id; Remainder is what is not listed.
	UnattributedSeconds float64 `json:"unattributed_load_seconds"`
	RemainderSeconds    float64 `json:"remainder_load_seconds"`
	RemainderMS         float64 `json:"remainder_ms"`
	HiddenHousekeeping  int     `json:"hidden_housekeeping,omitempty"`
}

// Query is one statement.
type Query struct {
	QueryID        string   `json:"query_id"`
	Text           string   `json:"text,omitempty"`
	LoadSeconds    float64  `json:"load_seconds"`
	LoadShare      float64  `json:"load_share"`
	TopWait        string   `json:"top_wait,omitempty"`
	Calls          int64    `json:"calls"`
	TotalMS        float64  `json:"total_ms"`
	MeanMS         *float64 `json:"mean_ms,omitempty"` // TotalMS / Calls, never an average of means
	Rows           int64    `json:"rows"`
	SharedHit      int64    `json:"shared_blks_hit"`
	SharedRead     int64    `json:"shared_blks_read"`
	TempBlocks     int64    `json:"temp_blks"`
	WALBytes       int64    `json:"wal_bytes"`
	Partial        bool     `json:"partial,omitempty"`
	PreviousMeanMS *float64 `json:"previous_mean_ms,omitempty"`
	PreviousCalls  *int64   `json:"previous_calls,omitempty"`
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
	PlanID        string                `json:"plan_id"`
	ObservedAt    time.Time             `json:"observed_at"`
	QueryID       string                `json:"query_id,omitempty"`
	Linkage       string                `json:"linkage"`
	Source        string                `json:"source"`
	Mode          string                `json:"mode"`
	StructureHash string                `json:"structure_hash"`
	DurationMS    *float64              `json:"duration_ms,omitempty"`
	Record        *telemetry.PlanRecord `json:"record,omitempty"`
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
	r := &Report{SchemaVersion: SchemaVersion, Requested: Range{o.From.UTC(), o.To.UTC()}, Gaps: []Gap{}}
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
	res := time.Minute
	var hours int
	if err := s.db.QueryRow(`SELECT count(*) FROM coverage WHERE target = ? AND res = 3600 AND ts + 3600 > ? AND ts < ?`,
		o.Target, o.From.Unix(), o.To.Unix()).Scan(&hours); err != nil {
		return nil, err
	}
	if hours > 0 {
		res = time.Hour
		r.Notes = append(r.Notes, "part of this range is kept only as hourly summaries; sessions and blocking are not kept that long")
	}
	r.ResolutionSeconds = int64(res.Seconds())
	r.Range = Range{o.From.UTC().Truncate(res), ceil(o.To.UTC(), res)}
	// The running collector has not flushed the current minute yet: that is not a gap.
	if end := ceil(r.LastBatchAt, time.Minute); r.Range.To.After(end) && s.now().Sub(r.LastBatchAt) < 150*time.Second && end.After(r.Range.From) {
		r.Range.To = end
	}
	if r.Coverage, r.Gaps, err = s.coverage(o.Target, r.Range, res); err != nil {
		return nil, err
	}
	if r.CollectionStartedAt.After(r.Range.From) {
		r.Notes = append(r.Notes, "the range begins before collection started")
	}
	if err := s.previous(o.Target, r); err != nil {
		return nil, err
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
	}{{"overview", s.overview}, {"load", s.load}, {"waits", s.waits}, {"queries", s.queries}, {"blocking", s.blocking},
		{"logs", s.logs}, {"plans", s.plans}, {"host", s.host}} {
		if o.Section == "" || o.Section == sec.name {
			if err := sec.fill(o, r); err != nil {
				return nil, fmt.Errorf("%s: %w", sec.name, err)
			}
		}
	}
	return r, nil
}

func ceil(t time.Time, d time.Duration) time.Time {
	if f := t.Truncate(d); f.Before(t) {
		return f.Add(d)
	}
	return t
}

func (s *Store) coverage(target string, rg Range, res time.Duration) (Coverage, []Gap, error) {
	c := Coverage{WallSeconds: rg.seconds()}
	rows, err := s.db.Query(`SELECT ts / ?1 * ?1, sum(covered), sum(polls), sum(failed), sum(missed), sum(dropped), max(reason)
		FROM coverage WHERE target = ?2 AND ts >= ?3 AND ts < ?4 GROUP BY 1`, int64(res.Seconds()), target, rg.From.Unix(), rg.To.Unix())
	if err != nil {
		return c, nil, err
	}
	defer rows.Close()
	covered, reasons := map[int64]float64{}, map[int64]string{}
	for rows.Next() {
		var ts, polls, failed, missed, dropped int64
		var cov float64
		var reason string
		if err := rows.Scan(&ts, &cov, &polls, &failed, &missed, &dropped, &reason); err != nil {
			return c, nil, err
		}
		covered[ts] = cov
		if reason == "" {
			reason = "no successful poll"
		}
		reasons[ts] = reason
		c.CoveredSeconds += cov
		c.Polls, c.FailedPolls, c.MissedPolls, c.Dropped = c.Polls+polls, c.FailedPolls+failed, c.MissedPolls+missed, c.Dropped+dropped
	}
	if err := rows.Err(); err != nil {
		return c, nil, err
	}
	if c.WallSeconds > 0 {
		c.Ratio = min(1, c.CoveredSeconds/c.WallSeconds)
	}
	gaps := []Gap{}
	for t := rg.From; t.Before(rg.To); t = t.Add(res) {
		if covered[t.Unix()] > 0 {
			continue
		}
		reason, ok := reasons[t.Unix()]
		if !ok {
			reason = "the collector was not running"
		}
		if n := len(gaps); n > 0 && gaps[n-1].To.Equal(t) && gaps[n-1].Reason == reason {
			gaps[n-1].To = t.Add(res)
		} else {
			gaps = append(gaps, Gap{Range{t, t.Add(res)}, reason})
		}
	}
	return c, gaps, nil
}

func (s *Store) previous(target string, r *Report) error {
	p := &r.Previous
	p.Range = Range{r.Range.From.Add(-r.Range.To.Sub(r.Range.From)), r.Range.From}
	oldest := s.now().Add(-s.limits.Retention)
	switch {
	case p.From.Before(oldest):
		p.Reason = "the previous period is older than the retention of this history"
		return nil
	case p.From.Before(r.CollectionStartedAt.Truncate(time.Minute)):
		p.Reason = "collection had not started for all of the previous period"
		return nil
	}
	if r.ResolutionSeconds == minuteRes {
		var folded int
		if err := s.db.QueryRow(`SELECT count(*) FROM coverage WHERE target = ? AND res = 3600 AND ts + 3600 > ? AND ts < ?`,
			target, p.From.Unix(), p.To.Unix()).Scan(&folded); err != nil {
			return err
		}
		if folded > 0 {
			p.Reason = "the previous period is kept only as hourly summaries"
			return nil
		}
	}
	c, _, err := s.coverage(target, p.Range, time.Minute)
	if err != nil {
		return err
	}
	p.Coverage = &c
	if c.CoveredSeconds == 0 {
		p.Reason = "nothing was observed in the previous period"
		return nil
	}
	p.Available = true
	return nil
}

func ratio(a, b float64) *float64 {
	if b <= 0 {
		return nil
	}
	v := a / b
	return &v
}

func (s *Store) metricSums(target string, rg Range, host bool) (map[[2]string][4]float64, error) {
	op := "NOT LIKE"
	if host {
		op = "LIKE"
	}
	rows, err := s.db.Query(`SELECT name, dim, sum(sum), max(max), sum(n), sum(interval_s) FROM metrics
		WHERE target = ? AND ts >= ? AND ts < ? AND name `+op+` 'host%' GROUP BY name, dim`, target, rg.From.Unix(), rg.To.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[2]string][4]float64{}
	for rows.Next() {
		var k [2]string
		var v [4]float64
		if err := rows.Scan(&k[0], &k[1], &v[0], &v[1], &v[2], &v[3]); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func (s *Store) summaries(o Options, r *Report, host bool) ([]MetricSummary, error) {
	cur, err := s.metricSums(o.Target, r.Range, host)
	if err != nil {
		return nil, err
	}
	prev := map[[2]string][4]float64{}
	if r.Previous.Available {
		if prev, err = s.metricSums(o.Target, r.Previous.Range, host); err != nil {
			return nil, err
		}
	}
	mean := func(kind string, v [4]float64) *float64 {
		if kind == telemetry.KindDelta {
			return ratio(v[0], v[3])
		}
		return ratio(v[0], v[2])
	}
	var out []MetricSummary
	for k, v := range cur {
		def, ok := telemetry.Metrics[k[0]]
		if !ok {
			continue
		}
		m := MetricSummary{Name: k[0], Dim: k[1], Unit: def.Unit, Kind: def.Kind}
		if def.Kind == telemetry.KindDelta {
			total := v[0]
			m.Total, m.PerSec = &total, mean(def.Kind, v)
		} else {
			top := v[1]
			m.Average, m.Max = mean(def.Kind, v), &top
		}
		if p, ok := prev[k]; ok {
			m.Previous = mean(def.Kind, p)
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name+out[i].Dim < out[j].Name+out[j].Dim })
	return out, nil
}

func (s *Store) overview(o Options, r *Report) (err error) {
	r.Overview, err = s.summaries(o, r, false)
	return err
}

func (s *Store) loadBy(target string, rg Range, event bool) (map[[2]string]float64, float64, error) {
	col := "''"
	if event {
		col = "wait_event"
	}
	rows, err := s.db.Query(`SELECT wait_class, `+col+`, sum(seconds) FROM load WHERE target = ? AND ts >= ? AND ts < ? GROUP BY 1, 2`,
		target, rg.From.Unix(), rg.To.Unix())
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out, total := map[[2]string]float64{}, 0.0
	for rows.Next() {
		var k [2]string
		var v float64
		if err := rows.Scan(&k[0], &k[1], &v); err != nil {
			return nil, 0, err
		}
		out[k] = v
		total += v
	}
	return out, total, rows.Err()
}

func (s *Store) waitRows(o Options, r *Report, event bool) ([]WaitRow, float64, error) {
	cur, total, err := s.loadBy(o.Target, r.Range, event)
	if err != nil {
		return nil, 0, err
	}
	prev := map[[2]string]float64{}
	if r.Previous.Available {
		if prev, _, err = s.loadBy(o.Target, r.Previous.Range, event); err != nil {
			return nil, 0, err
		}
	}
	out := []WaitRow{}
	for k, v := range cur {
		w := WaitRow{Class: k[0], Event: k[1], Seconds: v, AAS: ratio(v, r.Coverage.CoveredSeconds)}
		if total > 0 {
			w.Share = v / total
		}
		if r.Previous.Available {
			w.PreviousAAS = ratio(prev[k], r.Previous.Coverage.CoveredSeconds)
		}
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Seconds != out[j].Seconds {
			return out[i].Seconds > out[j].Seconds
		}
		return out[i].Class+out[i].Event < out[j].Class+out[j].Event
	})
	return out, total, nil
}

func (s *Store) waits(o Options, r *Report) (err error) {
	r.Waits, _, err = s.waitRows(o, r, true)
	return err
}

func (s *Store) load(o Options, r *Report) error {
	classes, total, err := s.waitRows(o, r, false)
	if err != nil {
		return err
	}
	l := &Load{Seconds: total, AAS: ratio(total, r.Coverage.CoveredSeconds), Classes: classes}
	if r.Previous.Available {
		_, prev, err := s.loadBy(o.Target, r.Previous.Range, false)
		if err != nil {
			return err
		}
		l.PreviousAAS = ratio(prev, r.Previous.Coverage.CoveredSeconds)
	}
	// At most ~120 points, in whole multiples of the resolution.
	step := r.ResolutionSeconds
	for _, n := range []int64{1, 5, 10, 30, 60, 180, 360, 720, 1440} {
		if step = r.ResolutionSeconds * n; int64(r.Range.seconds())/step <= 120 {
			break
		}
	}
	origin := r.Range.From.Unix()
	at := map[int64]*LoadBucket{}
	for t := origin; t < r.Range.To.Unix(); t += step {
		at[t] = &LoadBucket{Start: time.Unix(t, 0).UTC(), Seconds: map[string]float64{}}
	}
	rows, err := s.db.Query(`SELECT ?1 + (ts - ?1) / ?2 * ?2, '', sum(covered) FROM coverage WHERE target = ?3 AND ts >= ?1 AND ts < ?4 GROUP BY 1
		UNION ALL SELECT ?1 + (ts - ?1) / ?2 * ?2, wait_class, sum(seconds) FROM load WHERE target = ?3 AND ts >= ?1 AND ts < ?4 GROUP BY 1, 2`,
		origin, step, o.Target, r.Range.To.Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t int64
		var class string
		var v float64
		if err := rows.Scan(&t, &class, &v); err != nil {
			return err
		}
		if b := at[t]; b == nil {
			continue
		} else if class == "" {
			b.CoveredSeconds = v
		} else {
			b.Seconds[class] = v
		}
	}
	for t := origin; t < r.Range.To.Unix(); t += step {
		b := at[t]
		sum := 0.0
		for _, v := range b.Seconds {
			sum += v
		}
		b.AAS = ratio(sum, b.CoveredSeconds)
		l.Buckets = append(l.Buckets, *b)
	}
	r.Load = l
	return rows.Err()
}

var reHousekeeping = regexp.MustCompile(`(?i)^\s*(set|show|reset|begin|start|commit|rollback|abort|end|savepoint|release|discard|deallocate)\b`)

func (s *Store) queryStats(target string, rg Range) (map[string]Query, error) {
	rows, err := s.db.Query(`SELECT query_id, sum(calls), sum(total_ms), sum(rows), sum(hit), sum(read), sum(temp), sum(wal), max(partial)
		FROM queries WHERE target = ? AND ts >= ? AND ts < ? GROUP BY query_id`, target, rg.From.Unix(), rg.To.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Query{}
	for rows.Next() {
		var q Query
		if err := rows.Scan(&q.QueryID, &q.Calls, &q.TotalMS, &q.Rows, &q.SharedHit, &q.SharedRead, &q.TempBlocks, &q.WALBytes, &q.Partial); err != nil {
			return nil, err
		}
		q.MeanMS = ratio(q.TotalMS, float64(q.Calls))
		out[q.QueryID] = q
	}
	return out, rows.Err()
}

func (s *Store) queries(o Options, r *Report) error {
	stats, err := s.queryStats(o.Target, r.Range)
	if err != nil {
		return err
	}
	prev := map[string]Query{}
	if r.Previous.Available {
		if prev, err = s.queryStats(o.Target, r.Previous.Range); err != nil {
			return err
		}
	}
	out := &Queries{StatementsAvailable: len(stats) > 0, Top: []Query{}}
	if !out.StatementsAvailable {
		r.Notes = append(r.Notes, "no pg_stat_statements counters for this range: calls and execution time are unknown, load is sampled")
	}
	rows, err := s.db.Query(`SELECT query_id, wait_class, wait_event, sum(seconds) FROM load WHERE target = ? AND ts >= ? AND ts < ?
		GROUP BY 1, 2, 3 ORDER BY 4 DESC`, o.Target, r.Range.From.Unix(), r.Range.To.Unix())
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, class, event string
		var sec float64
		if err := rows.Scan(&id, &class, &event, &sec); err != nil {
			rows.Close()
			return err
		}
		out.LoadSeconds += sec
		if id == "" {
			out.UnattributedSeconds += sec
			continue
		}
		q := stats[id]
		q.QueryID = id
		if q.LoadSeconds += sec; q.TopWait == "" && class != "none" {
			q.TopWait = class + ":" + strings.TrimPrefix(event, class+":")
		}
		stats[id] = q
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	texts := map[string]string{}
	rows, err = s.db.Query(`SELECT query_id, text FROM query_text WHERE target = ?`, o.Target)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return err
		}
		texts[id] = text
	}
	if err := rows.Err(); err != nil {
		return err
	}

	all := make([]Query, 0, len(stats))
	for id, q := range stats {
		out.TotalMS += q.TotalMS
		q.Text = texts[id]
		// COMMIT is noise until it is where the time goes, waiting for the WAL.
		if !o.All && o.QueryID == "" && reHousekeeping.MatchString(q.Text) && q.LoadSeconds <= 0.01*out.LoadSeconds {
			out.HiddenHousekeeping++
			continue
		}
		if o.QueryID != "" && id != o.QueryID {
			continue
		}
		if out.LoadSeconds > 0 {
			q.LoadShare = q.LoadSeconds / out.LoadSeconds
		}
		if p, ok := prev[id]; ok && p.Calls > 0 {
			q.PreviousMeanMS, q.PreviousCalls = p.MeanMS, &p.Calls
		}
		all = append(all, q)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.LoadSeconds != b.LoadSeconds {
			return a.LoadSeconds > b.LoadSeconds
		}
		if a.TotalMS != b.TotalMS {
			return a.TotalMS > b.TotalMS
		}
		return a.QueryID < b.QueryID
	})
	if len(all) > o.Limit {
		all = all[:o.Limit]
	}
	out.Top = append(out.Top, all...)
	out.RemainderSeconds, out.RemainderMS = out.LoadSeconds-out.UnattributedSeconds, out.TotalMS
	for _, q := range all {
		out.RemainderSeconds -= q.LoadSeconds
		out.RemainderMS -= q.TotalMS
	}
	out.RemainderSeconds, out.RemainderMS = max(0, out.RemainderSeconds), max(0, out.RemainderMS)
	r.Queries = out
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
	l := &Logs{ByCategory: map[string]int64{}, BySeverity: map[string]int64{}, Events: []telemetry.LogEvent{}}
	r.Logs = l
	from, to := r.Range.From.UnixMilli(), r.Range.To.UnixMilli()
	rows, err := s.db.Query(`SELECT category, severity, scope, sum(n) FROM logs WHERE target = ? AND at >= ? AND at < ? GROUP BY 1, 2, 3`, o.Target, from, to)
	if err != nil {
		return err
	}
	for rows.Next() {
		var category, severity, scope string
		var n int64
		if err := rows.Scan(&category, &severity, &scope, &n); err != nil {
			rows.Close()
			return err
		}
		if scope != "database" && !o.Cluster {
			l.ClusterHidden += n
			continue
		}
		if o.Category != "" && category != o.Category {
			continue
		}
		l.Total += n
		l.ByCategory[category] += n
		l.BySeverity[severity] += n
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	l.Events, err = decodeAll[telemetry.LogEvent](s, `SELECT event FROM logs WHERE target = ?1 AND at >= ?2 AND at < ?3
		AND (?4 OR scope = 'database') AND (?5 = '' OR category = ?5) ORDER BY at DESC, event_id LIMIT ?6`,
		o.Target, from, to, o.Cluster, o.Category, o.Limit+1)
	if len(l.Events) > o.Limit {
		l.Events, l.Truncated = l.Events[:o.Limit], true
	}
	return err
}

func (s *Store) plans(o Options, r *Report) error {
	recs, err := decodeAll[telemetry.PlanRecord](s, `SELECT record FROM plans WHERE target = ?1 AND at >= ?2 AND at < ?3
		AND (?4 = '' OR plan_id = ?4) AND (?5 = '' OR query_id = ?5) ORDER BY at DESC LIMIT ?6`,
		o.Target, r.Range.From.UnixMilli(), r.Range.To.UnixMilli(), o.PlanID, o.QueryID, o.Limit)
	r.Plans = []Plan{}
	for _, p := range recs {
		row := Plan{PlanID: p.PlanID, ObservedAt: p.ObservedAt, QueryID: p.QueryID, Linkage: p.Linkage, Source: p.Source,
			Mode: p.Mode, StructureHash: p.StructureHash, DurationMS: p.DurationMS}
		if o.PlanID != "" {
			row.Record = &p
		}
		r.Plans = append(r.Plans, row)
	}
	return err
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
	var kinds int
	if err := s.db.QueryRow(`SELECT count(DISTINCT sample ->> '$.source' || '/' || (sample ->> '$.scope')) FROM hosts WHERE target = ? AND at >= ? AND at < ?`,
		o.Target, r.Range.From.UnixMilli(), r.Range.To.UnixMilli()).Scan(&kinds); err != nil {
		return err
	}
	if kinds > 1 {
		r.Notes = append(r.Notes, "the host source changed during this period; its averages mix both")
	}
	if h.Available = len(h.Metrics) > 0; !h.Available {
		h.Reason = "no host source is mapped to this database for this range; host load is never inferred from sessions"
	}
	return nil
}
