package sampler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pggo"
)

// connectLimit bounds one connection attempt.
const connectLimit = 10 * time.Second

// ErrTargetChanged stops the collector: the address now leads to another database.
var ErrTargetChanged = errors.New("the connection now reaches a different database than the one being monitored")

// ask runs one fixed statement and accounts for its cost.
func ask[T any](ctx context.Context, s *Sampler, t *conn.Target, sql string, args ...any) ([]T, error) {
	started := time.Now()
	rows, err := query[T](ctx, t, sql, args...)
	s.sqlTime.Add(int64(time.Since(started)))
	if err == nil {
		s.ownTx.Add(1)
	}
	return rows, err
}

func askOne[T any](ctx context.Context, s *Sampler, t *conn.Target, sql string, args ...any) (T, error) {
	rows, err := ask[T](ctx, s, t, sql, args...)
	if err == nil && len(rows) != 1 {
		err = fmt.Errorf("expected one row, got %d", len(rows))
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return rows[0], nil
}

func (s *Sampler) conn() (*conn.Target, error) {
	s.connMu.RLock()
	defer s.connMu.RUnlock()
	if s.tgt == nil {
		return nil, errNotConnected
	}
	return s.tgt, nil
}

// connect opens the target, or replaces it after a restart (its version, role in
// replication and extensions may have changed). Only the activity poll calls it.
func (s *Sampler) connect(ctx context.Context) (*conn.Target, error) {
	ctx, cancel := context.WithTimeout(ctx, connectLimit)
	defer cancel()
	t, err := s.cfg.Connect(ctx)
	if err != nil {
		return nil, err
	}
	t.Warm(ctx)
	id := telemetry.Target{Fingerprint: s.cfg.Fingerprint(t), Database: t.Caps.Database, VersionNum: t.Caps.VersionNum,
		InRecovery: t.Caps.InRecovery, Provider: string(t.Caps.Provider)}
	s.mu.Lock()
	changed := s.known && s.target.Fingerprint != id.Fingerprint
	s.mu.Unlock()
	if changed {
		err = ErrTargetChanged
	} else if s.cfg.Identified != nil {
		err = s.cfg.Identified(id)
	}
	if err != nil {
		t.Close()
		s.fail(err)
		return nil, err
	}
	s.mu.Lock()
	s.target, s.known = id, true
	s.mu.Unlock()
	s.connMu.Lock()
	old := s.tgt
	s.tgt = t
	if old == nil {
		close(s.ready)
	}
	s.connMu.Unlock()
	if old != nil {
		old.Close()
	}
	return t, nil
}

func (s *Sampler) pollActivity(ctx context.Context, every time.Duration) error {
	err := s.activity(ctx, every)
	s.connMu.Lock()
	if err == nil && s.down { // tell the other categories to stop waiting
		close(s.back)
		s.back = make(chan struct{})
	}
	s.down = err != nil
	s.connMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		now := s.now()
		s.roll(now)
		s.load.Break(now)
		s.cover.FailedPolls++
		if st, _ := classify(err); st == telemetry.StatusUnreachable {
			s.gauge("pg_up", "", now, 0)
		}
	}
	return err
}

func (s *Sampler) activity(ctx context.Context, every time.Duration) error {
	t, err := s.conn()
	if err != nil {
		if t, err = s.connect(ctx); err != nil {
			return err
		}
	}
	qctx, cancel := context.WithTimeout(ctx, fastLimit)
	rows, err := ask[activityRow](qctx, s, t, activitySQL(t))
	cancel()
	if st, _ := classify(err); st == telemetry.StatusUnreachable {
		// The pooled connection may simply be stale after a restart: one retry.
		qctx, cancel = context.WithTimeout(ctx, fastLimit)
		rows, err = ask[activityRow](qctx, s, t, activitySQL(t))
		cancel()
	}
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("activity query returned no rows")
	}
	h := rows[0]
	if !h.Started.Equal(t.Caps.StartedAt) || h.InRecovery != t.Caps.InRecovery {
		s.mu.Lock()
		s.setClock(h.At)
		s.roll(h.At)
		s.newEpoch(h.At)
		s.mu.Unlock()
		if t, err = s.connect(ctx); err != nil {
			return err
		}
	}

	var blocked []blockingRow
	var blockErr error
	for _, r := range rows {
		if r.WaitType == "Lock" {
			qctx, cancel := context.WithTimeout(ctx, fastLimit)
			blocked, blockErr = ask[blockingRow](qctx, s, t, blockingSQL(t))
			cancel()
			break
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.setClock(h.At)
	s.roll(h.At)
	s.cover.Polls++
	s.gauge("pg_up", "", h.At, 1)
	s.gauge("pg_connections_used", "", h.At, float64(h.Used))
	s.gauge("pg_connections_max", "", h.At, float64(h.MaxConnections))
	s.gauge("pg_connections_usable", "", h.At, float64(h.MaxConnections-h.Reserved))
	const hidden = "other roles' sessions are hidden; grant pg_monitor"
	s.hidden = h.Masked > 0 || (s.hidden && !h.SeesAll)
	if h.Masked > 0 {
		// Other roles' sessions are hidden: load, states and waits are unknown,
		// which must not be recorded as an idle database.
		s.load.Break(h.At)
		s.setStatus("activity", telemetry.StatusDenied, hidden)
		return nil
	}
	if s.hidden {
		// Nobody else is connected right now, so this sample is complete. The
		// problem is not solved by that.
		s.setStatus("activity", telemetry.StatusDenied, hidden)
	} else if blockErr != nil {
		st, reason := classify(blockErr)
		s.setStatus("activity", st, "lock graph: "+reason)
	} else {
		s.setStatus("activity", telemetry.StatusOK, "")
	}
	for state, n := range map[string]int{"active": h.Active, "idle": h.Idle, "idle_in_transaction": h.IdleXact,
		"idle_in_transaction_aborted": h.IdleAborted, "other": h.Other} {
		s.gauge("pg_sessions", state, h.At, float64(n))
	}

	leader := map[int]string{}
	for _, r := range rows {
		if r.PID != 0 && r.LeaderPID == 0 && r.active() {
			leader[r.PID] = s.queryID(r)
		}
	}
	var procs []Proc
	waiting, longest, idleLongest := 0, 0.0, 0.0
	for _, r := range rows {
		if r.PID == 0 {
			continue
		}
		class, event := WaitClass(r.WaitType, r.WaitEvent)
		qid := ""
		if r.active() {
			// A parallel worker is a process of its own, working for its leader's
			// statement.
			if id, ok := leader[r.LeaderPID]; ok && r.LeaderPID != 0 {
				qid = id
			} else {
				qid = s.queryID(r)
			}
			procs = append(procs, Proc{Class: class, Event: event, QueryID: qid})
			if r.WaitType != "" {
				waiting++
			}
		}
		if r.LeaderPID != 0 {
			continue
		}
		kind := ""
		if r.BackendType != "client backend" {
			kind = workerKind(r.BackendType)
		} else { // a long vacuum is no forgotten transaction
			longest = max(longest, r.XactS)
		}
		idle := strings.HasPrefix(r.State, "idle in transaction")
		if idle {
			idleLongest = max(idleLongest, r.StateS)
		}
		if r.XactS >= 60 || idle && r.StateS >= 10 || r.WaitType == "Lock" {
			s.session(r.PID, r.BackendStart, telemetry.SessionSample{At: r.At, State: r.State, WaitClass: class, WaitEvent: event,
				XactSeconds: r.XactS, QuerySeconds: r.QueryS, QueryID: s.queryID(r), QueryText: clip(conn.ScrubStatement(r.Query), 500), BackendType: kind})
		}
	}
	s.gauge("pg_sessions_waiting", "", h.At, float64(waiting))
	s.peak("pg_longest_transaction", h.At, longest)
	s.peak("pg_longest_idle_in_transaction", h.At, idleLongest)
	s.load.SetNominal(h.At, every)
	s.load.Observe(h.At, procs)
	if blockErr == nil {
		s.blocking(blocked, h.At)
	}
	return nil
}

// setClock follows the source's clock. The estimate is late by the network delay.
func (s *Sampler) setClock(at time.Time) {
	first := s.syncedAt.IsZero()
	if s.source, s.syncedAt = at, time.Now(); first {
		if d := time.Until(at).Abs(); d > 2*time.Second || s.cover.FailedPolls == 0 {
			s.start = at // the open batch was started on the local clock
		}
	}
}

// session keeps the newest sample of a session. pg_stat_activity shows the last
// statement sent; that is not proof of which statement took a lock.
func (s *Sampler) session(pid int, start *time.Time, x telemetry.SessionSample) {
	if start == nil {
		return
	}
	x.PID, x.BackendStart = pid, *start
	s.sessions[sessionKey{pid, *start}] = x
}

func (s *Sampler) blocking(rows []blockingRow, at time.Time) {
	waiters := map[int]bool{}
	for _, r := range rows {
		waiters[r.WaiterPID] = true
	}
	if len(rows) > lookEdges {
		rows = blockingTree(rows)
	}
	if len(s.edges)+len(rows) > maxEdges { // half a look would show waiters as root blockers
		s.cover.DroppedItems += int64(len(rows))
		rows = nil
	}
	for _, r := range rows {
		e := telemetry.BlockEdge{At: r.At, WaiterPID: r.WaiterPID, WaiterBackendStart: r.WaiterStart, BlockerPID: r.BlockerPID,
			ForeignBlocker: r.Foreign, WaitSeconds: r.WaitS, LockType: r.LockType}
		if r.BlockerStart != nil {
			e.BlockerBackendStart = *r.BlockerStart
		}
		s.edges = append(s.edges, e)
		if !r.Foreign && r.State != nil {
			x := telemetry.SessionSample{At: r.At, State: *r.State, XactSeconds: deref(r.XactS), QuerySeconds: deref(r.QueryS)}
			if r.QueryID != nil && *r.QueryID != 0 {
				x.QueryID = strconv.FormatInt(*r.QueryID, 10)
			}
			if r.Query != nil {
				x.QueryText = clip(conn.ScrubStatement(*r.Query), 500)
			}
			if old, ok := s.sessions[sessionKey{r.BlockerPID, e.BlockerBackendStart}]; ok {
				x.WaitClass, x.WaitEvent = old.WaitClass, old.WaitEvent
			}
			s.session(r.BlockerPID, r.BlockerStart, x)
		}
	}
	s.peak("pg_blocked_sessions", at, float64(len(waiters)))
}

// blockingTree leaves out the pairs that say nothing new: every waiter stays, with a
// shortest way to each root blocker it waits for.
func blockingTree(rows []blockingRow) []blockingRow {
	behind := map[int][]int{} // blocker → rows
	waits := map[int]bool{}
	for i, r := range rows {
		behind[r.BlockerPID] = append(behind[r.BlockerPID], i)
		waits[r.WaiterPID] = true
	}
	keep, reached := make([]bool, len(rows)), map[int]bool{}
	for _, r := range rows {
		root := r.BlockerPID
		if waits[root] || behind[root] == nil {
			continue
		}
		seen := map[int]bool{root: true}
		for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
			for _, i := range behind[queue[0]] {
				if w := rows[i].WaiterPID; !seen[w] {
					seen[w], reached[w], keep[i] = true, true, true
					queue = append(queue, w)
				}
			}
		}
		behind[root] = nil // done
	}
	var out []blockingRow
	for i, r := range rows {
		if !keep[i] && !reached[r.WaiterPID] { // a circle has no root: one blocker each shows it
			keep[i], reached[r.WaiterPID] = true, true
		}
		if keep[i] {
			out = append(out, r)
		}
	}
	return out
}

func deref(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

// queryID names the statement of a session and remembers its text. Without
// compute_query_id the server reports none, so the scrubbed text is hashed: that
// groups repeated statements but does not match pg_stat_statements.
func (s *Sampler) queryID(r activityRow) string {
	id := strconv.FormatInt(r.QueryID, 10)
	if r.QueryID != 0 {
		s.hasIDs = true
		if s.texts[id] != nil {
			return id
		}
	} else if s.hasIDs && r.BackendType == "client backend" {
		return "" // this server names statements, and has not named this one yet
	}
	text := strings.Join(strings.Fields(conn.ScrubStatement(r.Query)), " ")
	if text == "" {
		if r.QueryID == 0 {
			return ""
		}
		return id
	}
	if r.QueryID == 0 {
		id = fmt.Sprintf("t:%x", sha256.Sum256([]byte(text)))[:14]
	}
	s.remember(id, stmtText{text: clip(text, telemetry.MaxTextBytes)})
	return id
}

func (s *Sampler) remember(id string, t stmtText) {
	if old := s.texts[id]; old != nil && (old.final || !t.final) {
		return
	}
	if len(s.texts) >= 20000 { // statement churn must not grow memory forever
		s.texts = map[string]*stmtText{}
	}
	s.texts[id] = &t
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n-3], "") + "…"
}

func (s *Sampler) pollThroughput(ctx context.Context, every time.Duration) error {
	t, err := s.conn()
	if err != nil {
		return err
	}
	own := s.ownTx.Load()
	r, err := askOne[throughputRow](ctx, s, t, throughputSQL(t.Caps))
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roll(r.At)
	s.setStatus("throughput", telemetry.StatusOK, "")
	p, prevOwn := s.lastTP, s.lastOwn
	if p != nil && p.Started.Equal(r.Started) && !sameTime(p.StatsReset, r.StatsReset) {
		s.newEpoch(r.At) // also forgets lastTP
		p = nil
	}
	inspected := s.inspected
	s.lastTP, s.lastOwn, s.inspected = &r, own, false

	s.gauge("pg_replication_lag", "", r.At, max(0, r.ReplicaLag))
	s.gauge("pg_replicas", "", r.At, float64(r.Replicas))
	if r.Slots > 0 {
		s.gauge("pg_slot_retained_wal", "true", r.At, max(0, r.SlotActive))
		s.gauge("pg_slot_retained_wal", "false", r.At, max(0, r.SlotInactive))
	}
	if p == nil || !p.Started.Equal(r.Started) || p.Standby != r.Standby {
		return nil
	}
	iv := r.At.Sub(p.At).Seconds()
	if iv <= 0 || iv > (every*5/2).Seconds() {
		return nil // a gap: the movement cannot be placed in time
	}
	// PGBot's own commits are not the application's. An inspection commits dozens
	// of its own transactions uncounted here, so commits are unknown across one.
	if !inspected {
		s.delta("pg_commits", "", r.At, iv, max(0, float64(r.Commits-p.Commits-(own-prevOwn))))
	}
	for name, d := range map[string]int64{
		"pg_rollbacks": r.Rollbacks - p.Rollbacks, "pg_blocks_hit": r.Hit - p.Hit, "pg_blocks_read": r.Read - p.Read,
		"pg_temp_bytes": r.TempBytes - p.TempBytes, "pg_temp_files": r.TempFiles - p.TempFiles, "pg_deadlocks": r.Deadlocks - p.Deadlocks,
	} {
		s.delta(name, "", r.At, iv, float64(d))
	}
	if !r.Standby {
		s.delta("pg_wal_bytes", "", r.At, iv, r.WALPos-p.WALPos)
	}
	s.delta("pg_checkpoints", "timed", r.At, iv, float64(r.CkptTimed-p.CkptTimed))
	s.delta("pg_checkpoints", "requested", r.At, iv, float64(r.CkptRequested-p.CkptRequested))
	if sameTime(p.ArchiveReset, r.ArchiveReset) {
		s.delta("pg_archive_failures", "", r.At, iv, float64(r.ArchiveFailed-p.ArchiveFailed))
	}
	return nil
}

func (s *Sampler) pollRelations(ctx context.Context, _ time.Duration) error {
	t, err := s.conn()
	if err != nil {
		return err
	}
	r, err := askOne[relationsRow](ctx, s, t, sqlRelations)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roll(r.At)
	s.setStatus("relations", telemetry.StatusOK, "")
	for name, v := range map[string]float64{"pg_database_size": r.Size, "pg_xid_age": r.XIDAge, "pg_mxid_age": r.MXIDAge,
		"pg_dead_tuples": r.Dead, "pg_live_tuples": r.Live} {
		s.gauge(name, "", r.At, max(0, v))
	}
	return nil
}

func (s *Sampler) pollStatements(ctx context.Context, every time.Duration) error {
	t, err := s.conn()
	if err != nil {
		return err
	}
	unavailable := func(status, reason string) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.setStatus("statements", status, reason)
		return nil
	}
	if !t.Caps.HasStatStatements {
		return unavailable(telemetry.StatusUnsupported, "pg_stat_statements is not installed in this database; statements are only sampled")
	}
	rows, err := ask[statementRow](ctx, s, t, statementsSQL(t.Caps))
	if err != nil {
		var pg *pggo.PgError
		if errors.As(err, &pg) && pg.Code == "55000" {
			return unavailable(telemetry.StatusUnsupported, "pg_stat_statements is not in shared_preload_libraries")
		}
		return err
	}
	snap := StmtSnapshot{At: time.Now(), Started: t.Caps.StartedAt, Entries: make(map[StmtKey]StmtCounters, len(rows))}
	if t.Caps.VersionNum >= 140000 {
		type info struct {
			Reset *time.Time `db:"stats_reset"`
		}
		i, err := askOne[info](ctx, s, t, "SELECT stats_reset FROM "+t.Caps.Pgss("pg_stat_statements_info"))
		if err != nil {
			return err
		}
		snap.Reset = i.Reset
	}
	for _, r := range rows {
		snap.At = r.At
		snap.Entries[StmtKey{r.DBID, r.UserID, r.TopLevel, r.QueryID}] = StmtCounters{Calls: r.Calls, Rows: r.Rows, Hit: r.Hit,
			Read: r.Read, Temp: r.Temp, TotalMS: r.TotalMS, WAL: r.WAL, Since: r.Since}
	}

	s.mu.Lock()
	s.roll(snap.At)
	if p := s.stmts.prev; p != nil && !sameTime(p.Reset, snap.Reset) {
		s.newEpoch(snap.At)
	}
	deltas, interval, ok := s.stmts.Advance(snap, every*5/2)
	unknown := s.unknownStatements(deltas)
	s.setStatus("statements", telemetry.StatusOK, "")
	s.mu.Unlock()
	if !ok {
		return nil
	}
	var texts []statementText
	if len(unknown) > 0 {
		if texts, err = ask[statementText](ctx, s, t, fmt.Sprintf(sqlStatementText, t.Caps.Pgss("pg_stat_statements")), int64Array(unknown)); err != nil {
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.addStatements(snap.At, interval, deltas, texts)
	return nil
}

// unknownStatements lists the statements whose text was not fetched yet, and
// remembers for addStatements which of the others not to count: the text map can
// be emptied in between.
func (s *Sampler) unknownStatements(deltas []StmtDelta) (unknown []int64) {
	seen := map[int64]bool{}
	s.flagged = map[string]stmtText{}
	for _, d := range deltas {
		id := strconv.FormatInt(d.Key.QueryID, 10)
		if t := s.texts[id]; t != nil && t.final {
			if t.own || t.control {
				s.flagged[id] = *t
			}
		} else if !seen[d.Key.QueryID] {
			seen[d.Key.QueryID] = true
			unknown = append(unknown, d.Key.QueryID)
		}
	}
	return unknown
}

// addStatements counts what other sessions ran.
func (s *Sampler) addStatements(at time.Time, interval time.Duration, deltas []StmtDelta, texts []statementText) {
	for _, x := range texts {
		text := clip(strings.TrimSpace(conn.ScrubStatement(x.Query)), telemetry.MaxTextBytes)
		id, st := strconv.FormatInt(x.QueryID, 10), stmtText{text: text, own: x.Own, control: x.Control, final: true}
		if s.remember(id, st); st.own || st.control {
			s.flagged[id] = st
		}
		s.role = x.Role
	}
	iv := interval.Seconds()
	var calls, ms float64
	for _, d := range deltas {
		id := strconv.FormatInt(d.Key.QueryID, 10)
		if t := s.flagged[id]; t.own || t.control && d.Key.UserID == s.role {
			continue
		}
		calls, ms = calls+float64(d.Calls), ms+d.TotalMS
		q := telemetry.QueryDelta{QueryID: id, UserScope: s.userScope(d.Key.UserID), TopLevel: d.Key.TopLevel, Calls: d.Calls,
			TotalMS: d.TotalMS, Rows: d.Rows, SharedHit: d.Hit, SharedRead: d.Read, TempBlocks: d.Temp, WALBytes: int64(d.WAL), Partial: d.Partial}
		k := id + "/" + q.UserScope + "/" + strconv.FormatBool(q.TopLevel)
		if old := s.queries[k]; old != nil {
			q.Calls, q.TotalMS, q.Rows = q.Calls+old.Calls, q.TotalMS+old.TotalMS, q.Rows+old.Rows
			q.SharedHit, q.SharedRead = q.SharedHit+old.SharedHit, q.SharedRead+old.SharedRead
			q.TempBlocks, q.WALBytes, q.Partial = q.TempBlocks+old.TempBlocks, q.WALBytes+old.WALBytes, q.Partial || old.Partial
		}
		s.queries[k] = &q
	}
	s.delta("pg_statement_calls", "", at, iv, calls)
	s.delta("pg_statement_time", "", at, iv, ms)
}

// userScope tells roles apart without naming them.
func (s *Sampler) userScope(id uint32) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s|%d", s.target.Fingerprint, id)))[:8]
}

func (s *Sampler) pollInspect(ctx context.Context, _ time.Duration) error {
	if _, err := s.conn(); err != nil {
		return err
	}
	mark := func() {
		s.mu.Lock()
		s.inspected = true
		s.mu.Unlock()
	}
	mark()
	defer mark() // also after it: the poll in between cleared the flag
	snap, err := s.cfg.Inspect(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roll(s.now())
	s.setStatus("inspect", telemetry.StatusOK, "")
	s.snapshot = snap
	return nil
}

func (s *Sampler) pollLogs(ctx context.Context, _ time.Duration) error {
	t, err := s.conn()
	if err != nil {
		return err
	}
	r, err := s.cfg.Logs(ctx, t)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roll(s.now())
	s.setStatus("logs", r.Status, r.Reason)
	s.cover.DroppedItems += r.Dropped
	if over := len(s.logs) + len(r.Events) - maxLogs; over > 0 {
		s.cover.DroppedItems += int64(min(over, len(r.Events)))
		r.Events = r.Events[:max(0, len(r.Events)-over)]
	}
	if over := len(s.plans) + len(r.Plans) - maxPlans; over > 0 {
		s.cover.DroppedItems += int64(min(over, len(r.Plans)))
		r.Plans = r.Plans[:max(0, len(r.Plans)-over)]
	}
	s.logs, s.plans = append(s.logs, r.Events...), append(s.plans, r.Plans...)
	if r.Cursor != "" {
		s.cursor = r.Cursor
	}
	return nil
}

func (s *Sampler) pollHost(ctx context.Context, _ time.Duration) error {
	h, err := s.cfg.Host(ctx)
	if err != nil {
		return err
	}
	if h == nil { // the first look only sets the counters' base
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roll(s.now())
	s.setStatus("host", telemetry.StatusOK, "")
	s.host = h
	at := h.At
	for name, v := range map[string]*float64{"host_cpu_busy": h.CPUBusyRatio, "host_cpu_iowait": h.CPUIOWaitRatio,
		"host_memory_total": h.MemTotalBytes, "host_memory_available": h.MemAvailBytes, "host_swap_used": h.SwapUsedBytes} {
		if v != nil {
			s.points = append(s.points, metric(name, "", at, *v))
		}
	}
	for _, d := range h.Disks {
		s.points = append(s.points, metric("host_disk_read", d.Device, at, d.ReadBytesPerS), metric("host_disk_write", d.Device, at, d.WriteBytesPerS),
			metric("host_disk_read_ops", d.Device, at, d.ReadsPerS), metric("host_disk_write_ops", d.Device, at, d.WritesPerS))
	}
	for _, f := range h.Filesystems {
		s.points = append(s.points, metric("host_fs_total", f.Name, at, f.TotalBytes), metric("host_fs_available", f.Name, at, f.AvailBytes))
	}
	return nil
}

// workerKind names a process that is no client. An extension can give its worker
// any text as a type, so only PostgreSQL's own words are repeated.
func workerKind(t string) string {
	switch t {
	case "", "autovacuum worker", "parallel worker", "logical replication worker", "logical replication apply worker":
		return t
	}
	return "background worker"
}
