package outcome

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/timeline"
)

// Event kinds of an inspection that mean something here.
const (
	evIndexCreated = "schema.index_created"
	evIndexDropped = "schema.index_dropped"
	evTableCreated = "schema.table_created"
	evConfig       = "config.changed"
	evStatsReset   = "stats.reset"
	evFix          = "fix.applied" // another fix that no event shows
)

// sameIndex matches an index as events name it, schema.table.index, with the object of
// a fix: the same, schema.index, or the bare name. The table, when it is known, has to
// agree. It returns the table.
func sameIndex(f *Fix, event string) (table string, ok bool) {
	schema, name, qualified := strings.Cut(f.Object, ".")
	if !qualified {
		schema, name = "", f.Object
	}
	switch {
	case f.Object == "":
		return "", false
	case event == f.Object && strings.Count(event, ".") >= 2:
		name = event[strings.LastIndex(event, ".")+1:]
	case !strings.HasSuffix(event, "."+name) || schema != "" && !strings.HasPrefix(event, schema+"."):
		return "", false
	}
	table = strings.TrimSuffix(event, "."+name)
	return table, strings.Contains(table, ".") && (f.Table == "" || f.Table == table)
}

// IsIndex reports whether an index is the one of the fix.
func (f *Fix) IsIndex(schema, table, name string) bool {
	_, ok := sameIndex(f, schema+"."+table+"."+name)
	return ok
}

// shows reports whether an event is the fix being carried out.
func (c Change) shows(f *Fix) (table string, ok bool) {
	switch {
	case f.Kind == CreateIndex && c.Kind == evIndexCreated, f.Kind == DropIndex && c.Kind == evIndexDropped:
		return sameIndex(f, c.Object)
	case f.Kind == SetConfig && c.Kind == evConfig:
		return "", f.Object != "" && strings.EqualFold(f.Object, c.Object)
	}
	return "", false
}

// seen looks for the event that carried out a proposed fix.
func (q *Request) seen() *Applied {
	if q.Changes == nil {
		return nil
	}
	var out *Applied
	for _, c := range q.Changes.Events {
		// One that can have happened before the fix was proposed is not its doing.
		if q.Fix.ProposedAt != nil && c.After.Before(*q.Fix.ProposedAt) && !c.Before.After(*q.Fix.ProposedAt) {
			continue
		}
		if table, ok := c.shows(&q.Fix); ok && (out == nil || c.Before.Before(out.At)) {
			out = &Applied{At: c.Before.UTC(), BeganAt: c.After.UTC(), Source: SourceEvent, Object: c.Object, Table: table}
		}
	}
	return out
}

func overlaps(c Change, r timeline.Range) bool { return c.Before.After(r.From) && c.After.Before(r.To) }

// others lists what else changed from the start of the earlier period to the end of
// the later one: a change between the two divides them just as the fix does. undone is
// set when the fix was taken back.
func (q *Request) others(before, after timeline.Range) (out []ListedChange, undone bool) {
	out = []ListedChange{}
	all, f := timeline.Range{From: before.From, To: after.To}, &q.Fix
	// The time given for the change can be a little off.
	own := timeline.Range{From: f.began().Add(-seconds(settleSeconds)), To: f.AppliedAt.Add(seconds(settleSeconds))}
	add := func(c Change, id string) {
		x := ListedChange{Change: c, FixID: id, Where: "between", CouldExplain: c.Kind != evStatsReset && !strings.HasPrefix(c.Kind, "schema.sequence_")}
		x.After, x.Before = c.After.UTC(), c.Before.UTC()
		switch {
		case !c.Before.After(before.To):
			x.Where = "before"
		case !c.After.Before(after.From):
			x.Where = "after"
		}
		out = append(out, x)
	}
	shown := map[string]bool{}
	var events []Change
	if q.Changes != nil {
		events = q.Changes.Events
	}
	created := map[string]bool{}
	for _, c := range events {
		if c.Kind == evTableCreated && overlaps(c, all) {
			created[c.Object] = true
		}
	}
	for _, c := range events {
		if !within(c, all) {
			continue
		}
		if _, ok := c.shows(f); ok && c.Before.After(own.From) && !c.After.After(own.To) {
			continue
		}
		opposite := *f
		opposite.Kind = map[string]string{CreateIndex: DropIndex, DropIndex: CreateIndex}[f.Kind]
		if _, ok := c.shows(&opposite); ok && c.After.After(*f.AppliedAt) {
			undone = true
		}
		id := ""
		for i := range q.OtherFixes {
			if o := &q.OtherFixes[i]; o.ID != f.ID && o.AppliedAt != nil {
				_, ok := c.shows(o)
				if ok && !c.Before.Before(o.began().Add(-seconds(settleSeconds))) && !c.After.After(o.AppliedAt.Add(seconds(settleSeconds))) {
					id, shown[o.ID] = o.ID, true
				}
			}
		}
		add(c, id)
		// A table that did not exist before has no part in what was slow.
		if x := &out[len(out)-1]; created[c.Object] || slices.ContainsFunc(tables(c.Object), func(t string) bool { return created[t] }) {
			x.CouldExplain = false
		}
	}
	for i := range q.OtherFixes {
		if o := &q.OtherFixes[i]; o.ID != f.ID && o.AppliedAt != nil && !shown[o.ID] {
			if c := (Change{Kind: evFix, Object: o.Object, After: o.began(), Before: *o.AppliedAt}); within(c, all) {
				add(c, o.ID)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b ListedChange) int {
		return cmp.Or(a.Before.Compare(b.Before), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Object, b.Object))
	})
	return out, undone
}

// within also takes a change whose exact moment lies in the range.
func within(c Change, r timeline.Range) bool {
	return overlaps(c, r) || c.After.Equal(c.Before) && !c.Before.Before(r.From) && c.Before.Before(r.To)
}

// tables are the names a part of a table can belong to: schema.table of schema.table.part.
func tables(object string) (out []string) {
	for i := strings.Index(object, ".") + 1; i > 0 && i < len(object); i++ {
		if object[i] == '.' {
			out = append(out, object[:i])
		}
	}
	return out
}

// watched says whether nearly all of a range was watched for changes.
func (q *Request) watched(r timeline.Range) (*timeline.Range, bool) {
	if q.Changes == nil || q.Changes.Watched == nil {
		return nil, false
	}
	w := timeline.Range{From: q.Changes.Watched.From.UTC(), To: q.Changes.Watched.To.UTC()}
	open := max(0, w.From.Sub(r.From)) + max(0, r.To.Sub(w.To))
	return &w, open <= seconds(maxUnwatchedSeconds)
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }
