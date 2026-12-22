package plan

import (
	"fmt"
	"strings"
)

// Tree renders the plan as indented text, close to EXPLAIN's own layout. Times
// are labelled for what they are: "incl" covers the step and everything below
// it over all loops, "own" is what is left without the children.
func (d *Document) Tree() string {
	var b strings.Builder
	d.Root.Walk(func(n *DocNode, depth int) {
		pad := strings.Repeat("   ", depth)
		arrow := ""
		if depth > 0 {
			arrow = "-> "
		}
		var facts []string
		add := func(f string, a ...any) { facts = append(facts, fmt.Sprintf(f, a...)) }
		switch {
		case n.ActualRows != nil:
			add("rows %s (estimated %s)", count(n.ActualRows), count(n.PlanRows))
			if n.Loops() > 1 {
				add("loops %s", count(n.ActualLoops))
			}
		case n.ActualLoops != nil && *n.ActualLoops == 0:
			add("never executed")
		case n.PlanRows != nil:
			add("rows ~%s", count(n.PlanRows))
		}
		if t := n.InclusiveMS(); t != nil && val(n.ActualLoops) > 0 {
			add("%.3g ms incl", *t)
			if own := n.OwnMS(); own != nil && len(n.Children) > 0 {
				add("%.3g ms own", *own)
			}
		} else if n.ActualLoops == nil && n.TotalCost != nil {
			add("cost %.2f", *n.TotalCost)
		}
		if n.Spilled() {
			add("spilled to disk")
		}
		fmt.Fprintf(&b, "%s%s%s", pad, arrow, n.Label())
		if n.Parent == "InitPlan" || n.Parent == "SubPlan" {
			fmt.Fprintf(&b, " [%s]", firstNonEmpty(n.Subplan, n.Parent))
		}
		if len(facts) > 0 {
			fmt.Fprintf(&b, "  (%s)", strings.Join(facts, ", "))
		}
		b.WriteByte('\n')
		detail := func(k, v string) {
			if v != "" {
				fmt.Fprintf(&b, "%s      %s: %s\n", pad, k, v)
			}
		}
		detail("Index Cond", n.IndexCond)
		detail("Hash Cond", n.HashCond)
		detail("Merge Cond", n.MergeCond)
		detail("Join Filter", n.JoinFilter)
		detail("Filter", n.Filter)
		if n.RowsRemovedFilter != nil && *n.RowsRemovedFilter > 0 {
			detail("Rows removed by filter", count(n.RowsRemovedFilter)+" per loop")
		}
		detail("Sort Key", strings.Join(n.SortKey, ", "))
		detail("Group Key", strings.Join(n.GroupKey, ", "))
	})
	return b.String()
}

func count(f *float64) string {
	if f == nil {
		return "unknown"
	}
	if *f < 10_000 {
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", *f), "0"), ".")
	}
	return HumanRows(*f)
}
