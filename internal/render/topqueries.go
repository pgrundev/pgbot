package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
)

// TopQueries writes `pgbot queries --analyze`: the headline, then four steps for
// each query, the facts first and the comment below them.
func TopQueries(w io.Writer, r *analysis.TopReport, color bool, width int) error {
	st := styler{on: color}
	if width <= 0 || width > 100 {
		width = 100
	}
	var b strings.Builder
	b.WriteString(st.head(r.Headline) + "\n")
	if !r.Available {
		for _, l := range wrapText(r.Reason, width-2) {
			b.WriteString(st.dim("  "+l) + "\n")
		}
		_, err := io.WriteString(w, Plain(b.String()))
		return err
	}
	total := shortDur(int64(r.TotalMS / 1000))
	if r.TotalMS < 1000 {
		total = "under 1s"
	}
	since := ""
	if r.StatsSince != nil {
		since = " since " + r.StatsSince.UTC().Format("2006-01-02 15:04 UTC")
	}
	b.WriteString(st.dim(fmt.Sprintf("%s · %s of execution time recorded%s", r.Target.Database, total, since)) + "\n")

	const label = 9 // "  waits  "
	step := func(name, facts, comment string) {
		for i, l := range wrapText(facts, width-label) {
			head := strings.Repeat(" ", label)
			if i == 0 {
				head = "  " + st.head(fmt.Sprintf("%-*s", label-2, name))
			}
			b.WriteString(head + l + "\n")
		}
		head := strings.Repeat(" ", label)
		if facts == "" {
			head = "  " + st.head(fmt.Sprintf("%-*s", label-2, name))
		}
		for _, l := range wrapText(comment, width-label) {
			b.WriteString(head + st.info(l) + "\n")
			head = strings.Repeat(" ", label)
		}
	}
	for _, q := range r.Queries {
		text := []rune(strings.Join(strings.Fields(q.Query), " "))
		if len(text) > 2*width {
			text = append(text[:2*width], '…')
		}
		b.WriteString("\n")
		for i, l := range wrapText(string(text), width-3) {
			head := "   "
			if i == 0 {
				head = st.head(fmt.Sprintf("%d. ", q.Rank))
			}
			b.WriteString(head + l + "\n")
		}
		b.WriteString(st.dim("   query id "+q.QueryID) + "\n")
		step("load", loadFacts(q.Load), q.Load.Comment)
		step("waits", waitFacts(q.Waits), q.Waits.Comment)
		step("plan", planFacts(q.Plan), q.Plan.Comment)
		step("fix", "", q.Fix.Comment)
		more := func(prefix, text string, paint func(string) string) {
			for _, l := range wrapText(prefix+text, width-label) {
				b.WriteString(strings.Repeat(" ", label) + paint(l) + "\n")
			}
		}
		if bl := q.Fix.Blocker; bl != nil && bl.Query != "" {
			more("Its last statement: ", bl.Query, st.dim)
		}
		for i, a := range q.Fix.Advice {
			if i > 0 {
				more("Also: ", strings.TrimSuffix(a.Title, ".")+".", st.info)
			}
			if a.SQL != "" {
				for _, l := range strings.Split(strings.TrimSpace(a.SQL), "\n") { // never wrapped, so it can be copied
					b.WriteString(strings.Repeat(" ", label) + st.good(l) + "\n")
				}
			}
			more("", a.Action, st.dim)
		}
		for _, n := range q.Fix.NotChecked {
			more("Not checked: ", n, st.dim)
		}
	}
	if len(r.Queries) > 0 {
		b.WriteString("\n")
	}
	for _, n := range append(r.Notes, "No query was executed. Row counts of estimated plans are guesses of the planner.") {
		for _, l := range wrapText(n, width) {
			b.WriteString(st.dim(l) + "\n")
		}
	}
	_, err := io.WriteString(w, Plain(b.String()))
	return err
}

func loadFacts(l analysis.LoadStep) string {
	share := "share unknown"
	if l.Share != nil {
		share = pct(*l.Share) + " of the time"
		if *l.Share < 0.001 {
			share = "under 0.1% of the time"
		}
	}
	return fmt.Sprintf("%s · %s calls · %s mean", share, humanNum(float64(l.Calls)), msText(l.MeanMS))
}

func msText(ms float64) string {
	switch {
	case ms >= 10_000:
		return fmt.Sprintf("%.1f s", ms/1000)
	case ms >= 10:
		return fmt.Sprintf("%.0f ms", ms)
	}
	if ms < 0.1 {
		return fmt.Sprintf("%.4f ms", ms)
	}
	return fmt.Sprintf("%.2f ms", ms)
}

func waitFacts(s analysis.WaitStep) string {
	if s.Samples == 0 {
		return ""
	}
	var out []string
	for i, c := range s.Classes {
		if i == 3 {
			break
		}
		t := model.WaitText(c.Class)
		if s.Enough {
			t += fmt.Sprintf(" %.0f%%", c.Share*100)
		} else {
			t += fmt.Sprintf(" %d", c.Samples) // a percentage of so few would mislead
		}
		if c.TopEvent != "" {
			t += " (" + c.TopEvent + ")"
		}
		out = append(out, t)
	}
	from := "live"
	if s.Source == analysis.WaitsHistory {
		from = "last 24 hours of history"
	}
	return fmt.Sprintf("%s · %d samples, %s", strings.Join(out, " · "), s.Samples, from)
}

func planFacts(p analysis.PlanStep) string {
	if p.Step == "" {
		return ""
	}
	out := []string{p.Step}
	switch {
	case p.OwnMS != nil:
		out = append(out, fmt.Sprintf("%s, %.0f%% of the run", msText(*p.OwnMS), *p.Share*100))
	case p.Share != nil:
		out = append(out, fmt.Sprintf("%.0f%% of the estimated cost", *p.Share*100))
	}
	if p.TableBytes != nil {
		t := "table " + humanBytes(*p.TableBytes)
		if p.TableRows != nil {
			t += ", " + plan.HumanRows(*p.TableRows) + " rows"
		}
		out = append(out, t)
	}
	if p.RowsRead != nil {
		t := "reads "
		if p.StopsEarly {
			t += "up to "
		}
		out = append(out, t+plan.HumanRows(*p.RowsRead))
	}
	if p.RowsOut != nil {
		out = append(out, "returns "+plan.HumanRows(*p.RowsOut))
	}
	if p.ObservedAt != nil {
		out = append(out, "captured "+p.ObservedAt.UTC().Format("2006-01-02 15:04 UTC"))
	}
	return strings.Join(out, " · ")
}
