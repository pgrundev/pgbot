package collect

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"slices"
	"time"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

//go:embed sql/lock_waiters.sql
var sqlLockWaiters string

//go:embed sql/lock_holders.sql
var sqlLockHolders string

type waiterRow struct {
	PID       int32   `db:"pid"`
	QueryID   int64   `db:"query_id"`
	BlockedBy []int32 `db:"blocked_by"`
	WaitS     float64 `db:"wait_s"`
}

type holderRow struct {
	PID     int32   `db:"pid"`
	State   string  `db:"state"`
	XactS   float64 `db:"xact_s"`
	OtherDB bool    `db:"other_db"`
	Query   string  `db:"query"`
	Usename string  `db:"usename"`
	AppName string  `db:"app_name"`
}

// SampleQueries polls the activity hz times a second for window and takes the
// given number of looks at the lock graph, a second apart. With window 0 only
// the locks are read. A poll or look that fails is left out.
func SampleQueries(ctx context.Context, t *conn.Target, hz int, window time.Duration, looks int) *model.QuerySample {
	out := &model.QuerySample{From: time.Now().UTC()}
	done := make(chan []model.LockLook, 1)
	go func() {
		var got []model.LockLook
		for i := range looks {
			if i > 0 {
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
			if l, err := lookAtLocks(ctx, t); err == nil {
				got = append(got, l)
			}
		}
		done <- got
	}()
	ash := sampleWaits(ctx, t, t.Caps, hz, window)
	out.Looks = <-done
	out.To, out.Polls, out.Failed = time.Now().UTC(), ash.attempts-ash.failures, ash.failures
	out.Waits = countWaits(ash.samples)
	return out
}

func lookAtLocks(ctx context.Context, t *conn.Target) (l model.LockLook, err error) {
	ctx, cancel := context.WithTimeout(ctx, ashPollBudget)
	defer cancel()
	qid := "NULL::bigint"
	if t.Caps.VersionNum >= 140000 {
		qid = "a.query_id"
	}
	rows, err := t.Pool.Query(ctx, conn.Tag(fmt.Sprintf(sqlLockWaiters, qid)))
	if err != nil {
		return l, err
	}
	waiters, err := pggo.CollectStructs[waiterRow](rows)
	if err != nil || len(waiters) == 0 {
		return l, err
	}
	var pids []int32
	for _, w := range waiters {
		m := model.LockWaiter{PID: int(w.PID), QueryID: w.QueryID, WaitS: round2(w.WaitS)}
		for _, p := range w.BlockedBy {
			if !slices.Contains(m.BlockedBy, int(p)) { // a parallel group is listed once per process
				m.BlockedBy = append(m.BlockedBy, int(p))
			}
			if !slices.Contains(pids, p) {
				pids = append(pids, p)
			}
		}
		l.Waiters = append(l.Waiters, m)
	}
	// Without the details the blocker still has its pid.
	if rows, err := t.Pool.Query(ctx, conn.Tag(sqlLockHolders), pids); err == nil {
		holders, _ := pggo.CollectStructs[holderRow](rows)
		for _, h := range holders {
			l.Holders = append(l.Holders, model.LockHolder{PID: int(h.PID), State: h.State, XactS: round2(h.XactS), OtherDB: h.OtherDB,
				Query: conn.ScrubQueryText(h.Query), User: h.Usename, App: h.AppName})
		}
	}
	return l, nil
}

// countWaits adds up the samples that carry a query id.
func countWaits(samples []WaitSample) []model.QueryWaitCount {
	n := map[model.QueryWaitCount]int{}
	for _, s := range samples {
		if s.QueryID != nil && *s.QueryID != 0 {
			k := model.QueryWaitCount{QueryID: *s.QueryID}
			k.Class, k.Event = s.wait()
			n[k]++
		}
	}
	out := make([]model.QueryWaitCount, 0, len(n))
	for k, c := range n {
		k.Samples = c
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b model.QueryWaitCount) int {
		return cmp.Or(cmp.Compare(a.QueryID, b.QueryID), cmp.Compare(b.Samples, a.Samples), cmp.Compare(a.Class, b.Class), cmp.Compare(a.Event, b.Event))
	})
	return out
}
