package sampler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	mrand "math/rand/v2"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Cadence is how often each category is collected. Zero turns a category off.
type Cadence struct {
	Activity, Throughput, Statements, Relations, Inspect, Logs, Host time.Duration
}

// Modes are the named cadences. Eco is the default; none is high-frequency.
var Modes = map[string]Cadence{
	"eco": {Activity: 10 * time.Second, Throughput: 30 * time.Second, Statements: time.Minute,
		Relations: 5 * time.Minute, Inspect: 30 * time.Minute, Logs: 10 * time.Second, Host: time.Minute},
	"balanced": {Activity: 5 * time.Second, Throughput: 15 * time.Second, Statements: time.Minute,
		Relations: 5 * time.Minute, Inspect: 20 * time.Minute, Logs: 5 * time.Second, Host: 30 * time.Second},
	"live": {Activity: 2 * time.Second, Throughput: 15 * time.Second, Statements: 30 * time.Second,
		Relations: 5 * time.Minute, Inspect: 10 * time.Minute, Logs: 2 * time.Second, Host: 15 * time.Second},
}

const (
	// QueryLimit bounds every routine statement; fastLimit bounds activity polls.
	QueryLimit = 5 * time.Second
	fastLimit  = 2 * time.Second
	// PoolSize is the most connections routine collection holds. The periodic
	// inspection opens its own for a few seconds.
	PoolSize = 2
	// FlushEvery is the batch length; batches end on whole source-clock minutes.
	FlushEvery = time.Minute

	maxSessions = 100
	maxEdges    = 5000
	lookEdges   = 150 // of one look; a batch of the live mode has 30 looks
	maxLogs     = 5000
	maxPlans    = 50
)

// Envelope is one batch on its way to the sinks.
type Envelope struct {
	*telemetry.Batch
	// LogCursor is where log reading may resume once this batch is durable. It is
	// local bookkeeping and is never part of the document.
	LogCursor string
}

// Sink stores or forwards batches, one at a time and in order.
type Sink interface {
	Write(ctx context.Context, e Envelope) error
}

// LogResult is what one read of an opt-in log source produced, sanitized.
type LogResult struct {
	Events  []telemetry.LogEvent
	Plans   []telemetry.PlanRecord
	Cursor  string
	Dropped int64
	Status  string
	Reason  string
}

// Config wires a Sampler. Connect and Fingerprint are required.
type Config struct {
	Mode        string
	Cadence     Cadence
	CollectorID string
	Connect     func(ctx context.Context) (*conn.Target, error)
	Fingerprint func(t *conn.Target) string
	// Known is the target as an earlier run identified it, so an unreachable
	// source can be reported before the first successful connection.
	Known *telemetry.Target
	// Identified is called once the target is known for certain, before anything
	// is collected; an error stops the run (another collector holds the lock, or
	// this is not the database it used to be).
	Identified func(t telemetry.Target) error
	Inspect    func(ctx context.Context) (json.RawMessage, error)
	Logs       func(ctx context.Context, t *conn.Target) (LogResult, error)
	Host       func(ctx context.Context) (*telemetry.HostSample, error)
	Sinks      []Sink
	// OnStatus is told when a category's health changes, also before the first
	// connection, when there is no batch to carry it. It must not block.
	OnStatus func(telemetry.CollectorStatus)
	// OnBatch is told about every batch after the sinks ran.
	OnBatch func(b *telemetry.Batch, sinkErr error)
	Logf    func(format string, args ...any)
}

type metricKey struct{ name, dim string }

type sessionKey struct {
	pid   int
	start time.Time
}

type stmtText struct {
	text      string
	own, sent bool
	control   bool // BEGIN, COMMIT, SET: PGBot's own only when its role ran it
	final     bool // from pg_stat_statements, not a possibly truncated sample
}

// Sampler collects one target.
type Sampler struct {
	cfg     Config
	fatal   chan error
	sqlTime atomic.Int64 // nanoseconds spent waiting on the source
	ownTx   atomic.Int64 // transactions this collector committed
	slots   chan struct{}
	out     chan Envelope

	connMu sync.RWMutex
	tgt    *conn.Target
	ready  chan struct{} // closed at the first successful connection
	back   chan struct{} // closed and replaced when the source answers again
	down   bool          // the last activity poll failed

	mu        sync.Mutex // everything below
	target    telemetry.Target
	known     bool
	source    time.Time // the source clock when it was last read, and
	syncedAt  time.Time // the local time of that; zero = never read
	epoch     string
	seq       int64
	start     time.Time // of the open batch, source clock
	load      *Load
	stmts     Statements
	lastTP    *throughputRow
	lastOwn   int64
	inspected bool // an inspection ran since the last throughput poll
	metrics   map[metricKey]*telemetry.Metric
	points    []telemetry.Metric
	status    map[string]telemetry.CollectorStatus
	cover     telemetry.Coverage
	sessions  map[sessionKey]telemetry.SessionSample
	edges     []telemetry.BlockEdge
	queries   map[string]*telemetry.QueryDelta
	texts     map[string]*stmtText
	flagged   map[string]stmtText // of the statements poll under way: PGBot's own and control statements
	hidden    bool                // sessions of other roles were hidden from us; until the role may see them
	role      uint32              // the role PGBot logs in with
	hasIDs    bool                // the server computes query ids
	logs      []telemetry.LogEvent
	plans     []telemetry.PlanRecord
	cursor    string
	host      *telemetry.HostSample
	snapshot  json.RawMessage
	lost      int64 // batches no sink accepted since the last one that was
}

// New validates cfg and returns a Sampler.
func New(cfg Config) (*Sampler, error) {
	if cfg.Connect == nil || cfg.Fingerprint == nil || cfg.CollectorID == "" {
		return nil, fmt.Errorf("sampler: Connect, Fingerprint and CollectorID are required")
	}
	if cfg.Cadence.Activity < time.Second {
		return nil, fmt.Errorf("activity interval %s is below the 1s minimum", cfg.Cadence.Activity)
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	s := &Sampler{cfg: cfg, fatal: make(chan error, 1), slots: make(chan struct{}, PoolSize), out: make(chan Envelope, 16),
		ready: make(chan struct{}), back: make(chan struct{}), load: NewLoad(cfg.Cadence.Activity), status: map[string]telemetry.CollectorStatus{},
		texts: map[string]*stmtText{}, epoch: NewID()}
	if cfg.Known != nil {
		s.target, s.known = *cfg.Known, true
	}
	s.resetBatch()
	return s, nil
}

// NewID returns a random 32-digit hex identifier.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails on supported platforms
	return hex.EncodeToString(b)
}

func (s *Sampler) resetBatch() {
	s.metrics = map[metricKey]*telemetry.Metric{}
	s.points = nil
	s.sessions = map[sessionKey]telemetry.SessionSample{}
	s.queries = map[string]*telemetry.QueryDelta{}
	s.cover = telemetry.Coverage{}
	s.edges, s.logs, s.plans, s.host, s.snapshot, s.cursor = nil, nil, nil, nil, nil, ""
}

// Run collects until ctx is done, then flushes what it has. It returns nil on a
// normal stop.
func (s *Sampler) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.start = s.now()
	s.mu.Unlock()

	delivered := make(chan struct{})
	go func() {
		defer close(delivered)
		s.deliver()
	}()

	var wg sync.WaitGroup
	c := s.cfg.Cadence
	for _, t := range []*task{
		{name: "activity", every: c.Activity, limit: fastLimit + connectLimit, run: s.pollActivity, maxEvery: 30 * time.Second},
		{name: "throughput", every: c.Throughput, limit: QueryLimit, run: s.pollThroughput},
		{name: "statements", every: c.Statements, limit: QueryLimit, run: s.pollStatements},
		{name: "relations", every: c.Relations, limit: QueryLimit, run: s.pollRelations},
		{name: "inspect", every: c.Inspect, limit: time.Minute, run: s.pollInspect, off: s.cfg.Inspect == nil, delay: 5 * time.Second},
		{name: "logs", every: c.Logs, limit: QueryLimit, run: s.pollLogs, off: s.cfg.Logs == nil},
		{name: "host", every: c.Host, limit: QueryLimit, run: s.pollHost, off: s.cfg.Host == nil, local: true},
	} {
		if t.off || t.every <= 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.loop(ctx, t)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.flusher(ctx)
	}()

	var err error
	select {
	case <-ctx.Done():
	case err = <-s.fatal:
		cancel()
	}
	wg.Wait()
	s.mu.Lock()
	now := s.now()
	s.roll(now)
	s.load.Break(now)
	s.cut(now)
	s.mu.Unlock()
	close(s.out)
	<-delivered
	s.connMu.Lock()
	if s.tgt != nil {
		s.tgt.Close()
	}
	s.connMu.Unlock()
	return err
}

// now is the source clock: what it last said plus the time passed since. This
// machine's wall clock takes no part, because it can be corrected at any moment.
func (s *Sampler) now() time.Time {
	if s.syncedAt.IsZero() {
		return time.Now().UTC()
	}
	return s.source.Add(time.Since(s.syncedAt)).UTC()
}

// flusher closes batches on time even when nothing is being collected, so an
// outage is reported while it lasts.
func (s *Sampler) flusher(ctx context.Context) {
	for {
		s.mu.Lock()
		now := s.now()
		s.roll(now)
		wait := s.start.Truncate(FlushEvery).Add(FlushEvery).Sub(now)
		s.mu.Unlock()
		// The source clock can be corrected while sleeping, so never sleep long.
		if !sleep(ctx, min(wait+time.Millisecond, 5*time.Second)) {
			return
		}
	}
}

// roll cuts the open batch at every whole minute up to now. After a pause longer
// than a batch (host suspended, clock stepped) the unobserved minutes are
// skipped: no batch at all is what a reader sees as a gap.
func (s *Sampler) roll(now time.Time) {
	if now.Before(s.start.Add(-FlushEvery)) { // the source clock stepped back
		s.load.Break(now)
		s.cut(s.start.Truncate(FlushEvery).Add(FlushEvery))
		s.start = now
		return
	}
	for {
		end := s.start.Truncate(FlushEvery).Add(FlushEvery)
		if now.Before(end) {
			return
		}
		s.cut(end)
		if s.start = end; now.Sub(end) >= FlushEvery {
			s.start = now.Truncate(FlushEvery)
			return
		}
	}
}

// newEpoch ends the counter history at a restart or reset.
func (s *Sampler) newEpoch(at time.Time) {
	s.load.Break(at)
	s.cut(at)
	s.start = at
	s.epoch, s.seq = NewID(), 0
	s.stmts.Forget()
	s.lastTP = nil
	for _, t := range s.texts {
		t.sent = false
	}
}

// cut closes the batch [s.start, end) and queues it. The caller holds s.mu.
func (s *Sampler) cut(end time.Time) {
	wall := end.Sub(s.start).Seconds()
	if wall <= 0 {
		return
	}
	loads, covered := s.load.Cut(end)
	if covered > wall { // the source clock was set back: some of this time was seen twice
		for i := range loads {
			loads[i].Seconds *= wall / covered
		}
		covered = wall
	}
	defer s.resetBatch()
	if !s.known {
		return // the source has never been reached: there is nothing to attribute this to
	}
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, CollectorID: s.cfg.CollectorID, Epoch: s.epoch, Seq: s.seq,
		BatchID: fmt.Sprintf("%s-%d", s.epoch, s.seq), Target: s.target, Mode: s.cfg.Mode, Start: s.start, End: end,
		Load: loads, Blocking: s.edges, Logs: s.logs, Plans: s.plans, Host: s.host, Snapshot: s.snapshot, Coverage: s.cover}
	s.seq++
	b.Coverage.WallSeconds, b.Coverage.CoveredSeconds = wall, covered
	b.Coverage.ExpectedPolls = b.Coverage.Polls + b.Coverage.FailedPolls + b.Coverage.MissedPolls

	byClass := map[string]float64{}
	for _, l := range loads {
		byClass[l.WaitClass] += l.Seconds
	}
	for c, sec := range byClass {
		s.delta("pg_load", c, end, wall, sec)
	}
	s.delta("pg_covered", "", end, wall, covered)
	s.delta("collector_sql_time", "", end, wall, float64(s.sqlTime.Swap(0))/1e6)

	b.Metrics = s.points
	for _, m := range s.metrics {
		b.Metrics = append(b.Metrics, *m)
	}
	sort.SliceStable(b.Metrics, func(i, j int) bool {
		x, y := b.Metrics[i], b.Metrics[j]
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return dimOf(x) < dimOf(y)
	})
	for _, x := range s.sessions {
		b.Sessions = append(b.Sessions, x)
	}
	sort.Slice(b.Sessions, func(i, j int) bool { return b.Sessions[i].XactSeconds > b.Sessions[j].XactSeconds })
	if n := len(b.Sessions); n > maxSessions {
		b.Coverage.DroppedItems += int64(n - maxSessions)
		b.Sessions = b.Sessions[:maxSessions]
	}
	s.attachTexts(b)
	for _, name := range []string{"activity", "throughput", "statements", "relations", "inspect", "logs", "host"} {
		if st, ok := s.status[name]; ok {
			b.Collectors = append(b.Collectors, st)
		}
	}
	b.Coverage.DroppedBatches = s.lost
	select {
	case s.out <- Envelope{Batch: b, LogCursor: s.cursor}:
		s.lost = 0
	default: // the sinks are stuck; collection must not wait for them
		s.lost++
	}
}

// attachTexts turns s.queries into b.Queries and gives each statement its text
// once per epoch, including statements seen only by the activity sampler.
func (s *Sampler) attachTexts(b *telemetry.Batch) {
	counted := map[string]bool{}
	for _, q := range s.queries {
		counted[q.QueryID] = true
	}
	for _, l := range b.Load {
		if t := s.texts[l.QueryID]; l.QueryID != "" && t != nil && !t.sent && !counted[l.QueryID] {
			s.queries[l.QueryID] = &telemetry.QueryDelta{QueryID: l.QueryID, TopLevel: true, Partial: true}
		}
	}
	for _, q := range s.queries {
		b.Queries = append(b.Queries, *q)
	}
	sort.Slice(b.Queries, func(i, j int) bool {
		x, y := b.Queries[i], b.Queries[j]
		if x.TotalMS != y.TotalMS {
			return x.TotalMS > y.TotalMS
		}
		return x.QueryID+x.UserScope < y.QueryID+y.UserScope
	})
	if n := len(b.Queries); n > telemetry.MaxQueries {
		b.Coverage.DroppedItems += int64(n - telemetry.MaxQueries)
		b.Queries = b.Queries[:telemetry.MaxQueries]
	}
	for i := range b.Queries {
		if t := s.texts[b.Queries[i].QueryID]; t != nil && !t.sent && t.text != "" {
			b.Queries[i].Text, t.sent = t.text, true
		}
	}
}

func dimOf(m telemetry.Metric) string {
	for _, v := range m.Dims {
		return v
	}
	return ""
}

// metric builds an observation from the catalog, so kind, unit and dimension key
// cannot disagree with it.
func metric(name, dim string, at time.Time, v float64) telemetry.Metric {
	def := telemetry.Metrics[name]
	m := telemetry.Metric{Name: name, Kind: def.Kind, Unit: def.Unit, At: at, Value: v}
	for k := range def.Dims {
		m.Dims = map[string]string{k: dim}
	}
	return m
}

// gauge keeps the batch's last value; peak keeps its largest.
func (s *Sampler) gauge(name, dim string, at time.Time, v float64) {
	m := metric(name, dim, at, v)
	s.metrics[metricKey{name, dim}] = &m
}

func (s *Sampler) peak(name string, at time.Time, v float64) {
	if m := s.metrics[metricKey{name, ""}]; m == nil || v >= m.Value {
		s.gauge(name, "", at, v)
	}
}

// delta accumulates movement within the batch.
func (s *Sampler) delta(name, dim string, at time.Time, interval, v float64) {
	if interval <= 0 || v < 0 {
		return
	}
	k := metricKey{name, dim}
	if m := s.metrics[k]; m != nil {
		m.Value, m.IntervalSeconds, m.At = m.Value+v, m.IntervalSeconds+interval, at
		return
	}
	m := metric(name, dim, at, v)
	m.IntervalSeconds = interval
	s.metrics[k] = &m
}

func (s *Sampler) deliver() {
	for e := range s.out {
		err := e.Validate()
		if err == nil {
			for _, sink := range s.cfg.Sinks {
				if werr := sink.Write(context.Background(), e); werr != nil && err == nil {
					err = werr
				}
			}
		}
		if err != nil {
			s.cfg.Logf("batch %s not fully delivered: %v", e.BatchID, err)
			s.mu.Lock()
			s.lost++
			s.mu.Unlock()
		}
		if s.cfg.OnBatch != nil {
			s.cfg.OnBatch(e.Batch, err)
		}
	}
}

// task is one collection category. Its loop runs one poll at a time, so polls of
// a category never overlap.
type task struct {
	name     string
	every    time.Duration
	limit    time.Duration
	maxEvery time.Duration
	delay    time.Duration
	run      func(ctx context.Context, every time.Duration) error
	off      bool
	local    bool // does not use a source connection
}

func (s *Sampler) loop(ctx context.Context, t *task) {
	if t.maxEvery == 0 {
		t.maxEvery = max(5*time.Minute, t.every)
	}
	if !sleep(ctx, t.delay+mrand.N(min(t.every/10, time.Second)+1)) {
		return
	}
	if !t.local && t.name != "activity" {
		// The activity poll does the connecting and reports an unreachable source.
		select {
		case <-s.ready:
		case <-ctx.Done():
			return
		}
	}
	mult, calm := 1, 0
	next := time.Now()
	for {
		every := min(t.every*time.Duration(mult), max(t.maxEvery, t.every))
		started := time.Now()
		err := s.poll(ctx, t, every)
		if ctx.Err() != nil {
			return
		}
		took := time.Since(started)

		// Back off when the source fails or when one poll takes a large part of
		// the interval; return to the configured pace after five easy polls.
		overloaded := took > every/2 && t.name != "inspect"
		switch {
		case err != nil || overloaded:
			calm = 0
			if t.every*time.Duration(mult) < t.maxEvery {
				mult *= 2
			}
		case mult > 1:
			if calm++; calm >= 5 || took < every/20 {
				mult, calm = 1, 0
			}
		}
		every = min(t.every*time.Duration(mult), max(t.maxEvery, t.every))
		missed := int64(every/t.every) - 1 // slots given up to backoff
		// ±5% jitter keeps many collectors from polling one server in step.
		next = next.Add(every + mrand.N(every/10+1) - every/20)
		if late := time.Since(next); late > 0 {
			n := int64(late/every) + 1
			missed += n
			next = next.Add(time.Duration(n) * every)
		}
		if missed > 0 {
			s.mu.Lock()
			if t.name == "activity" {
				s.cover.MissedPolls += int(missed)
			}
			s.delta("collector_polls", "missed", s.now(), time.Since(started).Seconds()+0.001, float64(missed))
			s.mu.Unlock()
		}
		s.connMu.RLock()
		back := s.back
		s.connMu.RUnlock()
		if mult == 1 || t.local || t.name == "activity" {
			back = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		case <-back: // the source is reachable again: no reason to sit out a backoff
			mult, next = 1, time.Now()
		}
	}
}

func (s *Sampler) poll(ctx context.Context, t *task, every time.Duration) error {
	if !t.local {
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	started := time.Now()
	pctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	err := t.run(pctx, every)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := "ok"
	if err != nil {
		result = "failed"
		st, reason := classify(err)
		s.setStatus(t.name, st, reason)
	}
	s.delta("collector_polls", result, s.now(), time.Since(started).Seconds()+0.001, 1)
	return err
}

// setStatus records a category's health; the caller holds s.mu.
func (s *Sampler) setStatus(name, status, reason string) {
	if old := s.status[name]; old.Status != status || old.Reason != reason {
		if status != telemetry.StatusOK || old.Status != "" {
			s.cfg.Logf("%s: %s %s", name, status, reason)
		}
		s.status[name] = telemetry.CollectorStatus{Name: name, Status: status, Reason: reason}
		if s.cfg.OnStatus != nil {
			s.cfg.OnStatus(s.status[name])
		}
	}
}

func (s *Sampler) fail(err error) {
	select {
	case s.fatal <- err:
	default:
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
