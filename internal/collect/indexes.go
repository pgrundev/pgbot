package collect

import (
	"context"
	_ "embed"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

//go:embed sql/indexes.sql
var sqlIndexes string

//go:embed sql/redundant_indexes.sql
var sqlRedundantIndexes string

//go:embed sql/unindexed_fks.sql
var sqlUnindexedFKs string

//go:embed sql/index_catalog.sql
var sqlIndexCatalog string

// maxCatalogIndexes bounds the advisor catalogue (the query reads one more).
const maxCatalogIndexes = 200

// indexes = pg_stat_user_indexes. Zero-scan, non-trivial indexes that don't
// back a primary key or unique constraint become the unused-index finding.
type indexesCollector struct{}

type indexRow struct {
	Schema          string   `db:"schema"`
	Table           string   `db:"table"`
	Index           string   `db:"index"`
	Scans           int64    `db:"scans"`
	Bytes           int64    `db:"bytes"`
	Definition      string   `db:"definition"`
	Method          string   `db:"method"`
	IsPrimary       bool     `db:"is_primary"`
	IsUnique        bool     `db:"is_unique"`
	IsExclusion     bool     `db:"is_exclusion"`
	IsReplident     bool     `db:"is_replident"`
	IsPartial       bool     `db:"is_partial"`
	IsExpression    bool     `db:"is_expression"`
	BacksConstraint bool     `db:"backs_constraint"`
	Columns         []string `db:"columns"`
}

func (indexesCollector) Name() string                     { return "indexes" }
func (indexesCollector) Kind() Kind                       { return KindGauge }
func (indexesCollector) Available(conn.Capabilities) bool { return true }

type redundantRow struct {
	Schema    string `db:"schema"`
	Table     string `db:"table"`
	Redundant string `db:"redundant_index"`
	Covering  string `db:"covering_index"`
	Bytes     int64  `db:"redundant_bytes"`
}

type fkRow struct {
	Schema      string   `db:"schema"`
	Table       string   `db:"child_table"`
	Constraint  string   `db:"constraint_name"`
	ChildBytes  int64    `db:"child_bytes"`
	FKColumns   string   `db:"fk_columns"`
	Names       []string `db:"column_names"`
	Partitioned bool     `db:"partitioned"`
}

type indexDetailRow struct {
	Schema     string     `db:"schema"`
	Table      string     `db:"table"`
	Index      string     `db:"index"`
	Method     string     `db:"method"`
	Keys       []string   `db:"keys"`
	Options    []string   `db:"options"`
	Opclasses  []string   `db:"opclasses"`
	Collations []string   `db:"collations"`
	Include    []string   `db:"include"`
	Predicate  string     `db:"predicate"`
	Expression bool       `db:"is_expression"`
	Unique     bool       `db:"is_unique"`
	Primary    bool       `db:"is_primary"`
	Replident  bool       `db:"is_replident"`
	Constraint string     `db:"constraint_name"`
	Valid      bool       `db:"is_valid"`
	Scans      int64      `db:"scans"`
	LastScan   *time.Time `db:"last_scan"`
	Definition string     `db:"definition"`
	Bytes      int64      `db:"bytes"`
}

// nonBlank drops a per-key list that only says "default" for every key.
func nonBlank(ss []string) []string {
	for _, s := range ss {
		if s != "" {
			return ss
		}
	}
	return nil
}

type indexesSample struct {
	Catalog   []indexDetailRow
	Rows      []indexRow
	Redundant []redundantRow
	FKs       []fkRow
	Total     int // count of ALL user indexes, not just the scanned window
}

func (indexesCollector) Sample(ctx context.Context, t *conn.Target, _ conn.Capabilities) (any, error) {
	rows, err := queryMany[indexRow](ctx, t, sqlIndexes)
	if err != nil {
		return nil, err
	}
	out := indexesSample{Rows: rows}
	// indexes.sql is LIMIT 200 (the largest, for the list). Total is the real
	// user-index count so the report says "398 total" not "200 total"; anything
	// unused below the 200-largest cut is small and out of scope for the finding.
	out.Total, _ = scalar[int](ctx, t, `SELECT count(*)::int FROM pg_stat_user_indexes, (VALUES (0)) AS pgbot(probe)`)
	// Redundant-index and unindexed-FK detection are pure catalog reads; a failure
	// in either must not sink the whole indexes section (it degrades to no list).
	out.Redundant, _ = queryMany[redundantRow](ctx, t, sqlRedundantIndexes)
	out.FKs, _ = queryMany[fkRow](ctx, t, sqlUnindexedFKs)
	out.Catalog, _ = queryMany[indexDetailRow](ctx, t, sqlIndexCatalog)
	return out, nil
}

func (indexesCollector) Assemble(c *model.Context, _ conn.Capabilities, s sampled, _ time.Duration, _ Options) {
	sm, ok := s.A.(indexesSample)
	if s.Err != nil || !ok {
		c.Indexes = &model.Indexes{Section: unavail(s.Err, "pg_stat_user_indexes unavailable")}
		return
	}
	rows := sm.Rows
	total := sm.Total
	if total == 0 {
		total = len(rows) // count query failed — fall back to what we scanned
	}
	idx := &model.Indexes{Section: model.Section{Exactness: model.ExactnessScraped}, Total: total, Scanned: len(rows)}
	if len(sm.Catalog) > maxCatalogIndexes {
		sm.Catalog, idx.CatalogTruncated = sm.Catalog[:maxCatalogIndexes], true
	}
	for _, r := range sm.Catalog {
		idx.Catalog = append(idx.Catalog, model.IndexDetail{
			Schema: r.Schema, Table: r.Table, Name: r.Index, Method: r.Method, Keys: r.Keys,
			Options: nonBlank(r.Options), Opclasses: nonBlank(r.Opclasses), Collations: nonBlank(r.Collations),
			Include: r.Include, Predicate: r.Predicate, Expression: r.Expression, Unique: r.Unique, Primary: r.Primary,
			ReplicaIdentity: r.Replident, Constraint: r.Constraint, Valid: r.Valid,
			Scans: r.Scans, LastScan: r.LastScan, Bytes: r.Bytes, Definition: r.Definition,
		})
	}
	for _, r := range sm.Redundant {
		idx.Redundant = append(idx.Redundant, model.RedundantIndex{
			Schema: r.Schema, Table: r.Table, Name: r.Redundant, CoveredBy: r.Covering, Bytes: r.Bytes,
		})
	}
	for _, r := range sm.FKs {
		idx.UnindexedFKs = append(idx.UnindexedFKs, model.UnindexedFK{
			Schema: r.Schema, Table: r.Table, Constraint: r.Constraint, Columns: r.FKColumns, ChildBytes: r.ChildBytes,
			ColumnNames: r.Names, Partitioned: r.Partitioned,
		})
	}
	for _, r := range rows {
		st := model.IndexStat{
			Schema: r.Schema, Table: r.Table, Name: r.Index, Scans: r.Scans, Bytes: r.Bytes,
			Definition: r.Definition, Columns: r.Columns, Method: r.Method,
			Unique: r.IsUnique, Primary: r.IsPrimary, Partial: r.IsPartial, Expression: r.IsExpression,
		}
		// An index that enforces ANY constraint (PK, UNIQUE, EXCLUSION, or a FK's
		// referenced key), or that is the table's REPLICA IDENTITY, can't be dropped,
		// so it is never "unused" no matter its scan count. backs_constraint
		// (pg_constraint.conindid) covers the constraints; is_primary/is_unique/
		// is_exclusion are belt-and-suspenders; is_replident guards logical
		// replication + UPDATE/DELETE row identity (a replica-identity index shows
		// zero scans on the primary but dropping it breaks replication).
		constraintBacked := r.BacksConstraint || r.IsPrimary || r.IsUnique || r.IsExclusion || r.IsReplident
		if r.Scans == 0 && r.Bytes > 16384 && !constraintBacked && len(idx.Unused) < 50 {
			idx.Unused = append(idx.Unused, st)
		}
		if len(idx.Largest) < 10 {
			idx.Largest = append(idx.Largest, st) // rows arrive largest-first
		}
	}
	c.Indexes = idx
}
