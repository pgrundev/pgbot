package plan

import (
	"fmt"
	"strings"
)

// Observation levels. Warn is "the planner expects this to be expensive"; Info
// is "worth knowing, probably fine".
const (
	LevelWarn = "warn"
	LevelInfo = "info"
)

// Observation is one deterministic remark about the plan's shape, derived from
// the planner's estimates only.
type Observation struct {
	Level string
	Text  string
}

// Thresholds on planner row estimates. They are deliberately coarse: the point
// is to flag the shapes that are expensive at scale, not to grade every node.
const (
	bigScanRows  = 10_000 // a sequential scan that reads this many rows is worth a look
	bigOuterRows = 1_000  // a nested loop repeating its inner side this many times is worth a look
	bigSortRows  = 10_000
)

// Observe walks the tree and returns the observations, warnings first, in the
// order the nodes appear.
func Observe(root *Node) []Observation {
	var warn, info []Observation
	add := func(o Observation) {
		if o.Level == LevelWarn {
			warn = append(warn, o)
		} else {
			info = append(info, o)
		}
	}
	var visit func(n *Node, limited bool, workers int)
	visit = func(n *Node, limited bool, workers int) {
		switch n.NodeType {
		case "Seq Scan":
			if o, ok := observeSeqScan(n, limited, workers); ok {
				add(o)
			}
		case "Nested Loop":
			if len(n.Plans) == 2 {
				outer, inner := &n.Plans[0], &n.Plans[1]
				switch {
				case outer.PlanRows < bigOuterRows || !isScan(inner):
				case inner.IndexName != "" && inner.IndexCond != "":
					add(Observation{LevelInfo, fmt.Sprintf("Nested Loop repeats an index lookup on %s once per outer row — about %s times. Each is cheap; if the total is not, a hash join or fewer outer rows would help, not another index.",
						inner.target(), HumanRows(outer.PlanRows))})
				default:
					add(Observation{LevelWarn, fmt.Sprintf("Nested Loop repeats a %s on %s once per outer row — about %s times. An index on the join column of %s, or a hash join, would avoid that.",
						inner.NodeType, inner.target(), HumanRows(outer.PlanRows), inner.target())})
				}
			}
		case "Index Scan", "Index Only Scan", "Bitmap Heap Scan":
			if n.Filter != "" {
				idx := n.IndexName
				if idx == "" && len(n.Plans) > 0 {
					idx = n.Plans[0].IndexName
				}
				add(Observation{LevelInfo, fmt.Sprintf("The scan via %s on %s applies %s after the index lookup, so some rows are fetched and then discarded. Adding those columns to the index would skip them.", idx, n.target(), n.Filter)})
			}
		case "Sort":
			if n.PlanRows >= bigSortRows {
				add(Observation{LevelInfo, fmt.Sprintf("Sort of about %s rows by %s. An index ordered the same way would let the planner read rows pre-sorted and skip this step.", HumanRows(n.PlanRows), strings.Join(n.SortKey, ", "))})
			}
		}
		if n.WorkersPlanned > 0 {
			workers = n.WorkersPlanned
		}
		for i := range n.Plans {
			visit(&n.Plans[i], stopsEarly(n.NodeType, limited), workers)
		}
	}
	visit(root, false, 0)
	return append(warn, info...)
}

// observeSeqScan judges a sequential scan by what it reads. The rows it returns
// say nothing about that: with a selective filter they are few however large the
// table is. Without the table's size only a large result shows a large table.
func observeSeqScan(n *Node, limited bool, workers int) (Observation, bool) {
	returned := n.PlanRows
	if n.ParallelAware && workers > 0 {
		returned *= workerShare(float64(workers))
	}
	reads := fmt.Sprintf("reads the whole table, about %s rows,", HumanRows(n.TableRows))
	if limited {
		reads = fmt.Sprintf("reads the table until it has enough rows, at worst all %s,", HumanRows(n.TableRows))
	}
	text := ""
	switch JudgeSeqScan(n.TableRows, returned, n.Filter != "") {
	case ScanSmall:
		return Observation{}, false
	case ScanSelective:
		text = fmt.Sprintf("Seq Scan on %s %s and the planner expects %s to pass the filter %s. An index on the filter's columns could let it skip most of the table.",
			n.target(), reads, rows(returned), n.Filter)
	case ScanBroad:
		text = fmt.Sprintf("Seq Scan on %s %s and the planner expects about %s of them to pass the filter %s. That is too large a part of the table for an index on the filter to save much.",
			n.target(), reads, HumanRows(returned), n.Filter)
	case ScanWhole:
		text = fmt.Sprintf("Seq Scan on %s %s and has no condition that an index could use.", n.target(), reads)
	default:
		if returned < bigScanRows {
			return Observation{}, false
		}
		text = fmt.Sprintf("Seq Scan on %s reads the whole table; the planner expects about %s rows back.", n.target(), HumanRows(returned))
		if n.Filter != "" {
			text += fmt.Sprintf(" Rows are filtered by %s after being read — if that filter is selective, an index on its columns could let the planner skip most of the table.", n.Filter)
		}
	}
	return Observation{LevelWarn, text}, true
}

func isScan(n *Node) bool {
	switch n.NodeType {
	case "Seq Scan", "Index Scan", "Index Only Scan", "Bitmap Heap Scan", "Tid Scan", "Foreign Scan":
		return true
	}
	return false
}

func walk(n *Node, fn func(*Node)) {
	fn(n)
	for i := range n.Plans {
		walk(&n.Plans[i], fn)
	}
}
