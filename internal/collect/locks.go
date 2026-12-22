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

type locksSample struct {
	Rows  []lockRow
	Roots []rootRow
}

func (locksCollector) Name() string                     { return "locks" }
func (locksCollector) Kind() Kind                       { return KindGauge }
func (locksCollector) Available(conn.Capabilities) bool { return true }

func (locksCollector) Sample(ctx context.Context, t *conn.Target, _ conn.Capabilities) (any, error) {
	rows, err := queryMany[lockRow](ctx, t, sqlLocks)
	if err != nil {
		return nil, err
	}
	out := locksSample{Rows: rows}
	if len(rows) > 0 {
		out.Roots, _ = queryMany[rootRow](ctx, t, sqlLockRoots) // best-effort detail
	}
	return out, nil
}

func (locksCollector) Assemble(c *model.Context, _ conn.Capabilities, s sampled, _ time.Duration, opts Options) {
	sm, ok := s.A.(locksSample)
	if s.Err != nil || !ok {
		c.Locks = &model.Locks{Section: unavail(s.Err, "pg_locks unavailable")}
		return
	}
	rows := sm.Rows
	l := &model.Locks{Section: model.Section{Exactness: model.ExactnessScraped}, BlockedCount: len(rows)}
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
