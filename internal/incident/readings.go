package incident

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// reading is what a batch says about one rule and group. Where it says nothing
// there is no reading, so a missing sample stays unknown and never becomes "fine".
type reading struct {
	id
	// The value over the batch lay between low and high. A breach needs all of it
	// over the threshold, calm all of it under the recovery value.
	low, high float64
	// minor: too little is at stake to call it a breach, whatever the value.
	minor    bool
	title    string
	next     string // the next step, where it is not that of the rule
	evidence map[string]any
	// sample is this interval as a baseline, for rules that accept a lasting change.
	sample *Baseline
	// certain: an inspection decided it, so there is no streak to wait for.
	certain bool
}

func one(kind, key string, v float64, evidence map[string]any) reading {
	return reading{id: id{kind, key}, low: v, high: v, evidence: evidence}
}

type series struct {
	min, max, last, sum float64
	seconds             float64 // covered by deltas
	at                  time.Time
}

// metric reads a metric over the batch; dim, a name and a value, picks one of its series.
func metric(b *telemetry.Batch, name string, dim ...string) (s series, ok bool) {
	for _, m := range b.Metrics {
		if m.Name != name || len(dim) == 2 && m.Dims[dim[0]] != dim[1] {
			continue
		}
		if !ok {
			s.min, s.max, ok = m.Value, m.Value, true
		}
		s.min, s.max = min(s.min, m.Value), max(s.max, m.Value)
		s.sum, s.seconds = s.sum+m.Value, s.seconds+m.IntervalSeconds
		if !m.At.Before(s.at) {
			s.at, s.last = m.At, m.Value
		}
	}
	return s, ok
}

func status(b *telemetry.Batch, collector string) string {
	for _, c := range b.Collectors {
		if c.Name == collector {
			return c.Status
		}
	}
	return ""
}

// watched reports whether the sessions were really looked at.
func watched(b *telemetry.Batch) bool {
	st := status(b, "activity")
	return b.Coverage.CoveredSeconds > 0 && b.Coverage.Polls > b.Coverage.FailedPolls && (st == "" || st == telemetry.StatusOK)
}

// sourceDown reports whether no connection to the database succeeded.
func sourceDown(b *telemetry.Batch) (down, known bool) {
	if up, ok := metric(b, "pg_up"); ok {
		return up.max == 0, true
	}
	if slices.ContainsFunc(b.Collectors, func(c telemetry.CollectorStatus) bool { return c.Status == telemetry.StatusUnreachable }) {
		return true, true
	}
	return false, watched(b)
}

func (s *step) readings(b *telemetry.Batch) []reading {
	out := []reading{one(SignalLoss, "", 0, nil)} // a live batch is the recovery
	if down, known := sourceDown(b); down {
		return append(out, one(SourceDown, "", 1, map[string]any{"collectors": b.Collectors}))
	} else if known {
		out = append(out, one(SourceDown, "", 0, nil))
	}
	out = append(out, connections(b)...)
	// Whoever was seen waiting did wait, also if a later look failed: on a busy server
	// the locks take long to read. Only that nobody waits takes a batch that looked.
	chains := s.blocking(b)
	blocked := len(chains) > 0
	out = append(out, chains...)
	if watched(b) {
		for _, k := range s.known(Blocking) { // a root not seen by a batch that looked blocks nobody
			if !slices.ContainsFunc(chains, func(r reading) bool { return r.id == k }) {
				out = append(out, reading{id: k})
			}
		}
	}
	out = append(out, s.transactions(b)...)
	if d, ok := metric(b, "pg_deadlocks"); ok {
		out = append(out, one(Deadlocks, "", d.sum, map[string]any{"deadlocks": d.sum, "log_events": deadlockEvents(b)}))
	}
	if lag, ok := metric(b, "pg_replication_lag"); ok {
		r := one(ReplicationLag, "", lag.max, map[string]any{"lag_bytes": lag.last})
		r.low = lag.min
		out = append(out, r)
	}
	xid, okX := metric(b, "pg_xid_age")
	mxid, okM := metric(b, "pg_mxid_age")
	if okX || okM {
		out = append(out, one(FreezeRisk, "", max(xid.last, mxid.last), map[string]any{"xid_age": xid.last, "mxid_age": mxid.last}))
	}
	out = append(out, disks(b)...)
	out = append(out, s.archiving(b)...)
	out = append(out, slots(b)...)
	out = append(out, s.replicas(b)...)
	out = append(out, throughput(b)...)
	out = append(out, s.wal(b)...)
	// Looking for idle connections is wrong advice while most of them are blocked, also
	// before that has lasted long enough for an incident of its own.
	if c, n, _ := s.facts.holder(func(*blockedBy) bool { return true }); c != nil {
		for i := range out {
			if out[i].kind == Saturation {
				out[i].next, out[i].evidence["blocked_by_one_root"] = c.next, n
			}
		}
	}
	return append(out, s.queries(b, blocked)...)
}

func usableConnections(b *telemetry.Batch) (float64, bool) {
	limit, ok := metric(b, "pg_connections_usable")
	if !ok { // an older collector
		limit, ok = metric(b, "pg_connections_max")
	}
	return limit.last, ok && limit.last > 0
}

func connections(b *telemetry.Batch) []reading {
	used, ok := metric(b, "pg_connections_used")
	limit, okL := usableConnections(b)
	if !ok || !okL {
		return nil
	}
	ev := map[string]any{"connections_used": used.last, "connections_usable": limit}
	if m, ok := metric(b, "pg_connections_max"); ok {
		ev["connections_max"] = m.last
	}
	for _, m := range b.Metrics {
		if m.Name == "pg_sessions" {
			ev["sessions_"+m.Dims["state"]] = m.Value
		}
	}
	r := one(Saturation, "", used.max/limit, ev)
	r.low = used.min / limit
	return []reading{r}
}

func deadlockEvents(b *telemetry.Batch) []string {
	ids := []string{}
	for _, e := range b.Logs {
		if e.Category == "deadlock" && e.Scope == "database" && len(ids) < 20 {
			ids = append(ids, e.EventID)
		}
	}
	return ids
}

// throughput reads the rates that have a fixed limit.
func throughput(b *telemetry.Batch) (out []reading) {
	hit, okH := metric(b, "pg_blocks_hit")
	read, okR := metric(b, "pg_blocks_read")
	if touched := hit.sum + read.sum; okH && okR && touched > 0 {
		r := one(LowCacheHit, "", read.sum/touched, map[string]any{"blocks_hit": hit.sum, "blocks_read": read.sum})
		r.minor = read.sum < model.CacheHitMinBlocks // so few reads slow nobody down
		out = append(out, r)
	}
	if t, ok := metric(b, "pg_temp_bytes"); ok && t.seconds > 0 {
		ev := map[string]any{"temp_bytes": t.sum, "seconds": t.seconds, "queries": spilling(b)}
		if f, ok := metric(b, "pg_temp_files"); ok {
			ev["temp_files"] = f.sum
		}
		out = append(out, one(TempSpill, "", t.sum/t.seconds, ev))
	}
	return out
}

// spilling names the statements with the most temporary blocks.
func spilling(b *telemetry.Batch) []map[string]any {
	qs := slices.DeleteFunc(slices.Clone(b.Queries), func(q telemetry.QueryDelta) bool { return q.TempBlocks == 0 })
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].TempBlocks > qs[j].TempBlocks })
	out := []map[string]any{}
	for _, q := range qs[:min(len(qs), 5)] {
		out = append(out, map[string]any{"query_id": q.QueryID, "temp_blocks": q.TempBlocks, "calls": q.Calls})
	}
	return out
}

const (
	maxRoots = 200 // chains one batch can open incidents for
	maxEdges = 50  // of a chain, in its evidence

	collectorEdges = 5000 // a collector's limit for one batch
)

// blocking reads one value per root blocker: many sessions stuck behind one are
// one problem, two independent roots are two.
func (s *step) blocking(b *telemetry.Batch) []reading {
	b = wholeLooks(b)
	chains := history.Chains(b.Blocking, b.Sessions)
	// Whoever is seen waiting later on was only a link of a longer chain.
	waitedAt := map[history.Session]time.Time{}
	for _, e := range b.Blocking {
		w := history.Session{PID: e.WaiterPID, BackendStart: e.WaiterBackendStart.UTC()}
		if e.At.After(waitedAt[w]) {
			waitedAt[w] = e.At
		}
	}
	var out []reading
	for _, c := range chains {
		if c.Waiters == 0 || !c.Cycle && waitedAt[c.Root.Session].After(c.LastSeen) {
			continue
		}
		edges, longest := chainEdges(c.Root)
		next := ""
		who := fmt.Sprintf("%d sessions blocked", c.Waiters)
		if c.Waiters == 1 {
			who = "1 session blocked"
		}
		switch {
		case c.Root.Foreign && c.Root.PID == 0:
			who += " by a prepared transaction"
		case c.Root.Foreign:
			who += " by another database"
		default:
			who += fmt.Sprintf(" by backend %d", c.Root.PID)
			if isIdle(c.Root.State) {
				who, next = who+", idle in transaction", s.rules[IdleInTx].NextStep
			}
		}
		r := one(Blocking, fmt.Sprintf("%d@%d", c.Root.PID, c.Root.BackendStart.UnixMicro()), longest,
			map[string]any{"root": session(c.Root), "waiters": c.Waiters, "cycle": c.Cycle, "edges": edges[:min(len(edges), maxEdges)], "edges_truncated": len(edges) > maxEdges})
		r.title, r.next = who, next
		out = append(out, r)
		s.facts.chain(r.id, cmp.Or(next, s.rules[Blocking].NextStep), c, b)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].high > out[j].high })
	return out[:min(len(out), maxRoots)]
}

// wholeLooks leaves out a look at the locks that a collector before 0.13 cut in the
// middle at its limit: a waiter whose own blockers are missing looks like a root.
func wholeLooks(b *telemetry.Batch) *telemetry.Batch {
	if b.Coverage.DroppedItems == 0 || len(b.Blocking) < collectorEdges {
		return b
	}
	last := b.Blocking[0].At
	for _, e := range b.Blocking {
		if e.At.After(last) {
			last = e.At
		}
	}
	whole := slices.DeleteFunc(slices.Clone(b.Blocking), func(e telemetry.BlockEdge) bool { return e.At.Equal(last) })
	if len(whole) == 0 {
		return b
	}
	c := *b
	c.Blocking = whole
	return &c
}

// chainEdges flattens a tree, the longest wait first.
func chainEdges(root *history.BlockNode) (edges []map[string]any, longest float64) {
	nodes := map[history.Session]*history.BlockNode{root.Session: root}
	var walk func(n *history.BlockNode)
	walk = func(n *history.BlockNode) {
		for _, w := range n.Waiters {
			nodes[w.Session] = w
			walk(w)
		}
	}
	walk(root)
	add := func(w, by *history.BlockNode) {
		edges = append(edges, map[string]any{"waiter": session(w), "blocker": session(by), "wait_seconds": w.MaxWaitSeconds, "lock_type": w.LockType})
		longest = max(longest, w.MaxWaitSeconds)
	}
	walk = func(n *history.BlockNode) {
		for _, w := range n.Waiters {
			add(w, n)
			for _, other := range w.AlsoWaitsFor {
				if by := nodes[other]; by != nil {
					add(w, by)
				}
			}
			walk(w)
		}
	}
	walk(root)
	sort.SliceStable(edges, func(i, j int) bool { return edges[i]["wait_seconds"].(float64) > edges[j]["wait_seconds"].(float64) })
	return edges, longest
}

// session describes a backend without its SQL.
func session(n *history.BlockNode) map[string]any {
	if n.Foreign {
		return map[string]any{"other_database": true}
	}
	m := map[string]any{"pid": n.PID, "backend_start": n.BackendStart}
	if n.State != "" {
		m["state"], m["xact_seconds"] = n.State, n.XactSeconds
	}
	if n.QueryID != "" {
		m["last_query_id"] = n.QueryID // seen last, which is no proof that it took the lock
	}
	return m
}

func isIdle(state string) bool {
	return strings.HasPrefix(state, "idle in transaction") || strings.HasPrefix(state, "idle_in_transaction")
}

// transactions reads the longest idle and the longest open transaction. One that was
// idle for most of its life counts as left idle only. An incident that is already
// open keeps following its session, or it would claim a recovery. A root blocker is
// read like any other: link() makes its transaction the cause of the blocking.
func (s *step) transactions(b *telemetry.Batch) (out []reading) {
	var idle, open []telemetry.SessionSample
	openHidden := false
	byIdle := s.rules[IdleInTx].Enabled
	for _, x := range b.Sessions {
		if x.BackendType != "" {
			continue
		}
		if isIdle(x.State) {
			idle = append(idle, x)
		}
		if byIdle && isIdle(x.State) && idleSeconds(x) >= x.XactSeconds/2 {
			openHidden = true
		} else {
			open = append(open, x)
		}
	}
	add := func(kind, name string, hidden bool, xs []telemetry.SessionSample, age func(telemetry.SessionSample) float64) {
		m, ok := metric(b, name)
		if !ok {
			return
		}
		sort.SliceStable(xs, func(i, j int) bool { return age(xs[i]) > age(xs[j]) })
		v := m.last
		if hidden && s.active(id{kind, ""}) == nil { // the metric counts the hidden ones too
			v = 0
			if len(xs) > 0 {
				v = min(m.last, age(xs[0]))
			}
		}
		list := []map[string]any{}
		for _, x := range xs[:min(len(xs), 10)] {
			list = append(list, map[string]any{"pid": x.PID, "backend_start": x.BackendStart, "state": x.State, "xact_seconds": x.XactSeconds, "last_query_id": x.QueryID})
		}
		out = append(out, one(kind, "", v, map[string]any{"longest_seconds": v, "sessions": list}))
	}
	add(IdleInTx, "pg_longest_idle_in_transaction", false, idle, idleSeconds)
	add(LongTx, "pg_longest_transaction", openHidden, open, func(x telemetry.SessionSample) float64 { return x.XactSeconds })
	s.facts.idle, s.facts.open = idle, open // sorted by now
	return out
}

// idleSeconds is at most how long an idle session has been idle: since its last
// statement began.
func idleSeconds(x telemetry.SessionSample) float64 {
	if x.QuerySeconds > 0 {
		return math.Min(x.QuerySeconds, x.XactSeconds)
	}
	return x.XactSeconds
}
