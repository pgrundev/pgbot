package workbook

import (
	"fmt"
	"math"
	"strings"
)

// Rules for calling a winner.
const (
	minRuns   = 5    // fewer timed runs are an anecdote
	minEffect = 0.10 // below this the difference is noise
)

// Standing of a variant against the baseline.
const (
	StandIncorrect  = "incorrect"
	StandUnverified = "unverified"
	StandNoData     = "not_measured"
	StandFewRuns    = "too_few_runs"
	StandFaster     = "faster"
	StandSlower     = "slower"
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
// verified correct and clearly faster on enough runs.
type Comparison struct {
	Rows   []Row  `json:"rows"`
	Winner string `json:"winner,omitempty"`
	Reason string `json:"reason"`
}

// Compare judges every variant. Speed never outranks correctness.
func (w *Workbook) Compare() Comparison {
	out := Comparison{Rows: []Row{}}
	best := 0.0
	for _, v := range w.Variants {
		r := w.judge(v)
		out.Rows = append(out.Rows, r)
		if r.Standing == StandFaster && *r.ChangePct < best {
			best, out.Winner = *r.ChangePct, v.Name
		}
	}
	switch {
	case out.Winner != "":
		out.Reason = fmt.Sprintf("%s returns the same rows and is %.0f%% faster", out.Winner, -best)
	case len(w.Variants) == 0:
		out.Reason = "no variants yet"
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
		r.Standing, r.Why = StandFewRuns, fmt.Sprintf("only %d timed run(s) on one side; %d needed", r.Runs, minRuns)
	case *r.ChangePct <= -100*minEffect:
		r.Standing, r.Why = StandFaster, strings.TrimSuffix(metric, "_ms")+" time is lower on enough runs"
	case *r.ChangePct >= 100*minEffect:
		r.Standing, r.Why = StandSlower, strings.TrimSuffix(metric, "_ms")+" time is higher"
	default:
		r.Standing, r.Why = StandSame, fmt.Sprintf("the difference is below %.0f%%", 100*minEffect)
	}
	return r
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
