package plan

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// What a comparison of two plans concludes.
const (
	DiffStructure = "structure_changed"
	DiffTiming    = "timing_changed" // same structure, different measured time
	DiffSame      = "unchanged"
	DiffUnknown   = "same_structure_timing_unknown"
)

// timingStep is the change in elapsed time that counts, given one run a side.
const timingStep = 1.5

// Diff compares two plans of what should be the same statement.
type Diff struct {
	Result     string       `json:"result"`
	Before     string       `json:"before"` // plan ids
	After      string       `json:"after"`
	SameQuery  *bool        `json:"same_query,omitempty"` // absent when a plan has no query id
	DurationMS *Pair        `json:"duration_ms,omitempty"`
	Changes    []DiffChange `json:"changes"`
	Missing    []string     `json:"missing,omitempty"` // evidence a side lacks, so it was not compared
	Caution    string       `json:"caution"`
}

type Pair struct {
	Before float64 `json:"before"`
	After  float64 `json:"after"`
}

// DiffChange is one difference. Aspect is one of scan, join, step, index,
// condition, estimate, rows, loops, buffers, spill, settings.
type DiffChange struct {
	Aspect string `json:"aspect"`
	Object string `json:"object,omitempty"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// Compare explains what changed from a to b.
func Compare(a, b *Document) *Diff {
	d := &Diff{Before: a.PlanID, After: b.PlanID, Changes: []DiffChange{},
		Caution: "one capture per side: parameter values, cache state and load may differ, so timing here is an indication, not a benchmark"}
	if a.QueryID != "" && b.QueryID != "" {
		same := a.QueryID == b.QueryID
		d.SameQuery = &same
	}
	add := func(aspect, object, x, y string) {
		if x != y {
			d.Changes = append(d.Changes, DiffChange{aspect, object, orNone(x), orNone(y)})
		}
	}
	sa, sb := summarize(a), summarize(b)
	for _, k := range keys(sa.scans, sb.scans) {
		add("scan", k, strings.Join(sa.scans[k], " + "), strings.Join(sb.scans[k], " + "))
	}
	for _, k := range keys(sa.joins, sb.joins) {
		add("join", k, strings.Join(sa.joins[k], " + "), strings.Join(sb.joins[k], " + "))
	}
	add("step", "", strings.Join(sa.steps, ", "), strings.Join(sb.steps, ", "))
	add("index", "", strings.Join(sa.indexes, ", "), strings.Join(sb.indexes, ", "))
	add("condition", "", strings.Join(sa.sorts, "; "), strings.Join(sb.sorts, "; "))
	structural := a.StructureHash != b.StructureHash
	for _, k := range keys(a.Settings, b.Settings) {
		add("settings", k, a.Settings[k], b.Settings[k])
	}

	// Per table: only when it is read once on each side, so the steps pair up.
	for _, k := range keys(sa.nodes, sb.nodes) {
		x, y := sa.nodes[k], sb.nodes[k]
		if len(x) != 1 || len(y) != 1 {
			continue
		}
		m, n := x[0], y[0]
		add("condition", k, conditions(m), conditions(n))
		far(add, "estimate", k, m.PlanRows, n.PlanRows, "rows estimated per loop", 2)
		if a.Mode == ModeExecuted && b.Mode == ModeExecuted {
			far(add, "rows", k, m.ActualRows, n.ActualRows, "rows per loop", 2)
			far(add, "loops", k, m.ActualLoops, n.ActualLoops, "loops", 2)
			for _, side := range []struct {
				n     *DocNode
				which string
			}{{m, "before"}, {n, "after"}} {
				if f, ok := side.n.missed(true); ok {
					d.Changes = append(d.Changes, DiffChange{"estimate", k + " (" + side.which + ")",
						fmt.Sprintf("%.0f rows estimated", *side.n.PlanRows), fmt.Sprintf("%.0f actual, off by %.0f times", *side.n.ActualRows, f)})
				}
			}
		}
	}
	missing := func(what string, x, y bool) bool {
		switch {
		case !x && !y:
			d.Missing = append(d.Missing, "neither plan has "+what)
		case !x:
			d.Missing = append(d.Missing, "the first plan has no "+what)
		case !y:
			d.Missing = append(d.Missing, "the second plan has no "+what)
		default:
			return false
		}
		return true
	}
	if !missing("actual row counts (it was only estimated)", a.Mode == ModeExecuted, b.Mode == ModeExecuted) {
		add("spill", "", spillText(a), spillText(b))
	}
	if !missing("buffer counts", a.HasBuffers, b.HasBuffers) {
		// The root's counters already include every step below it.
		far(add, "buffers", "shared blocks", plus(a.Root.SharedHit, a.Root.SharedRead), plus(b.Root.SharedHit, b.Root.SharedRead), "blocks", 1.5)
		far(add, "buffers", "blocks read from outside shared buffers", a.Root.SharedRead, b.Root.SharedRead, "blocks", 1.5)
		far(add, "buffers", "temporary blocks", plus(a.Root.TempRead, a.Root.TempWritten), plus(b.Root.TempRead, b.Root.TempWritten), "blocks", 1.5)
	}
	ta, tb := elapsed(a), elapsed(b)
	timingKnown := !missing("a measured duration", ta != nil, tb != nil)
	if timingKnown {
		d.DurationMS = &Pair{*ta, *tb}
	}
	ratio := 1.0
	if timingKnown && *ta > 0 && *tb > 0 {
		ratio = math.Max(*ta / *tb, *tb / *ta)
	}
	switch {
	case structural:
		d.Result = DiffStructure
	case !timingKnown:
		d.Result = DiffUnknown
	case ratio >= timingStep:
		d.Result = DiffTiming
	default:
		d.Result = DiffSame
	}
	return d
}

func elapsed(d *Document) *float64 {
	if d.DurationMS != nil {
		return d.DurationMS
	}
	return d.Root.InclusiveMS()
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// far adds a numeric difference when the two sides differ by the factor.
func far(add func(a, o, x, y string), aspect, object string, x, y *float64, unit string, factor float64) {
	if x == nil || y == nil || math.Abs(*x-*y) < 1 {
		return
	}
	lo, hi := math.Max(1, math.Min(*x, *y)), math.Max(*x, *y)
	if hi/lo >= factor {
		add(aspect, object, fmt.Sprintf("%.0f %s", *x, unit), fmt.Sprintf("%.0f %s", *y, unit))
	}
}

type summary struct {
	scans, joins map[string][]string
	steps        []string
	sorts        []string
	indexes      []string
	nodes        map[string][]*DocNode
}

// summarize reduces a tree to comparable parts: how each table is read, how
// each set of tables is joined, and which other steps there are.
func summarize(d *Document) summary {
	s := summary{scans: map[string][]string{}, joins: map[string][]string{}, nodes: map[string][]*DocNode{}}
	d.Root.Walk(func(n *DocNode, _ int) {
		// The schema is only printed by some captures, so tables go by bare name.
		switch {
		case n.Relation != "" && strings.Contains(n.Type, "Scan"):
			how := n.Type
			if ix := indexUnder(n); ix != "" {
				how += " using " + ix
			}
			s.scans[n.Relation] = append(s.scans[n.Relation], how)
			s.nodes[n.Relation] = append(s.nodes[n.Relation], n)
		case strings.Contains(n.Type, "Join") || n.Type == "Nested Loop":
			k := strings.Join(relations(n), " + ")
			s.joins[k] = append(s.joins[k], n.Type)
		case n.Type != "Bitmap Index Scan" && n.Type != "BitmapAnd" && n.Type != "BitmapOr" && n.Type != "Hash":
			s.steps = append(s.steps, strings.TrimSpace(n.Strategy+" "+n.Type))
			if len(n.SortKey) > 0 {
				s.sorts = append(s.sorts, "sort by "+strings.Join(n.SortKey, ", "))
			}
		}
		if n.Index != "" && !slices.Contains(s.indexes, n.Index) {
			s.indexes = append(s.indexes, n.Index)
		}
	})
	sort.Strings(s.steps)
	sort.Strings(s.sorts)
	sort.Strings(s.indexes)
	for _, m := range []map[string][]string{s.scans, s.joins} {
		for _, v := range m {
			sort.Strings(v)
		}
	}
	return s
}

func indexUnder(n *DocNode) string {
	if n.Index != "" {
		return n.Index
	}
	var out []string
	if n.Type == "Bitmap Heap Scan" {
		n.Walk(func(c *DocNode, _ int) {
			if c.Type == "Bitmap Index Scan" {
				out = append(out, c.Index)
			}
		})
	}
	return strings.Join(out, ", ")
}

func relations(n *DocNode) []string {
	var out []string
	n.Walk(func(c *DocNode, _ int) {
		if c.Relation != "" && !slices.Contains(out, c.Relation) {
			out = append(out, c.Relation)
		}
	})
	sort.Strings(out)
	return out
}

func conditions(n *DocNode) string {
	var out []string
	for _, c := range []struct{ k, v string }{{"index", n.IndexCond}, {"recheck", n.RecheckCond}, {"filter", n.Filter}} {
		if c.v != "" {
			out = append(out, c.k+" "+c.v)
		}
	}
	return strings.Join(out, "; ")
}

func spillText(d *Document) string {
	var out []string
	d.Root.Walk(func(n *DocNode, _ int) {
		if n.Spilled() {
			out = append(out, n.Label())
		}
	})
	return strings.Join(out, ", ")
}

func keys[V any](a, b map[string]V) []string {
	var out []string
	for k := range a {
		out = append(out, k)
	}
	for k := range b {
		if _, dup := a[k]; !dup {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
