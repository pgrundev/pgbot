package incident

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// IndexDropped is the change that can explain an incident. A link to a change names it
// as an inspection does, schema.table.index, and has no episode: it is no incident.
const IndexDropped = "schema.index_dropped"

// LinkIndexDropped is the rule of such a link: the statement lost an index that it used.
const LinkIndexDropped = "index_dropped"

// ChangeWithin is how far back changes count: an older one is not looked at when a statement gets slower.
const ChangeWithin = 24 * time.Hour

// changed takes what the caller knows of changes, and what this batch's inspection saw.
func (s *step) changed(in Input) {
	s.changes, s.statements, s.plans = slices.Clone(in.Changes), in.Statements, slices.Concat(in.Plans, in.Batch.Plans)
	var c struct {
		Events []struct {
			Kind   string     `json:"kind"`
			Object string     `json:"object"`
			After  *time.Time `json:"occurred_after"`
			Before *time.Time `json:"occurred_before"`
		} `json:"events"`
	}
	if len(in.Batch.Snapshot) == 0 || json.Unmarshal(in.Batch.Snapshot, &c) != nil {
		return
	}
	for _, e := range c.Events {
		if e.After != nil && e.Before != nil {
			s.changes = append(s.changes, outcome.Change{Kind: e.Kind, Object: e.Object, After: *e.After, Before: *e.Before})
		}
	}
}

// changeOf is the link to the change that explains an incident; nil when there is none.
func (in *Incident) changeOf() *Link {
	if l := in.cause(); l != nil && l.ToChange() {
		return l
	}
	return nil
}

// ToChange reports whether the link names a change of the database, not an incident.
func (l Link) ToChange() bool { return strings.HasPrefix(l.Kind, "schema.") }

// indexCause: the statement got slower when an index was dropped. That needs the right
// time, and a plan that used the index or, with less confidence, a statement that names
// its table. In doubt nothing is concluded.
func (s *step) indexCause(in *Incident) (verdict, Link) {
	if old := in.changeOf(); old != nil {
		return yes, *old // what has happened stays so
	}
	base := s.baselines[in.Key]
	if base == nil || base.At == nil || base.Calls <= 0 {
		return unknown, Link{}
	}
	query, _, _ := strings.Cut(in.Key, "/")
	slowFrom := in.OpenedAt.Add(-time.Duration(s.rules[in.Kind].ForSeconds) * time.Second)
	var found []outcome.Change
	for _, c := range s.changes {
		switch {
		case c.Kind != IndexDropped || strings.Count(c.Object, ".") < 2 || c.Before.Before(c.After):
		case c.After.After(slowFrom) || slowFrom.Sub(c.Before) > ChangeWithin:
		case !base.At.Add(-time.Duration(s.wall * float64(time.Second))).Before(c.Before): // it was fast without the index
		case slices.ContainsFunc(found, func(x outcome.Change) bool { return x.Object == c.Object }):
		default:
			found = append(found, c)
		}
	}
	if len(found) == 0 {
		return unknown, Link{}
	}
	link := func(c outcome.Change, confidence, why string) (verdict, Link) {
		table, name := splitIndex(c.Object)
		l := Link{Relation: CausedBy, Ref: Ref{Kind: IndexDropped, Key: c.Object, Title: "Index " + name + " on " + table + " was dropped"}, Rule: LinkIndexDropped, Confidence: confidence}
		l.For = []string{fmt.Sprintf("The index was there at %s and gone at %s.", moment(c.After), moment(c.Before)), why,
			fmt.Sprintf("The statement last ran at its usual speed, %.4g ms per call, in the interval that ended %s.", base.TotalMS/base.Calls, moment(*base.At))}
		for _, x := range s.changes {
			if t, _ := splitIndex(x.Object); x.Kind != IndexDropped && t == table && x.After.Before(in.OpenedAt) && x.Before.After(c.After) {
				l.Against = append(l.Against, fmt.Sprintf("The table changed in another way at that time: %s %s.", x.Kind, x.Object))
			}
		}
		l.Alternatives = []string{"Its data or its parameters may have changed at the same time; a test on a branch with the index tells."}
		l.Numbers = map[string]float64{"usual_ms": base.TotalMS / base.Calls}
		return yes, l
	}

	var last *telemetry.PlanRecord // the newest plan from before any of these changes
	for i := range s.plans {
		p := &s.plans[i]
		if p.QueryID != query {
			continue
		}
		for _, c := range found {
			if scans(p, c.Object) {
				return link(c, High, fmt.Sprintf("The plan captured at %s used it.", moment(p.ObservedAt)))
			}
		}
		if !p.ObservedAt.After(found[0].After) && (last == nil || p.ObservedAt.After(last.ObservedAt)) {
			last = p
		}
	}
	if last != nil { // it had another plan
		return unknown, Link{}
	}
	text := ""
	for _, x := range s.statements {
		if x.QueryID == query {
			text = x.Text
		}
	}
	found = slices.DeleteFunc(found, func(c outcome.Change) bool {
		table, _ := splitIndex(c.Object)
		return !analysis.Names(text, table)
	})
	if len(found) != 1 { // of two nobody can tell which it was
		return unknown, Link{}
	}
	table, _ := splitIndex(found[0].Object)
	return link(found[0], Medium, "The statement uses "+table+", the table of the index. No plan from before was captured, so it is not known that it used the index.")
}

// splitIndex takes schema.table.index apart. Names may hold dots; then the last part
// is the index.
func splitIndex(object string) (table, name string) {
	i := strings.LastIndex(object, ".")
	if i < 0 {
		return "", object
	}
	return object[:i], object[i+1:]
}

// scans reports whether a captured plan uses an index. Plans name it without its table,
// so the table has to be in the plan too.
func scans(p *telemetry.PlanRecord, object string) bool {
	table, name := splitIndex(object)
	_, relation := splitIndex(table)
	d, err := plan.DecodeDocument(p.Plan)
	if err != nil {
		return false
	}
	index, reads := false, false
	var walk func(n *plan.DocNode)
	walk = func(n *plan.DocNode) {
		index = index || n.Index == name
		reads = reads || n.Relation == relation && (n.Schema == "" || n.Schema+"."+n.Relation == table)
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(d.Root)
	return index && reads
}

func indexStep(object string) string {
	table, name := splitIndex(object)
	return "Find out whether dropping the index " + name + " on " + table + " was meant. If it was not, test creating it again on a branch first."
}

func moment(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") }
