package plan

import (
	"fmt"
	"math"
	"strings"
)

// Thresholds for remarks on an executed plan.
const (
	missFactor     = 100    // estimated vs actual rows
	missRows       = 1000   // and at least this many rows in question
	discardRows    = 10_000 // rows read and thrown away by a filter
	discardFactor  = 10     // and this many per row kept
	repeatLoops    = 10_000 // one step repeated this often
	repeatOwnShare = 0.3    // while taking this share of the run time
)

// Finding is one deterministic remark about an executed plan.
type Finding struct {
	Rule, Title, Object, Step, Next string
	Values                          []Value
}

// Value is one number behind a Finding.
type Value struct {
	Name, Unit string
	Value      float64
}

func val(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// Loops is how often the step ran; 1 for an estimated plan.
func (n *DocNode) Loops() float64 { return math.Max(1, val(n.ActualLoops)) }

// Name is schema.relation, or "" for a step that reads no table.
func (n *DocNode) Name() string {
	if n.Relation != "" && n.Schema != "" {
		return n.Schema + "." + n.Relation
	}
	return n.Relation
}

// Label is the step in one line, close to EXPLAIN's own text.
func (n *DocNode) Label() string {
	var b strings.Builder
	switch {
	case n.Type == "ModifyTable" && n.Operation != "":
		b.WriteString(n.Operation)
	case n.Type == "Aggregate" && n.Strategy == "Hashed":
		b.WriteString("HashAggregate")
	case n.Type == "Aggregate" && n.Strategy == "Sorted":
		b.WriteString("GroupAggregate")
	default:
		b.WriteString(n.Type)
	}
	if n.JoinType != "" && n.JoinType != "Inner" {
		b.WriteString(" (" + strings.ToLower(n.JoinType) + ")")
	}
	if n.ScanDirection == "Backward" {
		b.WriteString(" Backward")
	}
	if n.Index != "" {
		b.WriteString(" using " + n.Index)
	}
	if name := n.Name(); name != "" {
		b.WriteString(" on " + name)
	} else if n.CTE != "" {
		b.WriteString(" on " + n.CTE)
	}
	if n.Alias != "" && n.Alias != n.Relation {
		b.WriteString(" " + n.Alias)
	}
	return b.String()
}

// InclusiveMS is the time spent in the step and everything below it, over all
// loops. nil when timing was off. Under Gather, loops count every worker, so the
// figure is worker time, not elapsed time.
func (n *DocNode) InclusiveMS() *float64 {
	if n.ActualTotalMS == nil {
		return nil
	}
	v := *n.ActualTotalMS * val(n.ActualLoops)
	return &v
}

// OwnMS subtracts the children's inclusive time — the only valid way to rank
// steps, since inclusive times nest. nil when it cannot be derived: no timing,
// or parallel workers and subplans whose clocks do not add up.
func (n *DocNode) OwnMS() *float64 {
	total := n.InclusiveMS()
	if total == nil || n.WorkersPlanned != nil {
		return nil
	}
	own := *total
	for _, c := range n.Children {
		if c.Parent == "InitPlan" || c.Parent == "SubPlan" || c.InclusiveMS() == nil {
			return nil
		}
		own -= *c.InclusiveMS()
	}
	if own < -0.01**total {
		return nil
	}
	own = math.Max(0, own)
	return &own
}

// Spilled reports a step that wrote temporary files itself.
func (n *DocNode) Spilled() bool {
	return n.SpaceType == "Disk" || val(n.HashBatches) > 1 || val(n.DiskUsageKB) > 0
}

// missed compares planned with actual rows per loop. belowLimit: the step may
// have been stopped early, so fewer rows than planned proves nothing.
func (n *DocNode) missed(belowLimit bool) (factor float64, ok bool) {
	if n.PlanRows == nil || n.ActualRows == nil || val(n.ActualLoops) == 0 {
		return 0, false
	}
	est, act := math.Max(1, *n.PlanRows), math.Max(1, *n.ActualRows)
	if act < est && belowLimit {
		return 0, false
	}
	factor = math.Max(est/act, act/est)
	return factor, factor >= missFactor && math.Max(est, act)*n.Loops() >= missRows
}

// Observations are the remarks an executed plan supports. An estimated plan has
// none: there is nothing to hold its guesses against.
func (d *Document) Observations() (out []Finding) {
	if d.Mode != ModeExecuted {
		return nil
	}
	total := val(d.DurationMS)
	if total == 0 {
		total = val(d.Root.InclusiveMS())
	}
	var visit func(n *DocNode, limited bool) (missBelow bool)
	visit = func(n *DocNode, limited bool) bool {
		// EXISTS stops its subplan at the first row.
		limited = limited || n.Parent == "SubPlan" || n.Parent == "InitPlan"
		below := limited || n.Type == "Limit" || strings.Contains(n.JoinType, "Semi") || strings.Contains(n.JoinType, "Anti") || n.Type == "Merge Join"
		miss := false
		for _, c := range n.Children {
			miss = visit(c, below && n.Type != "Sort" && n.Type != "Hash" && n.Type != "Aggregate") || miss
		}
		add := func(rule, title, next string, vals ...Value) {
			out = append(out, Finding{Rule: rule, Title: title, Object: n.Name(), Step: n.Label(), Next: next, Values: vals})
		}
		// Report a misestimate where it starts, not at every step above it.
		if f, ok := n.missed(limited); ok && !miss {
			miss = true
			add("estimate_miss", fmt.Sprintf("%s: the planner's row estimate is off by %.0f times", n.Label(), f),
				"Refresh statistics with ANALYZE. If the estimate stays wrong, columns in the condition are probably correlated: consider CREATE STATISTICS.",
				Value{"estimated rows per loop", "rows", *n.PlanRows}, Value{"actual rows per loop", "rows", *n.ActualRows}, Value{"loops", "loops", n.Loops()})
		}
		if n.Spilled() {
			vals := []Value{}
			if n.SpaceUsedKB != nil && n.SpaceType == "Disk" {
				vals = append(vals, Value{"disk used", "kB", *n.SpaceUsedKB})
			}
			if n.HashBatches != nil {
				vals = append(vals, Value{"hash batches", "batches", *n.HashBatches})
			}
			if n.DiskUsageKB != nil {
				vals = append(vals, Value{"disk used", "kB", *n.DiskUsageKB})
			}
			add("spill", n.Label()+" did not fit in work_mem and used temporary files",
				"Check whether the row count is right first. An index can replace a sort; otherwise raise work_mem for this query only.", vals...)
		}
		// Only a table's own filter: HAVING and the like discard rows that had to be made.
		if removed := val(n.RowsRemovedFilter) * n.Loops(); n.Relation != "" && removed >= discardRows && removed >= discardFactor*math.Max(1, val(n.ActualRows)*n.Loops()) {
			add("filter_discard", fmt.Sprintf("%s reads %s rows only to discard them", n.Label(), HumanRows(removed)),
				"If the filter is selective in general, an index on its columns would avoid reading those rows. Run pgbot advise to have the planner check one.",
				Value{"rows discarded", "rows", removed}, Value{"rows kept", "rows", val(n.ActualRows) * n.Loops()})
		}
		if own := n.OwnMS(); own != nil && n.Loops() >= repeatLoops && total > 0 && *own >= repeatOwnShare*total {
			add("repeated_step", fmt.Sprintf("%s runs %s times", n.Label(), HumanRows(n.Loops())),
				"Each run is cheap, the number of runs is not. A hash or merge join, or a batch lookup, would avoid the repetition; check why the planner expected fewer rows.",
				Value{"loops", "loops", n.Loops()}, Value{"own time", "ms", *own})
		}
		return miss
	}
	visit(d.Root, false)
	return out
}
