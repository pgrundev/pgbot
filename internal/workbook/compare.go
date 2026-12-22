package workbook

import (
	"fmt"
	"math"
	"strings"

	"github.com/pgrundev/pgbot/internal/verifydoc"
)

// Rules for calling a winner.
const (
	minRuns   = 5 // fewer timed runs are an anecdote
	minEffect = verifydoc.MinEffect
)

// Standing of a variant against the baseline.
const (
	StandIncorrect  = "incorrect"
	StandUnverified = "unverified"
	StandNoData     = "not_measured"
	StandFewRuns    = "too_few_runs"
	StandFaster     = "faster"
	StandSlower     = "slower"
	StandUndecided  = "not_decided" // the spread is unknown or larger than the difference
	StandSame       = "no_clear_difference"
)

// Row is one variant's result.
type Row struct {
	Name      string   `json:"name"`
	Standing  string   `json:"standing"`
	Metric    string   `json:"metric,omitempty"` // median_ms | mean_ms
	Baseline  *float64 `json:"baseline,omitempty"`
	Value     *float64 `json:"value,omitempty"`
	ChangePct *float64 `json:"change_pct,omitempty"` // below zero is faster
	Runs      int      `json:"runs"`
	Why       string   `json:"why"`
}

// Comparison ranks nothing by itself: Winner is empty unless one variant is
// verified correct and faster by more than its runs vary.
type Comparison struct {
	Rows   []Row  `json:"rows"`
	Winner string `json:"winner,omitempty"`
	Reason string `json:"reason"`
}

// Compare judges every variant. Speed never outranks correctness.
func (w *Workbook) Compare() Comparison {
	out := Comparison{Rows: []Row{}}
	best, open := 0.0, ""
	for _, v := range w.Variants {
		r := w.judge(v)
		out.Rows = append(out.Rows, r)
		if r.Standing == StandFaster && *r.ChangePct < best {
			best, out.Winner = *r.ChangePct, v.Name
		}
		if open == "" && (r.Standing == StandUndecided || r.Standing == StandFewRuns) {
			open = v.Name + ": " + strings.TrimPrefix(r.Why, notDecided)
		}
	}
	switch {
	case out.Winner != "":
		out.Reason = fmt.Sprintf("%s returns the same rows and is %.0f%% faster", out.Winner, -best)
	case len(w.Variants) == 0:
		out.Reason = "no variants yet"
	case open != "":
		out.Reason = notDecided + open
	default:
		out.Reason = "no variant is both verified correct and clearly faster"
	}
	return out
}

func (w *Workbook) judge(v Variant) Row {
	r := Row{Name: v.Name}
	var base Variant
	if w.Baseline != nil {
		base = *w.Baseline
	}
	metric, b, x := common(base, v)
	if x != nil {
		r.Runs, r.Metric, r.Baseline, r.Value = min(b.Runs, x.Runs), metric, b.value(metric), x.value(metric)
		if *r.Baseline > 0 {
			pct := math.Round((*r.Value-*r.Baseline) / *r.Baseline * 1000) / 10
			r.ChangePct = &pct
		}
	}
	switch {
	case v.Correctness == Different:
		r.Standing, r.Why = StandIncorrect, "it returns different rows: "+v.CorrectnessBasis
	case v.Correctness != Equivalent:
		r.Standing, r.Why = StandUnverified, "nobody has shown that it returns the same rows"
	case r.ChangePct == nil:
		r.Standing, r.Why = StandNoData, "baseline and variant have no measurement in common"
	case r.Runs < minRuns:
		r.Standing, r.Why = StandFewRuns, fmt.Sprintf(notDecided+"only %d timed run(s) on one side; %d needed", r.Runs, minRuns)
	case b.StddevMS == nil || x.StddevMS == nil:
		r.Standing, r.Why = StandUndecided, notDecided+"no standard deviation is recorded on one side, so the difference may be noise"
	case math.Abs(*r.ChangePct) >= 100*minEffect && margin(metric, b, x) >= math.Abs(*r.Value-*r.Baseline):
		r.Standing, r.Why = StandUndecided, fmt.Sprintf(notDecided+"the runs vary too much: %+.0f%% give or take %.0f%%", *r.ChangePct, 100*margin(metric, b, x) / *r.Baseline)
	case *r.ChangePct <= -100*minEffect:
		r.Standing, r.Why = StandFaster, strings.TrimSuffix(metric, "_ms")+" time is lower by more than the runs vary"
	case *r.ChangePct >= 100*minEffect:
		r.Standing, r.Why = StandSlower, strings.TrimSuffix(metric, "_ms")+" time is higher by more than the runs vary"
	default:
		r.Standing, r.Why = StandSame, fmt.Sprintf("the difference is below %.0f%%", 100*minEffect)
	}
	return r
}

const notDecided = "not decided: "

// margin is the half width of the 95% interval around the difference (Welch).
// A median varies about 1.25 times as much as a mean; both are approximations
// that assume no long tail.
func margin(metric string, b, x *Measurement) float64 {
	vb, vx := *b.StddevMS**b.StddevMS/float64(b.Runs), *x.StddevMS**x.StddevMS/float64(x.Runs)
	if vb+vx == 0 {
		return 0
	}
	df := (vb + vx) * (vb + vx) / (vb*vb/float64(b.Runs-1) + vx*vx/float64(x.Runs-1))
	m := tCritical(df) * math.Sqrt(vb+vx)
	if metric == "median_ms" {
		m *= math.Sqrt(math.Pi / 2)
	}
	return m
}

// tCritical is Student's two-sided 95% value, by the usual expansion around the
// normal one. It is good to 0.001 from 4 degrees of freedom, the fewest minRuns allows.
func tCritical(df float64) float64 {
	const z = 1.959964
	z3 := z * z * z
	z5, z7, z9 := z3*z*z, z3*z3*z, z3*z3*z3
	return z + (z3+z)/(4*df) + (5*z5+16*z3+3*z)/(96*df*df) + (3*z7+19*z5+17*z3-15*z)/(384*df*df*df) +
		(79*z9+776*z7+1482*z5-1920*z3-945*z)/(92160*df*df*df*df)
}

func (m *Measurement) value(metric string) *float64 {
	if metric == "median_ms" {
		return m.MedianMS
	}
	return m.MeanMS
}

// common picks the latest measurements both sides share a metric in: the same
// environment first, medians before means.
func common(b, v Variant) (string, *Measurement, *Measurement) {
	for _, metric := range []string{"median_ms", "mean_ms"} {
		for i := len(v.Measurements) - 1; i >= 0; i-- {
			for j := len(b.Measurements) - 1; j >= 0; j-- {
				x, y := &v.Measurements[i], &b.Measurements[j]
				if x.value(metric) != nil && y.value(metric) != nil && x.Environment == y.Environment {
					return metric, y, x
				}
			}
		}
	}
	return "", nil, nil
}

// Markdown renders the workbook for people. Everything from the file is shown
// as text: fences are widened and markup characters escaped.
func (w *Workbook) Markdown() string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("# %s\n", inline(w.Title))
	p("Workbook `%s`, revision %d, updated %s.\n", w.ID, w.Revisions[len(w.Revisions)-1].N, w.UpdatedAt.Format("2006-01-02 15:04 MST"))
	if q := w.Query; q.Text != "" || q.QueryID != "" {
		p("## Query\n")
		if q.QueryID != "" || q.Database != "" {
			p("Query ID %s, database %s.\n", inline(orDash(q.QueryID)), inline(orDash(q.Database)))
		}
		fence(&b, "sql", q.Text)
	}
	c := w.Compare()
	p("## Result\n")
	reason := c.Reason
	if c.Winner == "" { // else it starts with the variant's name, spelled as given
		reason = strings.ToUpper(reason[:1]) + reason[1:]
	}
	p("%s.\n", inline(reason))
	if len(c.Rows) > 0 {
		p("| Variant | Standing | Baseline | Variant time | Change | Runs | Why |")
		p("|---|---|---|---|---|---|---|")
		for _, r := range c.Rows {
			p("| %s | %s | %s | %s | %s | %d | %s |", inline(r.Name), strings.ReplaceAll(r.Standing, "_", " "),
				msText(r.Baseline), msText(r.Value), pctText(r.ChangePct), r.Runs, inline(r.Why))
		}
		p("")
	}
	for _, v := range w.all() {
		p("## %s\n", inline(v.Name))
		if v.Description != "" {
			p("%s\n", inline(v.Description))
		}
		if v.SQL != "" {
			fence(&b, "sql", v.SQL)
		}
		p("Correctness: %s%s.\n", v.Correctness, inline(prefixed(" — ", v.CorrectnessBasis)))
		for _, m := range v.Measurements {
			p("- %s, %d run(s), median %s, mean %s, p95 %s%s", m.Source, m.Runs, msText(m.MedianMS), msText(m.MeanMS), msText(m.P95MS), inline(prefixed(", ", m.Environment)))
		}
		if len(v.Measurements) > 0 {
			p("")
		}
		if v.Plan != nil {
			fence(&b, "", strings.TrimRight(v.Plan.Tree(), "\n"))
		}
	}
	if len(w.Notes)+len(w.Links) > 0 {
		p("## Notes\n")
		for _, n := range w.Notes {
			p("- %s: %s", n.At.Format("2006-01-02"), inline(n.Text))
		}
		for _, l := range w.Links {
			p("- %s: <%s>", inline(l.Title), strings.NewReplacer("<", "%3C", ">", "%3E", "\n", "").Replace(l.URL))
		}
		p("")
	}
	return b.String()
}

func inline(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer(`\`, `\\`, "`", "\\`", "|", `\|`, "<", "&lt;", ">", "&gt;", "[", `\[`, "]", `\]`, "*", `\*`, "_", `\_`, "#", `\#`).Replace(s)
}

func fence(b *strings.Builder, lang, s string) {
	if s == "" {
		return
	}
	f := "```"
	for strings.Contains(s, f) {
		f += "`"
	}
	fmt.Fprintf(b, "%s%s\n%s\n%s\n\n", f, lang, s, f)
}

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func msText(f *float64) string {
	if f == nil {
		return "-"
	}
	return fmt.Sprintf("%.3g ms", *f)
}

func pctText(f *float64) string {
	if f == nil {
		return "-"
	}
	return fmt.Sprintf("%+.1f%%", *f)
}
