package plan

import (
	"context"
	"math"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/conn"
)

// What a sequential scan does with the table it reads. The rows it reads are the
// table's, not the ones it returns: a plan states only the latter, and a scan
// that returns few rows of a large table is the one an index can save.
const (
	ScanUnknown   = ""          // the size of the table is not known
	ScanSmall     = "small"     // reading all of it is cheap
	ScanSelective = "selective" // most rows are read only to be discarded
	ScanBroad     = "broad"     // a condition that keeps much of the table
	ScanWhole     = "whole"     // no condition: every row is wanted
)

// selectiveShare is the part of a table up to which an index on the condition
// can be expected to pay off.
const selectiveShare = 0.1

// JudgeSeqScan classifies a sequential scan. tableRows is the size of the table,
// 0 or less when unknown; returned is the rows that pass the filter, over all
// parallel workers.
func JudgeSeqScan(tableRows, returned float64, filtered bool) string {
	switch {
	case tableRows <= 0:
		return ScanUnknown
	case tableRows < bigScanRows:
		return ScanSmall
	case !filtered:
		return ScanWhole
	case returned <= selectiveShare*tableRows:
		return ScanSelective
	}
	return ScanBroad
}

// workerShare is how many times the rows of one process a parallel step returns:
// the planner divides by the workers and what the leader can add.
func workerShare(workers float64) float64 {
	return workers + math.Max(0, 1-0.3*workers)
}

// stopsEarly says whether a step passes on that its parent may stop asking for
// rows. A sort, a hash and an aggregate read all of their input first.
func stopsEarly(nodeType string, limited bool) bool {
	switch nodeType {
	case "Limit":
		return true
	case "Sort", "Hash", "Aggregate", "Group", "WindowAgg", "Bitmap Heap Scan":
		return false
	}
	return limited
}

// TableSize is what the catalog knows about a table. Both are estimates of the
// last VACUUM or ANALYZE.
type TableSize struct {
	Schema string  `db:"schema"`
	Name   string  `db:"name"`
	Rows   float64 `db:"rows"` // 0 or less: never analyzed
	Bytes  int64   `db:"bytes"`
}

// Sizes reads the size of tables by name, in every schema. It takes no lock on
// them, so it also answers for a table that is locked.
func Sizes(ctx context.Context, target *conn.Target, names []string) ([]TableSize, error) {
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := target.Pool.Query(ctx, conn.Tag(`
		SELECT n.nspname::text AS schema, c.relname::text AS name, c.reltuples::float8 AS rows,
		       c.relpages::bigint * current_setting('block_size')::bigint AS bytes
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'm') AND c.relname::text = ANY($1)
		ORDER BY 1, 2`), names)
	if err != nil {
		return nil, err
	}
	return pggo.CollectStructs[TableSize](rows)
}

// FillTableRows sets TableRows on the scans of a plan. A name that exists in two
// schemas stays unknown when the plan does not say which one it is.
func FillTableRows(ctx context.Context, target *conn.Target, root *Node) error {
	var names []string
	walk(root, func(n *Node) {
		if n.NodeType == "Seq Scan" {
			names = append(names, n.RelationName)
		}
	})
	sizes, err := Sizes(ctx, target, names)
	if err != nil {
		return err
	}
	walk(root, func(n *Node) {
		var hit []TableSize
		for _, s := range sizes {
			if s.Name == n.RelationName && (n.Schema == "" || n.Schema == s.Schema) {
				hit = append(hit, s)
			}
		}
		if n.NodeType == "Seq Scan" && len(hit) == 1 {
			n.TableRows = hit[0].Rows
		}
	})
	return nil
}
