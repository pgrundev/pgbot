// Package history is the local time series of `pgbot monitor run` and the
// queries over it. It survives restarts, needs no server, and has retention and
// disk limits of its own; the inspect baselines (internal/store) are untouched.
package history

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	_ "modernc.org/sqlite" // database/sql driver
)

//go:embed migrations/*.sql
var migrations embed.FS

// Limits bound what is kept. Minute buckets, sessions and blocking edges live
// for Detail; hourly buckets, logs and plans for Retention.
type Limits struct {
	Detail    time.Duration
	Retention time.Duration
	MaxBytes  int64
}

// DefaultLimits is used where a field is zero.
var DefaultLimits = Limits{Detail: 7 * 24 * time.Hour, Retention: 30 * 24 * time.Hour, MaxBytes: 512 << 20}

const (
	minuteRes = 60
	hourRes   = 3600
)

// Store is one history file.
type Store struct {
	db     *sql.DB
	path   string
	limits Limits
	pruned time.Time
	now    func() time.Time
}

// DefaultPath is $XDG_STATE_HOME/pgbot/history.db, else under ~/.local/state.
func DefaultPath() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "pgbot", "history.db"), nil
}

// Open opens or creates the history at path ("" = DefaultPath).
func Open(path string, l Limits) (*Store, error) {
	if path == "" {
		var err error
		if path, err = DefaultPath(); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Create the file ourselves so that it is never readable by other users.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	// auto_vacuum must be set before the first table exists; it lets pruning
	// give space back without rewriting the file.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=auto_vacuum(2)&_pragma=journal_mode(WAL)&_pragma=journal_size_limit(8388608)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if l.Detail <= 0 {
		l.Detail = DefaultLimits.Detail
	}
	if l.Retention <= 0 {
		l.Retention = DefaultLimits.Retention
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultLimits.MaxBytes
	}
	l.Detail = min(l.Detail, l.Retention)
	s := &Store{db: db, path: path, limits: l, now: time.Now}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		b, err := migrations.ReadFile("migrations/" + e.Name())
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(string(b)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

// Path is the file's location.
func (s *Store) Path() string { return s.path }

// CollectorID is this installation's random name, created on first use.
func (s *Store) CollectorID() (string, error) {
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO meta VALUES ('collector_id', ?)`, sampler.NewID()); err != nil {
		return "", err
	}
	var id string
	return id, s.db.QueryRow(`SELECT value FROM meta WHERE key = 'collector_id'`).Scan(&id)
}

// RememberConnection links a connection key to the target it reached.
func (s *Store) RememberConnection(key, target string) error {
	_, err := s.db.Exec(`INSERT INTO connections VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET target = excluded.target`, key, target)
	return err
}

// ForgetConnection drops that link; what was collected stays.
func (s *Store) ForgetConnection(key string) error {
	_, err := s.db.Exec(`DELETE FROM connections WHERE key = ?`, key)
	return err
}

// KnownTarget returns the target a connection key reached last time, or nil.
func (s *Store) KnownTarget(key string) (*telemetry.Target, error) {
	var raw string
	err := s.db.QueryRow(`SELECT t.identity FROM connections c JOIN targets t ON t.target = c.target WHERE c.key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t telemetry.Target
	return &t, json.Unmarshal([]byte(raw), &t)
}

// LogCursor returns where log reading stopped for a target.
func (s *Store) LogCursor(target string) (string, error) {
	var c string
	err := s.db.QueryRow(`SELECT cursor FROM log_cursors WHERE target = ?`, target).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return c, err
}

// Write stores one batch exactly once: a batch id already present is ignored.
func (s *Store) Write(_ context.Context, e sampler.Envelope) error {
	b := e.Batch
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after Commit
	target := b.Target.Fingerprint
	statuses, err := json.Marshal(b.Collectors)
	if err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO batches VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		b.BatchID, target, b.Epoch, b.Seq, b.Start.UnixMilli(), b.End.UnixMilli(), b.Mode, string(statuses))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	identity, err := json.Marshal(b.Target)
	if err != nil {
		return err
	}
	w := &writer{tx: tx}
	w.exec(`INSERT INTO targets VALUES (?, ?, ?, ?) ON CONFLICT(target) DO UPDATE SET identity = excluded.identity,
		first_at = min(first_at, excluded.first_at), last_at = max(last_at, excluded.last_at)`,
		target, string(identity), b.Start.UnixMilli(), b.End.UnixMilli())
	ts := b.Start.Unix() / minuteRes * minuteRes
	reason := ""
	for _, c := range b.Collectors {
		if c.Name == "activity" && c.Status != telemetry.StatusOK && b.Coverage.CoveredSeconds == 0 {
			reason = strings.TrimSpace(c.Status + ": " + c.Reason)
		}
	}
	c := b.Coverage
	w.exec(sqlAddCoverage, target, minuteRes, ts, c.WallSeconds, c.CoveredSeconds, c.Polls, c.FailedPolls, c.MissedPolls,
		c.DroppedItems+c.DroppedBatches, reason)
	for _, l := range b.Load {
		w.exec(sqlAddLoad, target, minuteRes, ts, l.WaitClass, l.WaitEvent, l.QueryID, l.Seconds, l.Samples)
	}
	for _, q := range b.Queries {
		if q.Calls > 0 {
			w.exec(sqlAddQuery, target, minuteRes, ts, q.QueryID, q.UserScope, q.TopLevel, q.Calls, q.TotalMS, q.Rows,
				q.SharedHit, q.SharedRead, q.TempBlocks, q.WALBytes, q.Partial)
		}
		if q.Text != "" {
			w.exec(`INSERT INTO query_text VALUES (?, ?, ?, ?) ON CONFLICT(target, query_id)
				DO UPDATE SET text = excluded.text, last_ts = excluded.last_ts`, target, q.QueryID, q.Text, ts)
		}
	}
	for _, m := range b.Metrics {
		dim := ""
		for _, v := range m.Dims {
			dim = v
		}
		at := m.At
		if m.Kind == telemetry.KindDelta {
			at = at.Add(-time.Nanosecond) // it covers the time before At, exclusively
		}
		w.exec(sqlAddMetric, target, minuteRes, at.Unix()/minuteRes*minuteRes, m.Name, dim, m.Value, m.Value, 1, m.IntervalSeconds)
	}
	for _, x := range b.Sessions {
		w.json(`INSERT OR REPLACE INTO sessions VALUES (?, ?, ?, ?, ?)`, x, target, x.At.UnixMilli(), x.PID, x.BackendStart.UnixMicro())
	}
	for _, x := range b.Blocking {
		w.json(`INSERT OR REPLACE INTO edges VALUES (?, ?, ?, ?, ?, ?, ?)`, x, target, x.At.UnixMilli(),
			x.WaiterPID, x.WaiterBackendStart.UnixMicro(), x.BlockerPID, x.BlockerBackendStart.UnixMicro())
	}
	w.logs(target, b.Logs)
	w.plans(target, b.Plans)
	if b.Host != nil {
		w.json(`INSERT OR REPLACE INTO hosts VALUES (?, ?, ?)`, b.Host, target, b.Host.At.UnixMilli())
	}
	if e.LogCursor != "" {
		w.exec(`INSERT INTO log_cursors VALUES (?, ?) ON CONFLICT(target) DO UPDATE SET cursor = excluded.cursor`, target, e.LogCursor)
	}
	w.onceOnly(target, ts)
	if w.err != nil {
		return w.err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.now().Sub(s.pruned) >= 30*time.Minute {
		s.pruned = s.now()
		// Not later than the data itself: a wrong clock here must not expire it.
		return s.prune(earlier(s.now(), b.End))
	}
	return nil
}

// ImportLogs stores events and plans read from a file, outside any batch. It
// returns how many were new.
func (s *Store) ImportLogs(target telemetry.Target, events []telemetry.LogEvent, plans []telemetry.PlanRecord) (newEvents, newPlans int64, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after Commit
	w := &writer{tx: tx}
	newEvents = w.logs(target.Fingerprint, events)
	newPlans = w.plans(target.Fingerprint, plans)
	if w.err != nil {
		return 0, 0, w.err
	}
	return newEvents, newPlans, tx.Commit()
}

const (
	sqlAddCoverage = `INSERT INTO coverage (target, res, ts, wall, covered, polls, failed, missed, dropped, reason) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET wall = wall + excluded.wall, covered = covered + excluded.covered, polls = polls + excluded.polls,
		failed = failed + excluded.failed, missed = missed + excluded.missed, dropped = dropped + excluded.dropped,
		reason = CASE WHEN excluded.reason <> '' THEN excluded.reason ELSE reason END`
	sqlAddLoad = `INSERT INTO load (target, res, ts, wait_class, wait_event, query_id, seconds, samples) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET seconds = seconds + excluded.seconds, samples = samples + excluded.samples`
	sqlAddQuery = `INSERT INTO queries (target, res, ts, query_id, user_scope, top_level, calls, total_ms, rows, hit, read, temp, wal, partial)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET calls = calls + excluded.calls, total_ms = total_ms + excluded.total_ms, rows = rows + excluded.rows,
		hit = hit + excluded.hit, read = read + excluded.read, temp = temp + excluded.temp, wal = wal + excluded.wal, partial = max(partial, excluded.partial)`
	sqlAddMetric = `INSERT INTO metrics (target, res, ts, name, dim, sum, max, n, interval_s) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET sum = sum + excluded.sum, max = max(max, excluded.max), n = n + excluded.n, interval_s = interval_s + excluded.interval_s`
)

// writer runs statements until one fails.
type writer struct {
	tx  *sql.Tx
	err error
}

func (w *writer) exec(q string, args ...any) (changed int64) {
	if w.err != nil {
		return 0
	}
	var r sql.Result
	if r, w.err = w.tx.Exec(q, args...); w.err == nil {
		changed, w.err = r.RowsAffected()
	}
	return changed
}

// onceOnly keeps a minute at 60 seconds. It can have been observed twice, when the
// source clock was set back; load and coverage then become the average of both, or
// the surplus would hide minutes that nobody watched.
func (w *writer) onceOnly(target string, ts int64) {
	if w.err != nil {
		return
	}
	var covered float64
	if w.err = w.tx.QueryRow(`SELECT covered FROM coverage WHERE target = ? AND res = ? AND ts = ?`, target, minuteRes, ts).Scan(&covered); w.err != nil || covered <= minuteRes+0.5 {
		return
	}
	f := minuteRes / covered
	w.exec(`UPDATE coverage SET covered = ?4, wall = min(wall, ?4) WHERE target = ?1 AND res = ?2 AND ts = ?3`, target, minuteRes, ts, float64(minuteRes))
	w.exec(`UPDATE load SET seconds = seconds * ?4 WHERE target = ?1 AND res = ?2 AND ts = ?3`, target, minuteRes, ts, f)
	w.exec(`UPDATE metrics SET sum = sum * ?4 WHERE target = ?1 AND res = ?2 AND ts = ?3 AND name IN ('pg_load', 'pg_covered')`, target, minuteRes, ts, f)
}

// json appends v, encoded, as the last argument.
func (w *writer) json(q string, v any, args ...any) int64 {
	raw, err := json.Marshal(v)
	if err != nil {
		if w.err == nil {
			w.err = err
		}
		return 0
	}
	return w.exec(q, append(args, string(raw))...)
}

func (w *writer) logs(target string, events []telemetry.LogEvent) (n int64) {
	for _, l := range events {
		n += w.json(`INSERT OR IGNORE INTO logs VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, l,
			target, l.EventID, l.At.UnixMilli(), l.Category, l.Severity, l.Scope, l.QueryID, max(1, l.Count))
	}
	return n
}

func (w *writer) plans(target string, plans []telemetry.PlanRecord) (n int64) {
	for _, p := range plans {
		n += w.json(`INSERT OR IGNORE INTO plans VALUES (?, ?, ?, ?, ?, ?)`, p,
			target, p.PlanID, p.ObservedAt.UnixMilli(), p.QueryID, p.StructureHash)
	}
	return n
}

// Prune folds old minutes into hours, deletes what is past retention, and keeps
// the file within its size limit by dropping the oldest data first.
func (s *Store) Prune() error { return s.prune(s.now()) }

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (s *Store) prune(now time.Time) error {
	if err := s.expire(now.Add(-s.limits.Detail), now.Add(-s.limits.Retention)); err != nil {
		return err
	}
	// Over the disk limit: shorten both horizons until it fits, never touching
	// the most recent hour.
	for detail, keep := s.limits.Detail, s.limits.Retention; ; {
		used, err := s.usedBytes()
		if err != nil || used <= s.limits.MaxBytes {
			break
		}
		if detail > time.Hour {
			detail = max(time.Hour, detail*3/4)
		} else if keep > time.Hour {
			keep = max(time.Hour, keep*3/4)
		} else {
			break
		}
		if err := s.expire(now.Add(-detail), now.Add(-keep)); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`PRAGMA incremental_vacuum`)
	return err
}

// expire folds minutes before detail and deletes everything before keep.
func (s *Store) expire(detail, keep time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after Commit
	w := &writer{tx: tx}
	d := detail.Unix() / hourRes * hourRes // whole hours only: never half a bucket
	k := keep.Unix() / hourRes * hourRes
	const hour = `ts / 3600 * 3600`
	w.exec(strings.Replace(sqlAddCoverage, `VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		`SELECT target, 3600, `+hour+`, sum(wall), sum(covered), sum(polls), sum(failed), sum(missed), sum(dropped), max(reason)
		 FROM coverage WHERE res = 60 AND ts < ? GROUP BY target, `+hour, 1), d)
	w.exec(strings.Replace(sqlAddLoad, `VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		`SELECT target, 3600, `+hour+`, wait_class, wait_event, query_id, sum(seconds), sum(samples)
		 FROM load WHERE res = 60 AND ts < ? GROUP BY target, `+hour+`, wait_class, wait_event, query_id`, 1), d)
	w.exec(strings.Replace(sqlAddQuery, `VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		`SELECT target, 3600, `+hour+`, query_id, user_scope, top_level, sum(calls), sum(total_ms), sum(rows), sum(hit), sum(read), sum(temp), sum(wal), max(partial)
		 FROM queries WHERE res = 60 AND ts < ? GROUP BY target, `+hour+`, query_id, user_scope, top_level`, 1), d)
	w.exec(strings.Replace(sqlAddMetric, `VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		`SELECT target, 3600, `+hour+`, name, dim, sum(sum), max(max), sum(n), sum(interval_s)
		 FROM metrics WHERE res = 60 AND ts < ? GROUP BY target, `+hour+`, name, dim`, 1), d)
	for _, table := range []string{"coverage", "load", "queries", "metrics"} {
		w.exec(`DELETE FROM `+table+` WHERE res = 60 AND ts < ? OR ts < ?`, d, k)
	}
	for _, table := range []string{"sessions", "edges", "hosts"} {
		w.exec(`DELETE FROM `+table+` WHERE at < ?`, d*1000)
	}
	for _, table := range []string{"logs", "plans", "fix_indexes"} {
		w.exec(`DELETE FROM `+table+` WHERE at < ?`, k*1000)
	}
	w.exec(`DELETE FROM batches WHERE end_at < ?`, d*1000)
	w.exec(`DELETE FROM incidents WHERE seen_at < ?`, k*1000)
	for _, table := range []string{"incident_state", "incident_baselines"} { // of a database nobody collects any more
		w.exec(`DELETE FROM `+table+` WHERE target IN (SELECT target FROM targets WHERE last_at < ?)`, k*1000)
	}
	w.exec(`DELETE FROM query_text WHERE (target, query_id) NOT IN (SELECT target, query_id FROM load UNION SELECT target, query_id FROM queries)`)
	if w.err != nil {
		return w.err
	}
	return tx.Commit()
}

// usedBytes is the space holding data; freed pages do not count.
func (s *Store) usedBytes() (int64, error) {
	var pages, free, size int64
	for q, v := range map[string]*int64{"page_count": &pages, "freelist_count": &free, "page_size": &size} {
		if err := s.db.QueryRow(`PRAGMA ` + q).Scan(v); err != nil {
			return 0, err
		}
	}
	return (pages - free) * size, nil
}
