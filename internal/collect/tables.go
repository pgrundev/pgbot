package collect

import (
	"context"
	_ "embed"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

// relFalse reports whether a reloption boolean string means "off" (autovacuum_enabled=false).
func relFalse(s string) bool {
	switch strings.ToLower(s) {
	case "false", "off", "0", "no":
		return true
	}
	return false
}

// optFloat reads one numeric reloption; nil when it is not set on the table.
func optFloat(opts map[string]string, name string) *float64 {
	v, err := strconv.ParseFloat(opts[name], 64)
	if err != nil {
		return nil
	}
	return &v
}

//go:embed sql/tables.sql
var sqlTables string

//go:embed sql/partitions.sql
var sqlPartitions string

// tables = pg_stat_user_tables plus the total database size.
type tablesCollector struct{}

type tableRow struct {
	Schema             string     `db:"schema"`
	Table              string     `db:"table"`
	TotalBytes         int64      `db:"total_bytes"`
	LiveTuples         int64      `db:"live_tuples"`
	DeadTuples         int64      `db:"dead_tuples"`
	SeqScans           int64      `db:"seq_scans"`
	IndexScans         int64      `db:"index_scans"`
	ModsSinceAnalyze   int64      `db:"mods_since_analyze"`
	Updates            int64      `db:"updates"`
	HotUpdates         int64      `db:"hot_updates"`
	LastAnalyze        *time.Time `db:"last_analyze"`
	LastAutoanalyze    *time.Time `db:"last_autoanalyze"`
	LastVacuum         *time.Time `db:"last_vacuum"`
	LastAutovacuum     *time.Time `db:"last_autovacuum"`
	AutovacuumCount    int64      `db:"autovacuum_count"`
	Inserts            int64      `db:"inserts"`
	Deletes            int64      `db:"deletes"`
	VacuumCount        int64      `db:"vacuum_count"`
	RelTuples          float64    `db:"rel_tuples"`
	RelPages           int64      `db:"rel_pages"`
	XIDAge             *int64     `db:"xid_age"`
	MXIDAge            *int64     `db:"mxid_age"`
	InsertsSinceVacuum *int64     `db:"inserts_since_vacuum"`
	RelAllFrozen       *int64     `db:"rel_all_frozen"`
	StorageOptions     []string   `db:"storage_options"`
	IsTop              bool       `db:"is_top"`
}

type partitionRow struct {
	Schema     string `db:"schema"`
	Table      string `db:"table"`
	Partitions int    `db:"partitions"`
	TotalBytes int64  `db:"total_bytes"`
	LiveTuples int64  `db:"live_tuples"`
	SeqScans   int64  `db:"seq_scans"`
	IndexScans int64  `db:"index_scans"`
}

type tablesSample struct {
	Rows       []tableRow
	DBSize     int64
	Partitions []partitionRow
}

func (tablesCollector) Name() string                     { return "tables" }
func (tablesCollector) Kind() Kind                       { return KindGauge }
func (tablesCollector) Available(conn.Capabilities) bool { return true }

func (tablesCollector) Sample(ctx context.Context, t *conn.Target, _ conn.Capabilities) (any, error) {
	rows, err := queryMany[tableRow](ctx, t, sqlTables)
	if err != nil {
		return nil, err
	}
	size, err := scalar[int64](ctx, t, `SELECT pg_database_size(current_database()) FROM (VALUES (0)) AS pgbot(probe)`)
	if err != nil {
		return nil, err
	}
	out := tablesSample{Rows: rows, DBSize: size}
	// Partition rollup is a pure catalog read; a failure must not sink the section.
	out.Partitions, _ = queryMany[partitionRow](ctx, t, sqlPartitions)
	return out, nil
}

func (tablesCollector) Assemble(c *model.Context, _ conn.Capabilities, s sampled, _ time.Duration, _ Options) {
	ts, ok := s.A.(tablesSample)
	if s.Err != nil || !ok {
		c.Tables = &model.Tables{Section: unavail(s.Err, "pg_stat_user_tables unavailable")}
		return
	}
	tbl := &model.Tables{Section: model.Section{Exactness: model.ExactnessScraped}, DBSizeBytes: ts.DBSize}
	for _, r := range ts.Rows {
		dead := 0.0
		if tot := r.LiveTuples + r.DeadTuples; tot > 0 {
			dead = float64(r.DeadTuples) / float64(tot)
		}
		opts := map[string]string{}
		for _, o := range r.StorageOptions {
			if k, v, ok := strings.Cut(o, "="); ok {
				opts[k] = v
			}
		}
		st := model.TableStat{
			Schema: r.Schema, Name: r.Table, TotalBytes: r.TotalBytes,
			LiveTuples: r.LiveTuples, DeadTuples: r.DeadTuples, DeadRatio: round4(dead),
			SeqScans: r.SeqScans, IndexScans: r.IndexScans, ModsSinceAnalyze: r.ModsSinceAnalyze,
			Updates: r.Updates, HotUpdates: r.HotUpdates,
			LastAnalyze: r.LastAnalyze, LastAutoanalyze: r.LastAutoanalyze,
			LastVacuum: r.LastVacuum, LastAutovac: r.LastAutovacuum,
			AnalyzeScaleOverride:     optFloat(opts, "autovacuum_analyze_scale_factor"),
			AnalyzeThresholdOverride: optFloat(opts, "autovacuum_analyze_threshold"),
			AutovacuumCount:          r.AutovacuumCount, AutovacuumDisabled: relFalse(opts["autovacuum_enabled"]),
			VacuumScaleOverride:     optFloat(opts, "autovacuum_vacuum_scale_factor"),
			VacuumThresholdOverride: optFloat(opts, "autovacuum_vacuum_threshold"),
			Inserts:                 &r.Inserts, Deletes: &r.Deletes, VacuumCount: &r.VacuumCount,
			RelTuples: &r.RelTuples, RelPages: &r.RelPages, RelAllFrozen: r.RelAllFrozen,
			InsertsSinceVacuum: r.InsertsSinceVacuum, XIDAge: r.XIDAge, MXIDAge: r.MXIDAge,
		}
		if len(opts) > 0 {
			st.StorageOptions = opts
		}
		if r.IsTop {
			tbl.Top = append(tbl.Top, st)
		} else {
			tbl.Watch = append(tbl.Watch, st)
		}
	}
	for _, p := range ts.Partitions {
		tbl.Partitioned = append(tbl.Partitioned, model.PartitionRollup{
			Schema: p.Schema, Name: p.Table, Partitions: p.Partitions, TotalBytes: p.TotalBytes,
			LiveTuples: p.LiveTuples, SeqScans: p.SeqScans, IndexScans: p.IndexScans,
		})
	}
	c.Tables = tbl
}
