// Package outlook works out where measured trends lead: when a sequence runs
// out, how large the database will be, whether connections only ever rise. It is
// a pure function of an inspection and what earlier runs measured, and says
// nothing where the history is too short.
package outlook

import (
	"math"
	"slices"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

const (
	day = 24 * time.Hour

	// A rate needs a whole day, so that the quiet hours are in it.
	minSequenceSpan = day
	// Beyond this a date is arithmetic, not a forecast.
	maxDaysLeft = 50 * 365

	// A size trend needs some days and more than two points.
	minSizeSpan   = 3 * day
	minSizePoints = 6

	// Connections follow the working day: half a day of growth is a morning. Over a
	// day and a night it is growth that nothing brought back.
	minConnectionSpan   = day
	connectionWindow    = 2 * day
	minConnectionPoints = 12
	minConnectionRatio  = 1.5
	minConnectionRise   = 10 // 2 connections becoming 3 is not growth

	// PostgreSQL's transaction and multixact ids both have 2^31 usable values.
	idLimit = 1 << 31
)

// Compute returns nil when there is nothing to say.
func Compute(c *model.Context) *model.Outlook {
	o := &model.Outlook{}
	if l := c.Limits; l != nil && l.Exactness != model.ExactnessUnavailable {
		o.XIDShare, o.MXIDShare = share(l.MaxXIDAge), share(l.MaxMXIDAge)
	}
	past := c.Past
	if past == nil {
		past = &model.Past{}
	}
	if t := c.Tables; t != nil && t.DBSizeBytes > 0 {
		o.DatabaseSize = size(series(past.DatabaseBytes, c.CollectedAt, float64(t.DBSizeBytes)))
	}
	if a := c.Health; a != nil && a.Exactness != model.ExactnessUnavailable {
		o.Connections = connections(series(past.Connections, c.CollectedAt, float64(a.Connections)))
	}
	o.Sequences = sequences(c, past)
	if o.XIDShare == nil && o.MXIDShare == nil && o.DatabaseSize == nil && o.Connections == nil && o.Sequences == nil {
		return nil
	}
	return o
}

func share(age int64) *float64 {
	if age <= 0 {
		return nil
	}
	v := round(float64(age)/idLimit, 4)
	return &v
}

// series is the usable history before now, in order, with the current value last.
func series(ps []model.Point, now time.Time, value float64) []model.Point {
	out := make([]model.Point, 0, len(ps)+1)
	for _, p := range ps {
		if p.At.Before(now) && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b model.Point) int { return a.At.Compare(b.At) })
	return append(out, model.Point{At: now, Value: value})
}

func span(ps []model.Point) time.Duration { return ps[len(ps)-1].At.Sub(ps[0].At) }

func days(d time.Duration) float64 { return d.Hours() / 24 }

// size fits a least-squares line, so that one bulk load or cleanup does not decide.
func size(ps []model.Point) *model.SizeOutlook {
	if len(ps) < minSizePoints || span(ps) < minSizeSpan {
		return nil
	}
	n := float64(len(ps))
	var mx, my float64
	for _, p := range ps {
		mx += days(p.At.Sub(ps[0].At)) / n
		my += p.Value / n
	}
	var sxx, sxy float64
	for _, p := range ps {
		dx := days(p.At.Sub(ps[0].At)) - mx
		sxx += dx * dx
		sxy += dx * (p.Value - my)
	}
	if sxx == 0 {
		return nil
	}
	slope, now := sxy/sxx, ps[len(ps)-1].Value
	return &model.SizeOutlook{BytesPerDay: math.Round(slope), In30Days: math.Round(max(0, now+30*slope)),
		In90Days: math.Round(max(0, now+90*slope)), BasisDays: round(days(span(ps)), 1)}
}

func connections(ps []model.Point) *model.ConnectionGrowth {
	from := ps[len(ps)-1].At.Add(-connectionWindow)
	ps = slices.DeleteFunc(ps, func(p model.Point) bool { return p.At.Before(from) })
	if len(ps) < minConnectionPoints || span(ps) < minConnectionSpan {
		return nil
	}
	// Quarters of the time, not of the points: runs are not evenly spaced.
	var sum, n [4]float64
	for _, p := range ps {
		q := min(3, int(4*p.At.Sub(ps[0].At)/span(ps)))
		sum[q] += p.Value
		n[q]++
	}
	var avg [4]float64
	for q := range avg {
		if n[q] == 0 {
			return nil // a gap is not evidence of anything
		}
		avg[q] = sum[q] / n[q]
		if q > 0 && avg[q] <= avg[q-1] {
			return nil
		}
	}
	if avg[3] < minConnectionRatio*avg[0] || avg[3]-avg[0] < minConnectionRise {
		return nil
	}
	return &model.ConnectionGrowth{From: round(avg[0], 1), To: round(avg[3], 1), Hours: round(span(ps).Hours(), 1)}
}

func sequences(c *model.Context, past *model.Past) []model.SequenceOutlook {
	if c.Sequences == nil {
		return nil
	}
	// The earlier run that findings compare with serves as well, when it is old enough.
	before := map[string]model.Point{}
	if b := c.Baseline; b != nil && b.Sequences != nil {
		for _, s := range b.Sequences.Items {
			before[s.Schema+"."+s.Name] = model.Point{At: b.CollectedAt, Value: float64(s.LastValue)}
		}
	}
	var out []model.SequenceOutlook
	for _, s := range c.Sequences.Items {
		// A cycle inside its column's range never runs out, and a document without
		// an increment does not say which way the sequence goes.
		if s.Increment == 0 || s.Cycle && !s.ColumnLimited {
			continue
		}
		name := s.Schema + "." + s.Name
		ps := series(past.Sequences[name], c.CollectedAt, float64(s.LastValue))
		if p, ok := before[name]; ok && len(ps) == 1 {
			ps = series([]model.Point{p}, c.CollectedAt, float64(s.LastValue))
		}
		if span(ps) < minSequenceSpan {
			continue
		}
		left, moved := float64(s.Ceiling)-float64(s.LastValue), ps[len(ps)-1].Value-ps[0].Value
		if s.Increment < 0 {
			left, moved = float64(s.LastValue)-float64(s.Floor), -moved
		}
		if moved <= 0 { // unused, or set back
			continue
		}
		rate := moved / days(span(ps))
		if d := max(0, left) / rate; d <= maxDaysLeft {
			out = append(out, model.SequenceOutlook{Sequence: name, ValuesPerDay: round(rate, 2), DaysLeft: round(d, 1), BasisDays: round(days(span(ps)), 1)})
		}
	}
	slices.SortStableFunc(out, func(a, b model.SequenceOutlook) int {
		switch {
		case a.DaysLeft < b.DaysLeft:
			return -1
		case a.DaysLeft > b.DaysLeft:
			return 1
		}
		return 0
	})
	return out
}

func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.Round(v*p) / p
}
