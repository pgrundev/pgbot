package outcome

import (
	"time"

	"github.com/pgrundev/pgbot/internal/timeline"
)

func seconds(n int64) time.Duration { return time.Duration(n) * time.Second }

// CheckNamed finds a check by its name.
func CheckNamed(name string) (Check, bool) {
	for _, c := range Defaults.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

// Due is the first moment at which a check of an applied fix can be made.
func (c Check) Due(f *Fix) time.Time { return f.AppliedAt.UTC().Add(seconds(c.AfterSeconds)) }

// periods chooses what is compared. The settle time and the time in which the change
// can have happened belong to neither side. A nil answer comes with the reason.
func (c Check) periods(f *Fix, kept timeline.Kept) (*Periods, *Reason) {
	settle, back := seconds(settleSeconds), seconds(c.BackSeconds)
	applied, began := f.AppliedAt.UTC(), f.began()
	res := time.Minute
	if applied.Add(-back).Before(kept.MinutesFrom) {
		res = time.Hour // half of the comparison is only there in hours, so both are read in them
	}
	step := seconds(c.StepSeconds)
	if res > step {
		return nil, &Reason{Code: "hourly_only", Text: "the period before the change is kept only as hourly sums, too coarse for this check"}
	}
	from, to := timeline.Ceil(applied.Add(settle), res), c.Due(f)
	if latest := began.Add(back - settle); latest.Before(to) {
		to = latest // or the period before would run into the change
	}
	to = to.Truncate(res)
	if to.Sub(from) < seconds(c.AfterSeconds)/2 {
		return nil, &Reason{Code: "moment_unknown", Text: "the time of the change is not known well enough: less than half of the period is certainly before or after it"}
	}
	p := &Periods{After: timeline.Range{From: from, To: to}, Before: timeline.Range{From: from.Add(-back), To: to.Add(-back)},
		StepSeconds: c.StepSeconds, Resolution: int64(res.Seconds())}
	if c.BackSeconds > c.AfterSeconds {
		end := began.Add(-settle).Truncate(res)
		p.JustAhead = &timeline.Range{From: end.Add(from.Sub(to)), To: end}
	}
	p.Changes = timeline.Range{From: p.Before.From, To: to}
	return p, nil
}
