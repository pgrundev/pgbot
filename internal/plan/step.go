package plan

import "math"

// Step is the step of a plan that takes the most time, or without measured times
// the one the planner expects to cost the most.
type Step struct {
	Node *DocNode
	// Measured: Share is of the run time. Otherwise it is of the estimated cost.
	Measured bool
	Share    float64 // 0..1
	OwnMS    *float64
	// RowsRead is what the step takes in, RowsReturned what it hands on, over all
	// loops and workers. RowsRead is nil when the plan does not tell: an estimate
	// states no rows that a filter removes. See also SeqScanReads.
	RowsRead     *float64
	RowsReturned *float64
	// Limited: a LIMIT above can end the step early.
	Limited bool
	// Loops is how often the step runs.
	Loops float64
}

// Name is the table the step reads, "" when it reads none.
func (s *Step) Name() string { return s.Node.Name() }

type stepWalk struct {
	node    *DocNode
	limited bool
	workers float64
	loops   float64 // estimated
	own     float64 // estimated cost of its own
}

// TopStep finds the slowest step of an executed plan, or the largest of an
// estimated one. nil for a plan without costs.
func (d *Document) TopStep() *Step {
	if d == nil || d.Root == nil {
		return nil
	}
	var steps []stepWalk
	collectSteps(d.Root, val(d.Root.TotalCost), 1, false, 0, &steps)

	best, total := -1, 0.0
	measured := d.Mode == ModeExecuted
	for _, s := range steps {
		if s.node.OwnMS() == nil && val(s.node.ActualLoops) > 0 {
			measured = false // a gap could hide the slowest step
		}
	}
	size := func(s stepWalk) float64 {
		if measured {
			return val(s.node.OwnMS())
		}
		return s.own
	}
	for i, s := range steps {
		total += size(s)
		if best < 0 || size(s) > size(steps[best]) {
			best = i
		}
	}
	if total <= 0 {
		return nil
	}
	w := steps[best]
	n := w.node
	out := &Step{Node: n, Measured: measured, Share: size(w) / total, Limited: w.limited, Loops: w.loops}
	if measured {
		out.OwnMS = n.OwnMS()
	}
	if d.Mode == ModeExecuted {
		out.Loops = val(n.ActualLoops)
		returned := val(n.ActualRows) * out.Loops
		out.RowsReturned = &returned
		read := 0.0
		if n.Relation != "" {
			read = returned + (val(n.RowsRemovedFilter)+val(n.RowsRemovedCheck))*out.Loops
		} else {
			for _, c := range n.Children {
				read += val(c.ActualRows) * val(c.ActualLoops)
			}
		}
		if n.Relation != "" || len(n.Children) > 0 {
			out.RowsRead = &read
		}
		return out
	}
	returned := math.Round(estimatedRows(n, w.workers) * w.loops)
	out.RowsReturned = &returned
	switch {
	case n.Relation != "" && n.Type != "Seq Scan" && n.Filter == "":
		out.RowsRead = &returned
	case n.Relation == "" && len(n.Children) > 0:
		read := 0.0
		for _, c := range n.Children {
			read += estimatedRows(c, w.workers)
		}
		read = math.Round(read * w.loops)
		out.RowsRead = &read
	}
	return out
}

// SeqScanReads is what an estimated sequential scan reads: its table, every time
// it runs.
func (s *Step) SeqScanReads(tableRows float64) {
	if s.Node.Type == "Seq Scan" && s.RowsRead == nil && tableRows > 0 {
		v := tableRows * math.Max(1, s.Loops)
		s.RowsRead = &v
	}
}

func estimatedRows(n *DocNode, workers float64) float64 {
	if n.ParallelAware && workers > 0 {
		return val(n.PlanRows) * workerShare(workers)
	}
	return val(n.PlanRows)
}

// collectSteps splits the cost of a step, over all its loops, into its own and
// that of its children. Costs nest, but not exactly: a LIMIT pays for a part of
// its input, and the inner side of a loop is paid for once per outer row.
func collectSteps(n *DocNode, cost, loops float64, limited bool, workers float64, out *[]stepWalk) {
	if w := val(n.WorkersPlanned); w > 0 {
		workers = w
	}
	at := len(*out)
	*out = append(*out, stepWalk{node: n, limited: limited, workers: workers, loops: loops})
	costs, runs, sum := make([]float64, len(n.Children)), make([]float64, len(n.Children)), 0.0
	outer := 1.0
	for i, c := range n.Children {
		runs[i] = 1
		if n.Type == "Nested Loop" && c.Parent == "Inner" && c.Type != "Materialize" {
			runs[i] = math.Max(1, outer)
		}
		if c.Parent == "Outer" {
			outer = val(c.PlanRows)
		}
		costs[i] = val(c.TotalCost) * runs[i] * loops
		sum += costs[i]
	}
	scale := 1.0
	if sum > cost && sum > 0 {
		scale = cost / sum
	}
	for i, c := range n.Children {
		collectSteps(c, costs[i]*scale, loops*runs[i], stopsEarly(n.Type, limited), workers, out)
	}
	(*out)[at].own = math.Max(0, cost-sum*scale)
}
