package plan

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func capture(t *testing.T, name string) *Document {
	t.Helper()
	js, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := Import(js, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func aspects(d *Diff) string {
	var out []string
	for _, c := range d.Changes {
		if !slices.Contains(out, c.Aspect) {
			out = append(out, c.Aspect)
		}
	}
	return strings.Join(out, ",")
}

func TestCompare_realCaptures(t *testing.T) {
	before, after := capture(t, "pg16_before"), capture(t, "pg16_after")
	d := Compare(before, after)
	if d.Result != DiffStructure || !strings.Contains(aspects(d), "scan") || !strings.Contains(aspects(d), "index") || d.DurationMS == nil {
		t.Errorf("before/after: %+v", d)
	}
	if d := Compare(before, before); d.Result != DiffSame || len(d.Changes) != strings.Count(aspects(d), "estimate") {
		t.Errorf("a plan equals itself: %+v", d)
	}
	est := Compare(before, capture(t, "pg16_estimated"))
	if est.DurationMS != nil || len(est.Missing) == 0 {
		t.Errorf("an estimated plan has no duration to compare: %+v", est)
	}
}

func TestCompare_timingOnly(t *testing.T) {
	a, b := capture(t, "pg16_before"), capture(t, "pg16_before")
	slow := *b.DurationMS * 4
	b.DurationMS = &slow
	if d := Compare(a, b); d.Result != DiffTiming {
		t.Errorf("same steps, four times the time: %+v", d)
	}
	b.DurationMS = nil
	b.Root.ActualTotalMS = nil
	if d := Compare(a, b); d.Result != DiffUnknown || len(d.Missing) == 0 {
		t.Errorf("no timing is not 'unchanged': %+v", d)
	}
}

func TestObservations(t *testing.T) {
	rules := func(d *Document) (out []string) {
		for _, f := range d.Observations() {
			out = append(out, f.Rule)
		}
		return out
	}
	if got := rules(capture(t, "pg16_spill")); !slices.Contains(got, "spill") {
		t.Errorf("spill: %v", got)
	}
	if got := rules(capture(t, "pg16_estimated")); got != nil {
		t.Errorf("nothing was executed: %v", got)
	}
}

func TestOwnTimeNeverSumsNestedTimes(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	child := &DocNode{Type: "Seq Scan", ActualLoops: f(10), ActualTotalMS: f(5)}
	n := &DocNode{Type: "Nested Loop", ActualLoops: f(1), ActualTotalMS: f(80), Children: []*DocNode{child}}
	if own := n.OwnMS(); own == nil || *own != 30 {
		t.Errorf("80 ms inclusive minus 10 loops of 5 ms: %v", own)
	}
	n.WorkersPlanned = f(2)
	if n.OwnMS() != nil {
		t.Error("worker clocks overlap; own time is unknown")
	}
	n.WorkersPlanned, child.ActualTotalMS = nil, nil
	if n.OwnMS() != nil {
		t.Error("timing off")
	}
}

func TestEstimateMissIsReportedWhereItStarts(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	scan := &DocNode{Type: "Seq Scan", Relation: "t", PlanRows: f(1), ActualRows: f(50_000), ActualLoops: f(1)}
	top := &DocNode{Type: "Nested Loop", PlanRows: f(1), ActualRows: f(50_000), ActualLoops: f(1), Children: []*DocNode{scan}}
	d := &Document{Mode: ModeExecuted, Root: top}
	got := d.Observations()
	if len(got) != 1 || got[0].Object != "t" {
		t.Errorf("%+v", got)
	}
	// Stopped early by a LIMIT: fewer rows than planned is not an error.
	scan.PlanRows, scan.ActualRows = f(50_000), f(10)
	d.Root = &DocNode{Type: "Limit", PlanRows: f(10), ActualRows: f(10), ActualLoops: f(1), Children: []*DocNode{scan}}
	if got := d.Observations(); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}
