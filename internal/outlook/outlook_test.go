package outlook

import (
	"math"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

var now = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

// points has one value every step, the last one step before now.
func points(n int, step time.Duration, f func(i int) float64) (ps []model.Point) {
	for i := range n {
		ps = append(ps, model.Point{At: now.Add(-time.Duration(n-i) * step), Value: f(i)})
	}
	return ps
}

func TestDatabaseSize(t *testing.T) {
	at := func(ps []model.Point, size int64) *model.SizeOutlook {
		o := Compute(&model.Context{CollectedAt: now, Tables: &model.Tables{DBSizeBytes: size}, Past: &model.Past{DatabaseBytes: ps}})
		if o == nil {
			return nil
		}
		return o.DatabaseSize
	}
	daily := points(10, day, func(i int) float64 { return 1000 + 100*float64(i) })
	if s := at(daily, 2000); s == nil || s.BytesPerDay != 100 || s.In30Days != 5000 || s.In90Days != 11000 || s.BasisDays != 10 {
		t.Errorf("%+v", s)
	}
	// Order and points after the inspection do not matter.
	mixed := append([]model.Point{{At: now.Add(day), Value: 9e9}, daily[9]}, daily[:9]...)
	if s := at(mixed, 2000); s == nil || s.BytesPerDay != 100 {
		t.Errorf("%+v", s)
	}
	if s := at(points(10, day, func(i int) float64 { return 1000 - 100*float64(i) }), 10); s == nil || s.In90Days != 0 {
		t.Errorf("a size is never negative: %+v", s)
	}
	for name, ps := range map[string][]model.Point{"none": nil, "too short": points(50, time.Hour, func(int) float64 { return 1 }), "too few": points(4, 2*day, func(int) float64 { return 1 })} {
		if s := at(ps, 2000); s != nil {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestConnections(t *testing.T) {
	at := func(ps []model.Point, n int) *model.ConnectionGrowth {
		o := Compute(&model.Context{CollectedAt: now, Health: &model.Health{Connections: n}, Past: &model.Past{Connections: ps}})
		if o == nil {
			return nil
		}
		return o.Connections
	}
	if g := at(points(30, time.Hour, func(i int) float64 { return 20 + 2*float64(i) }), 80); g == nil || g.Hours != 30 || g.To < 1.5*g.From {
		t.Errorf("a leak: %+v", g)
	}
	for name, c := range map[string]struct {
		ps  []model.Point
		now int
	}{
		"a morning":       {points(40, 10*time.Minute, func(i int) float64 { return 20 + 5*float64(i) }), 220},
		"day and night":   {points(48, time.Hour, func(i int) float64 { return 60 + 40*math.Sin(float64(i)/24*2*math.Pi) }), 60},
		"a handful":       {points(30, time.Hour, func(i int) float64 { return 2 + float64(i)/8 }), 6},
		"slow":            {points(30, time.Hour, func(i int) float64 { return 100 + float64(i) }), 130},
		"a gap in it":     {append(points(48, time.Hour, func(i int) float64 { return 20 + 2*float64(i) })[:12], points(12, time.Hour, func(i int) float64 { return 90 + 2*float64(i) })...), 120},
		"nothing earlier": {nil, 90},
	} {
		if g := at(c.ps, c.now); g != nil {
			t.Errorf("%s: %+v", name, g)
		}
	}
}

func TestSequences(t *testing.T) {
	up := model.SequenceUsage{Schema: "public", Name: "s", LastValue: 1_000_000, Ceiling: 2_000_000, Floor: 1, Increment: 1}
	past := func(v float64, ago time.Duration) *model.Past {
		return &model.Past{Sequences: map[string][]model.Point{"public.s": {{At: now.Add(-ago), Value: v}}}}
	}
	at := func(s model.SequenceUsage, p *model.Past, base *model.Context) []model.SequenceOutlook {
		o := Compute(&model.Context{CollectedAt: now, Sequences: &model.Sequences{Items: []model.SequenceUsage{s}}, Past: p, Baseline: base})
		if o == nil {
			return nil
		}
		return o.Sequences
	}
	want := func(name string, got []model.SequenceOutlook, days float64) {
		t.Helper()
		if len(got) != 1 || got[0].DaysLeft != days || got[0].Sequence != "public.s" {
			t.Errorf("%s: %+v, want %v days", name, got, days)
		}
	}
	want("ascending", at(up, past(800_000, 2*day), nil), 10)
	down := up
	down.Increment, down.Floor, down.Ceiling = -1, 0, 5_000_000
	want("descending", at(down, past(1_200_000, 2*day), nil), 10)
	base := func(ago time.Duration) *model.Context {
		return &model.Context{CollectedAt: now.Add(-ago), Sequences: &model.Sequences{Items: []model.SequenceUsage{{Schema: "public", Name: "s", LastValue: 900_000}}}}
	}
	want("from the earlier run", at(up, nil, base(day)), 10)

	cycle, legacy := up, up
	cycle.Cycle, legacy.Increment = true, 0
	for name, got := range map[string][]model.SequenceOutlook{
		"an hour is no rate": at(up, nil, base(time.Hour)), "unused": at(up, past(1_000_000, 2*day), nil), "set back": at(up, past(1_500_000, 2*day), nil),
		"cycles": at(cycle, past(1, 2*day), nil), "no direction": at(legacy, past(1, 2*day), nil), "centuries": at(up, past(999_990, 9*day), nil),
	} {
		if got != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
	cycle.ColumnLimited = true
	want("a cycle past its column", at(cycle, past(800_000, 2*day), nil), 10)
}

func TestShares(t *testing.T) {
	if o := Compute(&model.Context{Limits: &model.Limits{MaxXIDAge: 1 << 30, MaxMXIDAge: 0}}); *o.XIDShare != 0.5 || o.MXIDShare != nil {
		t.Errorf("%+v", o)
	}
	if o := Compute(&model.Context{}); o != nil {
		t.Errorf("%+v", o)
	}
}
