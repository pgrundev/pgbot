package collect

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/rate"
)

//go:embed sql/queries.sql
var sqlQueries string

// queries = top of pg_stat_statements, cumulative since stats reset. The
// temporal view comes from the baseline diff, not a short in-process sample, so
// this is a single read (KindGauge) even though the columns are counters.
type queriesCollector struct{}

type queryRow struct {
	QueryID        int64      `db:"queryid"`
	Query          string     `db:"query"`
	Calls          int64      `db:"calls"`
	TotalMS        float64    `db:"total_ms"`
	MeanMS         float64    `db:"mean_ms"`
	MaxMS          float64    `db:"max_ms"`
	Rows           int64      `db:"rows"`
	SharedBlksHit  int64      `db:"shared_blks_hit"`
	SharedBlksRead int64      `db:"shared_blks_read"`
	WalBytes       int64      `db:"wal_bytes"`
	TempBlks       int64      `db:"temp_blks"`
	IOMS           *float64   `db:"io_ms"`
	StatsSince     *time.Time `db:"stats_since"`
	TotalExecAll   float64    `db:"total_exec_all"`
}

func (queriesCollector) Name() string { return "queries" }
func (queriesCollector) Kind() Kind   { return KindGauge }
func (queriesCollector) Available(caps conn.Capabilities) bool {
	return caps.HasStatStatements
}

// queriesSample bundles the top-N rows with pg_stat_statements saturation health
// (A4): whether it's evicting entries, which biases the top list and can reset a
// query's stats mid-comparison.
type queriesSample struct {
	Rows    []queryRow
	Dealloc int64
	Count   int
	Max     int
	Hidden  int
	ResetAt *time.Time
}

// pgssCount counts entries and those this role may not read.
type pgssCount struct {
	N      int `db:"n"`
	Hidden int `db:"hidden"`
}

func (queriesCollector) Sample(ctx context.Context, t *conn.Target, caps conn.Capabilities) (any, error) {
	// The version-appropriate total-time column comes from a fixed allowlist
	// (never user input); %% in the SQL escapes the ILIKE literal.
	//
	// pg_stat_statements is a set-returning function: every row (up to ~4 KB of
	// query text) is materialized in a tuplestore before ORDER BY/LIMIT, and the
	// window sum() OVER () keeps all of them. At the default work_mem=4MB and a
	// few thousand tracked statements that is several MB of temp file per pgbot
	// run — landing inside pgbot's own sample window, where the health collector
	// reads it back as temp_bytes_per_sec and the tune rule recommends raising
	// work_mem for it. A transaction-local work_mem keeps this read in memory.
	//
	// Every pg_stat_statements object is addressed by its schema-qualified name
	// (caps.Pgss — discovered from pg_extension at connect). Supabase installs the
	// extension in "extensions", off a read-only role's search_path; the bare
	// name there raised 42P01 while the capability list still said "present"
	// (issue #10). The names are the fixed allowlisted objects, quoted by pggo.QuoteIdentifier.
	// The view's columns follow the EXTENSION version, not the server's, so they
	// are looked up rather than assumed. I/O time is meaningful only when timed.
	cols, _ := queryMany[pgssColumn](ctx, t, `SELECT attname AS name FROM pg_attribute WHERE attrelid = $1::regclass AND attnum > 0`, caps.Pgss("pg_stat_statements"))
	ioExpr, sinceExpr := pgssExpressions(cols)
	rows, err := queryManyLocal[queryRow](ctx, t, []string{"SET LOCAL work_mem = '64MB'"},
		fmt.Sprintf(sqlQueries, caps.StatStatementsTotalCol(), caps.Pgss("pg_stat_statements"), ioExpr, sinceExpr))
	if err != nil {
		return nil, err
	}
	out := queriesSample{Rows: rows}
	// pg_stat_statements(false) — showtext=false, so the count doesn't materialize
	// every row WITH its query text (the same temp-file cost as above, for a count).
	if n, err := queryOne[pgssCount](ctx, t, `SELECT count(*)::int AS n, count(*) FILTER (WHERE queryid IS NULL)::int AS hidden FROM `+caps.Pgss("pg_stat_statements")+`(false)`); err == nil {
		out.Count, out.Hidden = n.N, n.Hidden
	}
	if m, err := scalar[int](ctx, t, `SELECT current_setting('pg_stat_statements.max')::int FROM (VALUES (0)) AS pgbot(probe)`); err == nil {
		out.Max = m
	}
	if caps.VersionNum >= 140000 { // pg_stat_statements_info (dealloc) is PG14+
		out.Dealloc, _ = scalar[int64](ctx, t, `SELECT dealloc FROM `+caps.Pgss("pg_stat_statements_info"))
		out.ResetAt, _ = scalar[*time.Time](ctx, t, `SELECT stats_reset FROM `+caps.Pgss("pg_stat_statements_info"))
	}
	return out, nil
}

type pgssColumn struct {
	Name string `db:"name"`
}

// pgssExpressions picks the I/O-time and entry-age columns this version of
// pg_stat_statements has. The results are fixed strings, never server text.
func pgssExpressions(cols []pgssColumn) (io, since string) {
	has := map[string]bool{}
	for _, c := range cols {
		has[c.Name] = true
	}
	io, since = "NULL::float8", "NULL::timestamptz"
	timed := "CASE WHEN current_setting('track_io_timing') = 'on' THEN %s END"
	switch {
	case has["shared_blk_read_time"]:
		io = fmt.Sprintf(timed, "shared_blk_read_time + shared_blk_write_time")
	case has["blk_read_time"]:
		io = fmt.Sprintf(timed, "blk_read_time + blk_write_time")
	}
	if has["stats_since"] {
		since = "stats_since"
	}
	return io, since
}

func (queriesCollector) Assemble(c *model.Context, caps conn.Capabilities, s sampled, _ time.Duration, _ Options) {
	if !caps.HasStatStatements {
		// A large fraction of first runs (especially RDS/Aurora) land here, so make
		// it a first-class, provider-specific instruction rather than a dead end.
		c.Queries = &model.Queries{Enabled: false, Section: model.Section{
			Exactness: model.ExactnessUnavailable,
			Reason:    "pg_stat_statements not enabled — " + caps.Provider.PgssInstructions(),
		}}
		return
	}
	sm, ok := s.A.(queriesSample)
	if s.Err != nil || !ok {
		c.Queries = &model.Queries{Enabled: true, Section: unavail(s.Err, "pg_stat_statements read failed")}
		return
	}
	rows := sm.Rows
	q := &model.Queries{Enabled: true, Section: model.Section{Exactness: model.ExactnessCumulative},
		PgssDealloc: sm.Dealloc, PgssCount: sm.Count, PgssMax: sm.Max, PgssHidden: sm.Hidden, PgssResetAt: sm.ResetAt}
	if len(rows) > 0 {
		q.TotalExecMS = round2(rows[0].TotalExecAll)
	}
	for _, r := range rows {
		item := model.QueryStat{
			// pgss normalizes DML to $N, but stores UTILITY statements (DO blocks,
			// etc.) verbatim — so the text can still carry real literals (PII).
			// Scrub defensively; placeholder-aware scrubbing keeps $N intact.
			QueryID: r.QueryID, Query: conn.ScrubQueryText(r.Query), Calls: r.Calls,
			TotalMS: round2(r.TotalMS), MeanMS: round4(r.MeanMS), MaxMS: round2(r.MaxMS),
			Rows: r.Rows, WALBytes: r.WalBytes,
			SharedHit: &r.SharedBlksHit, SharedRead: &r.SharedBlksRead, TempBlocks: &r.TempBlks,
			IOMS: round2p(r.IOMS), StatsSince: r.StatsSince,
		}
		if tot := r.SharedBlksHit + r.SharedBlksRead; tot > 0 {
			item.CacheHit = round4p(rate.Ptr(float64(r.SharedBlksHit) / float64(tot)))
		}
		q.Top = append(q.Top, item)
	}
	c.Queries = q
}
