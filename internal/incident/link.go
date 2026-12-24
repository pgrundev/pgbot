package incident

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Roles of an incident.
const (
	RoleCause       = "cause"       // it explains another incident
	RoleSymptom     = "symptom"     // another incident explains it
	RoleIndependent = "independent" // no other incident explains it, which is also the answer in doubt
)

// Relations of a link.
const (
	CausedBy = "caused_by"
	Explains = "explains"
)

// Rules that link two incidents. Each needs the same session or the same statement
// at the same time; two problems that only happen together are not linked.
const (
	LinkSameSession = "same_session"            // the root blocker is the session of the transaction
	LinkWaiter      = "transaction_waits"       // the oldest transaction is old because it waits
	LinkBlockedHalf = "blocked_connections"     // blocked sessions hold most connections in use
	LinkLockWait    = "statement_waits_on_lock" // the statement waits behind the root
	LinkStatement   = "statement_share"         // one regressed statement does most of the work
)

// Confidence of a link.
const (
	High   = "high"
	Medium = "medium"
)

const (
	// A cause has to account for this share of the symptom, and for strongShare to
	// be believed without reserve.
	causeShare  = 0.5
	strongShare = 0.8
	// unexplainedAfter: observed time a symptom may go on without the evidence that
	// linked it. After it, it is a problem of its own.
	unexplainedAfter = 5 * time.Minute
	// pollSlack: two samples of one moment are at most this many seconds apart.
	pollSlack = 30
	// sameMoment: sessions and connections are read in one look, two queries apart.
	sameMoment = 2 * time.Second
	maxLinks   = 20 // symptoms listed with one cause
)

// Ref names an episode of an incident.
type Ref struct {
	Kind    string `json:"kind"`
	Key     string `json:"key"`
	Episode int    `json:"episode"`
	Title   string `json:"title"`
}

// Link is a conclusion, not an observation: that one incident, or a change of the
// database, explains another. The reasons are given on the side of the symptom. A change
// has a kind like schema.index_dropped, its object as the key, and episode 0.
type Link struct {
	Relation string `json:"relation"`
	Ref
	Rule         string             `json:"rule"`
	Since        time.Time          `json:"since"`
	Confidence   string             `json:"confidence,omitempty"`
	For          []string           `json:"evidence_for,omitempty"`
	Against      []string           `json:"evidence_against,omitempty"`
	Alternatives []string           `json:"alternatives,omitempty"`
	Numbers      map[string]float64 `json:"numbers,omitempty"` // measured, behind the evidence
	// UnexplainedSeconds is observed time in breach since the evidence last held.
	UnexplainedSeconds float64 `json:"unexplained_seconds,omitempty"`
}

func (l Link) id() id { return id{l.Kind, l.Key} }

func (in *Incident) id() id { return id{in.Kind, in.Key} }

func (in *Incident) ref() Ref { return Ref{in.Kind, in.Key, in.Episode, in.Title} }

func (in *Incident) cause() *Link {
	for i := range in.Links {
		if in.Links[i].Relation == CausedBy {
			return &in.Links[i]
		}
	}
	return nil
}

func (in *Incident) role() string {
	switch {
	case in.cause() != nil && in.changeOf() == nil:
		return RoleSymptom
	case slices.ContainsFunc(in.Links, func(l Link) bool { return l.Relation == Explains }):
		return RoleCause
	}
	return RoleIndependent
}

// blockedBy is what a batch shows of the sessions behind one root blocker.
type blockedBy struct {
	id
	root    history.Session
	known   bool // the root is a session of this database, and not part of a circle
	waiters map[history.Session]float64
	moments map[time.Time]int // waiters at each look
	next    string            // the next step for it
	longest float64
	queries map[string]int // waiters by statement
}

// facts are what the links are judged by.
type facts struct {
	watched    bool
	chains     []*blockedBy
	idle, open []telemetry.SessionSample // transactions, the longest first
	used       float64                   // connections; 0: not known
	usedAt     time.Time
	usable     float64
	cut        bool // some blocking was not sent
	blocksRead float64
	load, lock map[string]float64 // seconds of load by statement, and of it waiting for locks
	queries    map[string]telemetry.QueryDelta
	complete   bool // no statement is missing from queries
}

func sessionOf(x telemetry.SessionSample) history.Session {
	return history.Session{PID: x.PID, BackendStart: x.BackendStart.UTC()}
}

func (f *facts) read(b *telemetry.Batch) {
	f.watched, f.complete = watched(b), complete(b)
	used, okU := metric(b, "pg_connections_used")
	if usable, ok := usableConnections(b); ok && okU {
		f.used, f.usedAt, f.usable = used.last, used.at, usable
	}
	f.cut = b.Coverage.DroppedItems > 0
	if r, ok := metric(b, "pg_blocks_read"); ok {
		f.blocksRead = r.sum
	}
	f.load, f.lock, f.queries = map[string]float64{}, map[string]float64{}, map[string]telemetry.QueryDelta{}
	for _, l := range b.Load {
		if l.QueryID != "" {
			f.load[l.QueryID] += l.Seconds
			if l.WaitClass == "Lock" {
				f.lock[l.QueryID] += l.Seconds
			}
		}
	}
	for _, q := range b.Queries {
		f.queries[QueryKey(q)] = q
	}
}

// chain keeps what links need of one blocking tree.
func (f *facts) chain(k id, next string, c history.BlockChain, b *telemetry.Batch) {
	x := &blockedBy{id: k, next: next, root: c.Root.Session, moments: map[time.Time]int{}, known: !c.Cycle && !c.Root.Foreign, waiters: map[history.Session]float64{}, queries: map[string]int{}}
	var walk func(n *history.BlockNode)
	walk = func(n *history.BlockNode) {
		for _, w := range n.Waiters {
			x.waiters[w.Session] = w.MaxWaitSeconds
			x.longest = max(x.longest, w.MaxWaitSeconds)
			if w.QueryID != "" {
				x.queries[w.QueryID]++
			}
			walk(w)
		}
	}
	walk(c.Root)
	type seen struct {
		history.Session
		at time.Time
	}
	counted := map[seen]bool{}
	for _, e := range b.Blocking {
		w := seen{history.Session{PID: e.WaiterPID, BackendStart: e.WaiterBackendStart.UTC()}, e.At.UTC()}
		if _, mine := x.waiters[w.Session]; mine && !counted[w] {
			counted[w] = true
			x.moments[w.at]++
		}
	}
	f.chains = append(f.chains, x)
}

// together is how many sessions waited behind the root when the connections were
// counted. Counts of two different moments must not be compared.
func (f *facts) together(c *blockedBy) (n int, known bool) {
	nearest, most := time.Duration(sameMoment), 0
	for at, waiting := range c.moments {
		if d := at.Sub(f.usedAt).Abs(); d <= nearest {
			nearest, n, known = d, waiting, true
		}
		most = max(most, waiting)
	}
	if !known && (f.cut || !f.watched) { // later looks were left out for their size, or failed
		return most, float64(most) <= f.used
	}
	return n, true
}

// holder is the root blocker behind which most connections in use wait, if one is.
func (f *facts) holder(want func(*blockedBy) bool) (c *blockedBy, blocked float64, known bool) {
	known = f.watched && f.used > 0
	for _, x := range f.chains {
		n, ok := f.together(x)
		known = known && ok
		if ok && want(x) && float64(n) >= causeShare*f.used && float64(n) > blocked {
			c, blocked = x, float64(n)
		}
	}
	return c, blocked, known
}

// verdict on whether something explains an incident in this batch.
type verdict int

const (
	unknown verdict = iota // the batch does not say
	no
	yes
)

// link explains the incidents that are open after a batch.
func (s *step) link() {
	open := []*Incident{}
	for _, in := range s.incidents {
		if in.Active {
			open = append(open, in)
		}
	}
	// By id, except that transactions come first: which session is the oldest
	// decides on which side of a link they stand.
	slices.SortFunc(open, func(a, b *Incident) int {
		return cmp.Or(cmp.Compare(order(a.Kind), order(b.Kind)), byID(a.id(), b.id()))
	})
	for _, in := range open {
		v, found := s.explain(in)
		old := in.cause()
		switch {
		case v == yes && old != nil && old.id() == found.id() && old.Episode == found.Episode:
			found.Since = old.Since
			*old = found
		case v == yes && !s.leadsTo(found.id(), in.id()):
			s.unlink(in)
			s.join(in, found)
		case v == no && old != nil && s.breached[in.id()]:
			if old.UnexplainedSeconds += s.seconds; old.UnexplainedSeconds >= unexplainedAfter.Seconds() {
				s.unlink(in)
				if in.Message != messageID(in) { // it was only told as a part of the other problem
					in.Message, in.Told = "", ""
				}
			}
		}
	}
}

func order(kind string) int {
	if kind == LongTx {
		return 0
	}
	return 1
}

func (s *step) join(in *Incident, l Link) {
	cause := s.incidents[l.id()]
	l.Relation, l.Since = CausedBy, s.at
	in.Links = append(in.Links, l)
	s.relinked[in.id()] = true
	if cause == nil { // a change
		return
	}
	if len(cause.Links) < maxLinks {
		cause.Links = append(cause.Links, Link{Relation: Explains, Ref: in.ref(), Rule: l.Rule, Since: s.at})
	}
	s.relinked[cause.id()] = true
}

// unlink takes away an incident's cause, on both sides.
func (s *step) unlink(in *Incident) {
	l := in.cause()
	if l == nil {
		return
	}
	if cause := s.incidents[l.id()]; cause != nil && cause.Episode == l.Episode {
		cause.Links = slices.DeleteFunc(cause.Links, func(x Link) bool { return x.Relation == Explains && x.id() == in.id() && x.Episode == in.Episode })
		s.relinked[cause.id()] = true
	}
	in.Links = slices.DeleteFunc(in.Links, func(x Link) bool { return x.Relation == CausedBy })
	s.relinked[in.id()] = true
}

// leadsTo reports whether following causes from one incident arrives at another.
func (s *step) leadsTo(from, to id) bool {
	for range len(s.incidents) + 1 {
		if from == to {
			return true
		}
		in := s.incidents[from]
		if in == nil || in.cause() == nil {
			return false
		}
		from = in.cause().id()
	}
	return true
}

// lead follows the causes of an incident to the first one.
func (s *step) lead(in *Incident) *Incident {
	for range len(s.incidents) {
		l := in.cause()
		if l == nil {
			break
		}
		next := s.incidents[l.id()]
		if next == nil || next.Episode != l.Episode {
			break
		}
		in = next
	}
	return in
}

func (s *step) explain(in *Incident) (verdict, Link) {
	v, l := s.causeOf(in)
	if v == no && !s.facts.watched {
		switch in.Kind {
		case Blocking, LongTx, Saturation, SlowQuery, QueryRegression: // what was not seen may be there
			return unknown, l
		}
	}
	return v, l
}

func (s *step) causeOf(in *Incident) (verdict, Link) {
	switch in.Kind {
	case Blocking:
		return s.blockingCause(in)
	case LongTx:
		return s.transactionCause()
	case Saturation:
		return s.saturationCause()
	case SlowQuery:
		return s.lockCause(in)
	case QueryRegression:
		if v, l := s.lockCause(in); v == yes {
			return v, l
		} else if x, change := s.indexCause(in); x == yes {
			return x, change
		} else {
			return v, l
		}
	case LowCacheHit:
		return s.statementCause(s.facts.blocksRead, "blocks read", "block reads",
			func(q telemetry.QueryDelta) int64 { return q.SharedRead }, func(b *Baseline) float64 { return b.Reads })
	case TempSpill:
		if !s.facts.complete { // what the others wrote is not known
			return unknown, Link{}
		}
		total := 0.0
		for _, q := range s.facts.queries {
			total += float64(q.TempBlocks)
		}
		return s.statementCause(total, "temporary blocks", "temporary blocks",
			func(q telemetry.QueryDelta) int64 { return q.TempBlocks }, func(b *Baseline) float64 { return b.Temp })
	}
	return unknown, Link{}
}

func because(cause *Incident, rule, confidence string) Link {
	return Link{Relation: CausedBy, Ref: cause.ref(), Rule: rule, Confidence: confidence}
}

// blockingCause: the root blocker is the session of the long or idle transaction.
func (s *step) blockingCause(in *Incident) (verdict, Link) {
	f := s.facts
	i := slices.IndexFunc(f.chains, func(c *blockedBy) bool { return c.id == in.id() })
	if i < 0 {
		return unknown, Link{}
	}
	c := f.chains[i]
	if !c.known {
		return no, Link{}
	}
	is := func(x telemetry.SessionSample) bool { return sessionOf(x) == c.root }
	said := func(cause *Incident, x telemetry.SessionSample, confidence, how, other string) (verdict, Link) {
		if c.longest > x.XactSeconds+pollSlack { // they waited before it began
			return no, Link{}
		}
		l := because(cause, LinkSameSession, confidence)
		l.For = []string{fmt.Sprintf("Backend %d, started %s, is the root blocker and holds the transaction that has been open for %s, %s.", x.PID, x.BackendStart.UTC().Format(time.RFC3339), duration(x.XactSeconds), how)}
		l.Alternatives = []string{other}
		l.Numbers = map[string]float64{"xact_seconds": x.XactSeconds, "longest_wait_seconds": c.longest, "waiters": float64(len(c.waiters))}
		return yes, l
	}
	if cause := s.active(id{IdleInTx, ""}); cause != nil {
		if j := slices.IndexFunc(f.idle, is); j >= 0 && idleSeconds(f.idle[j]) > s.rules[IdleInTx].Recover {
			return said(cause, f.idle[j], High, "now idle", "The application may itself wait for something, such as another service, before it commits.")
		}
	}
	if cause := s.active(id{LongTx, ""}); cause != nil && len(f.open) > 0 && is(f.open[0]) && f.open[0].XactSeconds > s.rules[LongTx].Recover {
		return said(cause, f.open[0], Medium, "in state "+f.open[0].State, "The transaction may be long only because its current statement is slow.")
	}
	return no, Link{}
}

// transactionCause: the oldest transaction is old because it waits for a lock.
func (s *step) transactionCause() (verdict, Link) {
	f := s.facts
	if len(f.open) == 0 {
		return unknown, Link{}
	}
	x := f.open[0]
	for _, c := range f.chains {
		wait, waits := c.waiters[sessionOf(x)]
		cause := s.active(c.id)
		if !waits || cause == nil || wait < causeShare*x.XactSeconds {
			continue
		}
		l := because(cause, LinkWaiter, confidence(wait/x.XactSeconds))
		l.For = []string{fmt.Sprintf("Backend %d has waited for a lock for %s of the %s its transaction has been open.", x.PID, duration(wait), duration(x.XactSeconds))}
		l.Numbers = map[string]float64{"wait_seconds": wait, "xact_seconds": x.XactSeconds}
		return yes, l
	}
	return no, Link{}
}

// saturationCause: sessions stuck behind one root hold most connections in use.
func (s *step) saturationCause() (verdict, Link) {
	f := s.facts
	most, blocked, known := f.holder(func(c *blockedBy) bool { return s.active(c.id) != nil })
	switch {
	case most == nil && !known:
		return unknown, Link{}
	case most == nil:
		return no, Link{}
	}
	rest := f.used - blocked
	l := because(s.active(most.id), LinkBlockedHalf, confidence(blocked/f.used))
	l.For = []string{fmt.Sprintf("%.0f of the %.0f connections in use wait behind this root blocker. Without them %.0f of %.0f would be in use.", blocked, f.used, rest, f.usable)}
	l.Against = []string{fmt.Sprintf("%.0f connections in use do not wait behind it.", rest)}
	l.Alternatives = []string{"The pools may open more connections than the server allows; that shows when nothing is blocked."}
	l.Numbers = map[string]float64{"blocked": blocked, "connections_used": f.used, "connections_usable": f.usable}
	return yes, l
}

// lockCause: a slow statement waits behind a root blocker.
func (s *step) lockCause(in *Incident) (verdict, Link) {
	f := s.facts
	query, _, _ := strings.Cut(in.Key, "/")
	total, locked := f.load[query], f.lock[query]
	if total <= 0 {
		return unknown, Link{}
	}
	var most *blockedBy
	for _, c := range f.chains {
		if s.active(c.id) == nil || c.queries[query] == 0 {
			continue
		}
		if old := in.cause(); old != nil && old.id() == c.id { // two roots at once: the one named before stays
			most = c
			break
		}
		if most == nil || c.queries[query] > most.queries[query] {
			most = c
		}
	}
	if most == nil || locked < causeShare*total {
		return no, Link{}
	}
	l := because(s.active(most.id), LinkLockWait, confidence(locked/total))
	l.For = []string{fmt.Sprintf("%d sessions running this statement wait behind this root blocker.", most.queries[query]),
		fmt.Sprintf("Waiting for locks is %.0f%% of the statement's observed time.", 100*locked/total)}
	if rest := total - locked; rest > 0 {
		l.Against = []string{fmt.Sprintf("%.0f%% of its observed time is not spent waiting for locks.", 100*rest/total)}
	}
	l.Alternatives = []string{"Its plan may have changed as well; that shows when nothing is blocked."}
	l.Numbers = map[string]float64{"sessions": float64(most.queries[query]), "lock_seconds": locked, "load_seconds": total}
	return yes, l
}

// statementCause: what one regressed statement does more than usual is most of the
// total. Without knowing what is usual for it nothing is concluded.
func (s *step) statementCause(total float64, unit, title string, of func(telemetry.QueryDelta) int64, usual func(*Baseline) float64) (verdict, Link) {
	if total <= 0 {
		return unknown, Link{}
	}
	var best Link
	most, v := 0.0, no
	for _, k := range s.known(QueryRegression) {
		cause, base := s.active(k), s.baselines[k.key]
		q, ran := s.facts.queries[k.key]
		if cause == nil || !ran {
			continue
		}
		if base == nil || base.IOCalls < float64(s.rules[QueryRegression].MinCalls)*3 {
			if v == no {
				v = unknown
			}
			continue
		}
		per := usual(base) / base.IOCalls
		extra := float64(of(q)) - per*float64(q.Calls)
		if share := extra / total; share >= causeShare && extra > most {
			most, v = extra, yes
			best = because(cause, LinkStatement, confidence(share))
			best.For = []string{fmt.Sprintf("Query %s accounts for %.0f%% of all %s with what it needs more than usual: %.4g per call instead of %.4g.", q.QueryID, min(100, 100*share), unit, float64(of(q))/float64(q.Calls), per)}
			if share < 1 {
				best.Against = []string{fmt.Sprintf("%.0f%% of the %s are not explained by it.", 100*(1-share), title)}
			}
			best.Alternatives = []string{"Its data may have grown or left the cache; its plans from before and after tell which."}
			best.Numbers = map[string]float64{"extra_blocks": extra, "all_blocks": total, "usual_blocks_per_call": per, "calls": float64(q.Calls)}
		}
	}
	return v, best
}

func confidence(share float64) string {
	if share >= strongShare {
		return High
	}
	return Medium
}
