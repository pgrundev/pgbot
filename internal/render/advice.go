package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/model"
)

// Analysis writes the full advice of `pgbot advise --kind` for people: what,
// why, how sure, what to do, what it risks and how to undo it.
func Analysis(w io.Writer, r *analysis.Report, color bool, width int) error {
	st := styler{on: color}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n\n", st.head("pgbot advise"), st.dim(fmt.Sprintf("%s · kind %s · nothing was changed or executed", orNone(r.Target.Database), r.Kind)))
	if len(r.Advice) == 0 && len(r.NotChecked) == 0 {
		fmt.Fprintf(&b, "%s\n\n", st.good("✓ no recommendations from this evidence"))
	} else if len(r.Advice) == 0 {
		fmt.Fprintf(&b, "%s\n\n", st.warn("○ no recommendations, but not everything could be checked (see below)"))
	}
	dismissed := 0
	for _, a := range r.Advice {
		if r.States[a.ID] == advice.StateDismissed {
			dismissed++
			continue
		}
		writeAdvice(&b, st, a, r.States[a.ID], width)
	}
	if dismissed > 0 {
		fmt.Fprintf(&b, "%s\n", st.dim(fmt.Sprintf("%d dismissed recommendation(s) not shown; pgbot advise list --all has them", dismissed)))
	}
	if q := r.Comparison; q != nil && q.Baseline != nil {
		for _, l := range wrapText(comparisonLine(q.Source, model.Period(*q.Baseline), model.Period(*q.Current)), width-2) {
			fmt.Fprintf(&b, "%s\n", st.dim(l))
		}
	}
	for _, n := range r.Notes {
		for _, l := range wrapText(n, width-2) {
			fmt.Fprintf(&b, "%s\n", st.dim(l))
		}
	}
	for _, u := range r.NotChecked {
		fmt.Fprintf(&b, "%s\n", st.dim("not checked: "+u.Area+" — "+u.Missing+"\n  → "+u.Next))
	}
	_, err := io.WriteString(w, Plain(b.String()))
	return err
}

func writeAdvice(b *strings.Builder, st styler, a advice.Advice, state string, width int) {
	paint := st.info
	switch a.Severity {
	case model.SeverityCritical:
		paint = st.crit
	case model.SeverityWarn:
		paint = st.warn
	}
	for i, l := range wrapText(a.Title, width-4) {
		fmt.Fprintf(b, "%s %s\n", map[bool]string{true: paint("●"), false: " "}[i == 0], st.head(l))
	}
	basis := map[string]string{
		advice.BasisWorkload: "from statistics, not checked by the planner",
		advice.BasisPlanner:  "checked by the planner, not measured",
		advice.BasisMeasured: "measured on a copy",
	}[a.Basis]
	meta := []string{a.ID, a.Rule, basis, fmt.Sprintf("confidence %.0f%%", a.Confidence*100)}
	if state != "" {
		meta = append(meta, state)
	}
	if a.QueryID != "" {
		meta = append(meta, "query "+a.QueryID)
	}
	fmt.Fprintf(b, "  %s\n", st.dim(strings.Join(meta, " · ")))
	for _, e := range a.Evidence {
		fmt.Fprintf(b, "    %s\n", evidenceLine(e))
	}
	item := func(label, s string) {
		if s == "" {
			return
		}
		for i, l := range wrapText(s, width-14) {
			if i > 0 {
				label = ""
			}
			fmt.Fprintf(b, "  %-9s %s\n", label, l)
		}
	}
	item("do", a.Action)
	if a.Command != "" { // not wrapped: it is there to be copied
		fmt.Fprintf(b, "  %-9s %s\n", "compare", st.head(a.Command))
	}
	if a.SQL != "" {
		for i, l := range strings.Split(a.SQL, "\n") {
			fmt.Fprintf(b, "  %-9s %s\n", map[bool]string{true: "sql"}[i == 0], st.head(l))
		}
	}
	for i, s := range a.Risks {
		item(map[bool]string{true: "risk"}[i == 0], s)
	}
	item("undo", a.Rollback)
	for i, s := range append(append([]string{}, a.Limitations...), a.Assumptions...) {
		item(map[bool]string{true: "unsure"}[i == 0], s)
	}
	fmt.Fprintln(b)
}

func evidenceLine(e advice.Evidence) string {
	s := e.Name + ": "
	switch {
	case e.Value == nil:
		s += e.Text
	case e.Baseline != nil:
		s += quantity(*e.Baseline, e.Unit) + " → " + quantity(*e.Value, e.Unit)
	default:
		s += quantity(*e.Value, e.Unit)
	}
	if e.Value != nil && e.Text != "" {
		s += " (" + e.Text + ")"
	}
	if e.Value != nil && e.Exactness == "estimated" {
		s += " (estimate)"
	}
	return s
}

// comparisonLine names the source and both periods, with how much of each was
// observed when that is less than all.
func comparisonLine(source string, base, cur model.Period) string {
	seen := func(p model.Period) string {
		s := p.From.UTC().Format("01-02 15:04") + " to " + p.To.UTC().Format("01-02 15:04 MST")
		if p.Coverage != nil && *p.Coverage < 0.995 {
			s += fmt.Sprintf(" (%.0f%% observed)", *p.Coverage*100)
		}
		return s
	}
	from := map[string]string{analysis.SourceHistory: " from the monitor history", analysis.SourceInspects: " from stored inspect runs"}[source]
	return "queries compared" + from + ": " + seen(cur) + ", baseline " + seen(base)
}

func quantity(v float64, unit string) string {
	switch unit {
	case "bytes":
		return HumanBytes(int64(v))
	case "ratio":
		return pct(v)
	case "s", "ms":
		return fmt.Sprintf("%.4g %s", v, unit)
	}
	if v >= 10_000 {
		return humanNum(v) + " " + unit
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".") + " " + unit)
}

func orNone(s string) string {
	if s == "" {
		return "(unknown)"
	}
	return s
}

// OneAdvice writes a single stored recommendation.
func OneAdvice(w io.Writer, a advice.Advice, state string, color bool, width int) error {
	var b strings.Builder
	writeAdvice(&b, styler{on: color}, a, state, width)
	_, err := io.WriteString(w, Plain(b.String()))
	return err
}
