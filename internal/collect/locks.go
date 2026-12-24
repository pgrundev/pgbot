package collect

import (
	"context"
	_ "embed"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

//go:embed sql/locks.sql
var sqlLocks string

//go:embed sql/lock_roots.sql
var sqlLockRoots string

//go:embed sql/lock_totals.sql
var sqlLockTotals string

// locks = current blocking chains. blocked_query is RAW SQL and is scrubbed of
// literals before entering the Context (unless --raw-query-text opts out).
type locksCollector struct{}

type lockRow struct {
	BlockedPID    int32   `db:"blocked_pid"`
	BlockingPIDs  []int32 `db:"blocking_pids"`
	WaitEventType string  `db:"wait_event_type"`
	BlockedWaitS  float64 `db:"blocked_wait_s"`
	BlockedQuery  string  `db:"blocked_query"`
}

type rootRow struct {
	PID     int32   `db:"pid"`
	Blocks  int     `db:"blocks"`
	State   string  `db:"state"`
	App     string  `db:"app_name"`
	XactS   float64 `db:"xact_s"`
	OtherDB bool    `db:"other_db"`
}

type lockTotalRow struct {
	LockType         string     `db:"locktype"`
	Waits            int64      `db:"waits"`
	WaitMS           float64    `db:"wait_time"`
	FastpathExceeded int64      `db:"fastpath_exceeded"`
	StatsReset       *time.Time `db:"stats_reset"`
}

type locksSample struct {
	Rows      []lockRow
	Roots     []rootRow
	Totals    []lockTotalRow
	TotalsErr error
}

func (locksCollector) Name() string                     { return "locks" }
func (locksCollector) Kind() Kind                       { return KindGauge }
func (locksCollector) Available(conn.Capabilities) bool { return true }

func (locksCollector) Sample(ctx context.Context, t *conn.Target, caps conn.Capabilities) (any, error) {
	rows, err := queryMany[lockRow](ctx, t, sqlLocks)
	if err != nil {
		return nil, err
	}
	out := locksSample{Rows: rows}
	if len(rows) > 0 {
		out.Roots, _ = queryMany[rootRow](ctx, t, sqlLockRoots) // best-effort detail
	}
	if caps.HasStatLock() {
		out.Totals, out.TotalsErr = queryMany[lockTotalRow](ctx, t, sqlLockTotals)
	}
	return out, nil
}

func (locksCollector) Assemble(c *model.Context, caps conn.Capabilities, s sampled, _ time.Duration, opts Options) {
	sm, ok := s.A.(locksSample)
	if s.Err != nil || !ok {
		c.Locks = &model.Locks{Section: unavail(s.Err, "pg_locks unavailable")}
		return
	}
	rows := sm.Rows
	l := &model.Locks{Section: model.Section{Exactness: model.ExactnessScraped}, BlockedCount: len(rows), Totals: lockTotals(caps, sm)}
	for _, r := range sm.Roots {
		l.Roots = append(l.Roots, model.BlockingRoot{
			PID: int(r.PID), Blocks: r.Blocks, State: r.State, AppName: r.App, XactSeconds: round2(r.XactS), OtherDB: r.OtherDB,
		})
	}
	for _, r := range rows {
		pids := make([]int64, len(r.BlockingPIDs))
		for i, p := range r.BlockingPIDs {
			pids[i] = int64(p)
		}
		q := r.BlockedQuery
		if !opts.RawQueryText {
			q = conn.ScrubQueryText(q)
		}
		l.Chains = append(l.Chains, model.BlockingRow{
			BlockedPID:   int(r.BlockedPID),
			BlockingPIDs: pids,
			WaitEvent:    r.WaitEventType,
			WaitSeconds:  round2(r.BlockedWaitS),
			BlockedQuery: q,
		})
	}
	c.Locks = l
}

func lockTotals(caps conn.Capabilities, sm locksSample) *model.LockTotals {
	switch {
	case !caps.HasStatLock():
		return &model.LockTotals{Section: model.Section{Exactness: model.ExactnessUnavailable, Reason: "pg_stat_lock requires PostgreSQL 19+"}}
	case sm.TotalsErr != nil || len(sm.Totals) == 0:
		return &model.LockTotals{Section: unavail(sm.TotalsErr, "pg_stat_lock returned no rows")}
	}
	out := &model.LockTotals{Section: model.Section{Exactness: model.ExactnessCumulative}, StatsResetAt: sm.Totals[0].StatsReset}
	for _, r := range sm.Totals {
		out.ByType = append(out.ByType, model.LockTypeTotal{
			LockType: r.LockType, Waits: r.Waits, WaitMS: round2(r.WaitMS), FastpathExceeded: r.FastpathExceeded,
		})
	}
	return out
}
