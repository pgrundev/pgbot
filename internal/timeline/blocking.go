package timeline

import (
	"cmp"
	"slices"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Session identifies one backend for good: PIDs are reused, a PID with its start
// time is not.
type Session struct {
	PID          int       `json:"pid"`
	BackendStart time.Time `json:"backend_start"`
}

// BlockNode is one session in a blocking tree.
type BlockNode struct {
	Session
	// Foreign: a session of another database, or a prepared transaction. Only its
	// existence is known.
	Foreign        bool    `json:"foreign,omitempty"`
	LockType       string  `json:"lock_type,omitempty"`        // what it waits for; empty on a root
	MaxWaitSeconds float64 `json:"max_wait_seconds,omitempty"` // longest wait seen
	State          string  `json:"state,omitempty"`
	XactSeconds    float64 `json:"xact_seconds,omitempty"`
	QueryID        string  `json:"query_id,omitempty"`
	// LastSeenSQL is the last statement the session had sent when it was sampled.
	// It is not proof of which statement took the lock.
	LastSeenSQL string `json:"last_seen_sql,omitempty"`
	// Waiters lists each session once per chain, under the blocker nearest the
	// root. AlsoWaitsFor names its other blockers in the same chain.
	Waiters      []*BlockNode `json:"waiters,omitempty"`
	AlsoWaitsFor []Session    `json:"also_waits_for,omitempty"`
}

// BlockChain is one root blocker and everything that waited behind it.
type BlockChain struct {
	Root         *BlockNode `json:"root"`
	FirstSeen    time.Time  `json:"first_seen"`
	LastSeen     time.Time  `json:"last_seen"`
	Observations int        `json:"observations"` // polls that saw it
	Waiters      int        `json:"waiters"`      // distinct sessions behind the root
	// Cycle: every session here waited for another one (a deadlock in progress),
	// so the root is only where the tree starts.
	Cycle bool `json:"cycle,omitempty"`
}

// Chains rebuilds blocking trees from stored edges, long after the sessions are
// gone. Roots are decided per observation: a session that was itself waiting at
// that moment is not a root. Trees with the same root are then one chain. A
// session waiting for several blockers appears under each of them.
func Chains(edges []telemetry.BlockEdge, sessions []telemetry.SessionSample) []BlockChain {
	samples := map[Session][]telemetry.SessionSample{}
	for _, x := range sessions {
		k := Session{x.PID, x.BackendStart.UTC()}
		samples[k] = append(samples[k], x)
	}
	byTime := map[int64][]telemetry.BlockEdge{}
	for _, e := range edges {
		byTime[e.At.UnixMicro()] = append(byTime[e.At.UnixMicro()], e)
	}
	times := make([]int64, 0, len(byTime))
	for t := range byTime {
		times = append(times, t)
	}
	slices.Sort(times)

	type pair struct{ blocker, waiter Session }
	type agg struct {
		first, last time.Time
		n           int
		cycle       bool
		edges       map[pair]telemetry.BlockEdge // longest wait seen
	}
	chains := map[Session]*agg{}
	foreign := map[Session]bool{}
	for _, t := range times {
		down := map[Session][]telemetry.BlockEdge{}
		waits := map[Session]bool{}
		for _, e := range byTime[t] {
			b := Session{e.BlockerPID, e.BlockerBackendStart.UTC()}
			down[b] = append(down[b], e)
			waits[Session{e.WaiterPID, e.WaiterBackendStart.UTC()}] = true
			foreign[b] = foreign[b] || e.ForeignBlocker
		}
		reached := map[Session]bool{}
		walk := func(root Session, cycle bool) {
			a := chains[root]
			at := time.UnixMicro(t).UTC()
			if a == nil {
				a = &agg{first: at, edges: map[pair]telemetry.BlockEdge{}}
				chains[root] = a
			}
			a.last, a.n, a.cycle = at, a.n+1, a.cycle || cycle
			queue, seen := []Session{root}, map[Session]bool{root: true}
			for len(queue) > 0 {
				b := queue[0]
				queue = queue[1:]
				reached[b] = true
				for _, e := range down[b] {
					w := Session{e.WaiterPID, e.WaiterBackendStart.UTC()}
					if old, ok := a.edges[pair{b, w}]; !ok || e.WaitSeconds > old.WaitSeconds {
						a.edges[pair{b, w}] = e
					}
					if !seen[w] {
						seen[w] = true
						queue = append(queue, w)
					}
				}
			}
		}
		blockers := make([]Session, 0, len(down))
		for b := range down {
			blockers = append(blockers, b)
		}
		slices.SortFunc(blockers, compareSessions)
		for _, b := range blockers {
			if !waits[b] {
				walk(b, false)
			}
		}
		for _, b := range blockers { // what no root reaches is a cycle
			if !reached[b] {
				walk(b, true)
			}
		}
	}

	out := make([]BlockChain, 0, len(chains))
	for root, a := range chains {
		children := map[Session][]Session{}
		waiters := map[Session]bool{}
		for p := range a.edges {
			children[p.blocker] = append(children[p.blocker], p.waiter)
			if p.waiter != root {
				waiters[p.waiter] = true
			}
		}
		node := func(k Session, via *telemetry.BlockEdge) *BlockNode {
			n := &BlockNode{Session: k, Foreign: foreign[k]}
			if via != nil {
				n.LockType, n.MaxWaitSeconds = via.LockType, via.WaitSeconds
			}
			if n.Foreign {
				return n
			}
			// The newest sample taken while the chain lasted; what the session did
			// afterwards does not explain it.
			var at time.Time
			for _, x := range samples[k] {
				if x.At.After(at) && !x.At.After(a.last.Add(time.Second)) {
					at, n.State, n.XactSeconds, n.QueryID, n.LastSeenSQL = x.At, x.State, x.XactSeconds, x.QueryID, x.QueryText
				}
			}
			return n
		}
		top := node(root, nil)
		nodes := map[Session]*BlockNode{root: top}
		for queue := []*BlockNode{top}; len(queue) > 0; queue = queue[1:] {
			b := queue[0]
			kids := children[b.Session]
			slices.SortFunc(kids, compareSessions)
			for _, k := range kids {
				if n := nodes[k]; n != nil {
					if n != top {
						n.AlsoWaitsFor = append(n.AlsoWaitsFor, b.Session)
					}
					continue
				}
				e := a.edges[pair{b.Session, k}]
				n := node(k, &e)
				nodes[k] = n
				b.Waiters = append(b.Waiters, n)
				queue = append(queue, n)
			}
		}
		out = append(out, BlockChain{Root: top, FirstSeen: a.first, LastSeen: a.last,
			Observations: a.n, Waiters: len(waiters), Cycle: a.cycle})
	}
	slices.SortFunc(out, func(a, b BlockChain) int {
		if c := a.FirstSeen.Compare(b.FirstSeen); c != 0 {
			return c
		}
		return compareSessions(a.Root.Session, b.Root.Session)
	})
	return out
}

func compareSessions(a, b Session) int {
	if c := cmp.Compare(a.PID, b.PID); c != 0 {
		return c
	}
	return a.BackendStart.Compare(b.BackendStart)
}
