package timeline

import (
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func edge(at int, waiter, blocker int, wait float64) telemetry.BlockEdge {
	start := func(pid int) time.Time { return t0.Add(-time.Duration(pid) * time.Second) }
	return telemetry.BlockEdge{At: t0.Add(time.Duration(at) * time.Second), WaiterPID: waiter, WaiterBackendStart: start(waiter),
		BlockerPID: blocker, BlockerBackendStart: start(blocker), WaitSeconds: wait, LockType: "transactionid"}
}

func TestChainsRebuildCBA(t *testing.T) {
	edges := []telemetry.BlockEdge{edge(0, 2, 1, 5), edge(0, 3, 2, 1), edge(10, 2, 1, 15), edge(10, 3, 2, 11)}
	sessions := []telemetry.SessionSample{{PID: 1, BackendStart: t0.Add(-time.Second), At: t0, State: "idle in transaction", QueryText: "UPDATE t SET a = ?"}}
	c := Chains(edges, sessions)
	if len(c) != 1 {
		t.Fatalf("%d chains, want one root", len(c))
	}
	a := c[0].Root
	if a.PID != 1 || a.State != "idle in transaction" || a.LastSeenSQL == "" || c[0].Waiters != 2 || c[0].Observations != 2 || c[0].Cycle {
		t.Fatalf("root %+v chain %+v", a, c[0])
	}
	b := a.Waiters[0]
	if b.PID != 2 || b.MaxWaitSeconds != 15 || len(b.Waiters) != 1 || b.Waiters[0].PID != 3 {
		t.Fatalf("chain below the root: %+v", b)
	}
}

func TestChainsShapes(t *testing.T) {
	// One waiter behind two independent holders: two roots, the waiter under both.
	c := Chains([]telemetry.BlockEdge{edge(0, 9, 1, 1), edge(0, 9, 2, 1)}, nil)
	if len(c) != 2 || c[0].Root.Waiters[0].PID != 9 || c[1].Root.Waiters[0].PID != 9 {
		t.Errorf("multiple parents: %+v", c)
	}
	// The same PID with another start time is another session.
	e1, e2 := edge(0, 9, 1, 1), edge(60, 9, 1, 1)
	e2.BlockerBackendStart = t0.Add(30 * time.Second)
	if c = Chains([]telemetry.BlockEdge{e1, e2}, nil); len(c) != 2 {
		t.Errorf("PID reuse merged two sessions: %d chains", len(c))
	}
	// A foreign blocker shows nothing but itself, even if a sample exists.
	f := edge(0, 9, 1, 1)
	f.ForeignBlocker = true
	c = Chains([]telemetry.BlockEdge{f}, []telemetry.SessionSample{{PID: 1, BackendStart: f.BlockerBackendStart, State: "active", QueryText: "secret"}})
	if r := c[0].Root; !r.Foreign || r.State != "" || r.LastSeenSQL != "" {
		t.Errorf("foreign blocker leaked: %+v", r)
	}
	// A lock queue: each waiter is behind every earlier one. 20 of them must not
	// become a tree of 2^20 paths, and each appears once.
	var queue []telemetry.BlockEdge
	for w := 2; w <= 21; w++ {
		for b := 1; b < w; b++ {
			queue = append(queue, edge(0, w, b, 1))
		}
	}
	c = Chains(queue, nil)
	if len(c) != 1 || len(c[0].Root.Waiters) != 20 || len(c[0].Root.Waiters[19].AlsoWaitsFor) != 19 {
		t.Errorf("queue: %d chains, %d under the root", len(c), len(c[0].Root.Waiters))
	}
	// A cycle still terminates and is labelled.
	c = Chains([]telemetry.BlockEdge{edge(0, 1, 2, 1), edge(0, 2, 1, 1)}, nil)
	if len(c) != 1 || !c[0].Cycle || c[0].Waiters != 1 {
		t.Errorf("cycle: %+v", c)
	}
}
