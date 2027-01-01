package render

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/pgrundev/pgbot/internal/health"
	"github.com/pgrundev/pgbot/internal/model"
)

// The default view is a graded, grouped read: a four-row gauge strip of vital
// signs (gauges.go), the "checked" line naming the subsystems that came back
// clean, a 0–100 health score, then the findings bucketed CRITICAL / WARNING /
// NOTE. Fast to read top-to-bottom.

type statusKind int

const (
	kOK statusKind = iota
	kWatch
	kBad
	kInfo
)

func statusColor(st styler, k statusKind) func(string) string {
	switch k {
	case kOK:
		return st.good
	case kWatch:
		return st.warn
	case kBad:
		return st.crit
	default:
		return st.dim
	}
}

func renderGrouped(b *strings.Builder, st styler, c *model.Context, width int) {
	// The strip and the checked line infer health from measured signals and
	// from the ABSENCE of findings — valid only when the checks actually ran. A
	// schema profile skips the workload/infra collectors, so neither belongs
	// there; the header already says this is schema-only.
	if c.Profile != "schema" {
		renderGauges(b, st, c, width)
		renderChecked(b, st, buildChecked(c), width)
	}

	renderScore(b, st, c)

	var crit, warn, note []model.Finding
	hidden := 0      // suppressed non-criticals: counted in the footer, not listed
	preexisting := 0 // --fail-on-new: already in base, not this change's regressions
	for _, f := range c.Findings {
		// --fail-on-new (D3-2): show only what this change introduced. Preexisting
		// findings drop to a footer count (they remain in --json).
		if f.Preexisting {
			preexisting++
			continue
		}
		// A suppressed CRITICAL still renders (visibly marked) — a config must never
		// be able to make checksum_failures vanish from the screen (B2-2). Lesser
		// suppressed findings drop to the footer / --full.
		if f.Suppressed && f.Severity != model.SeverityCritical {
			hidden++
			continue
		}
		switch f.Severity {
		case model.SeverityCritical:
			crit = append(crit, f)
		case model.SeverityWarn:
			warn = append(warn, f)
		default:
			note = append(note, f)
		}
	}
	byImpact := func(fs []model.Finding) {
		sort.SliceStable(fs, func(i, j int) bool { return fs[i].Impact.Score > fs[j].Impact.Score })
	}
	byImpact(crit)
	byImpact(warn)

	// emit one severity group: a colored header, then a bullet per finding title.
	emit := func(header string, paint func(string) string, fs []model.Finding) {
		if len(fs) == 0 {
			return
		}
		fmt.Fprintln(b, paint(header))
		for _, f := range fs {
			lines := wrapText(headline(&f), width-4)
			fmt.Fprintf(b, "%s %s\n", paint("●"), lines[0])
			for _, l := range lines[1:] {
				fmt.Fprintf(b, "  %s\n", l)
			}
			if names := objectNames(&f); names != "" {
				for _, l := range wrapText(names, width-4) {
					fmt.Fprintf(b, "  %s\n", l)
				}
			}
			if f.Suppressed { // a rendered-but-suppressed critical
				fmt.Fprintf(b, "  %s\n", st.dim("suppressed by config: "+suppReason(f)))
			}
			// A destructive-action guard travels even in the compact view — a
			// prohibition or precondition is exactly what must not be dropped for space.
			renderSafetyGuards(b, st, f, width, "  ")
		}
		fmt.Fprintln(b)
	}
	emit("CRITICAL", st.crit, crit)
	emit("WARNING", st.warn, warn)
	emit("NOTE", st.info, note)
	renderAdvice(b, st, c, width)

	if hidden > 0 {
		fmt.Fprintln(b, st.dim(fmt.Sprintf("%d finding(s) suppressed by config (see --full)", hidden)))
		fmt.Fprintln(b)
	}
	if preexisting > 0 {
		fmt.Fprintln(b, st.dim(fmt.Sprintf("%d finding(s) already present in the base — not introduced by this change (see --json)", preexisting)))
		fmt.Fprintln(b)
	}

	fmt.Fprintln(b, st.dim("Details: pgbot inspect --full   ·   Machine-readable: --json"))
	fmt.Fprintln(b, st.dim(`Ask it: pgbot ask "why is it slow?"`))
}

// renderSafetyGuards prints a finding's structured destructive-action guards
// compactly — a prohibition as "do NOT <ACTION>", a precondition as "before
// <ACTION>, confirm: <verify>". Guaranteed from the structured field, never
// summary prose, and shared by the grouped view and the --full findings list.
func renderSafetyGuards(b *strings.Builder, st styler, f model.Finding, width int, indent string) {
	if f.Safety == nil {
		return
	}
	for _, g := range f.Safety.BlockingCaveats {
		var line string
		switch {
		case g.Kind == model.GuardProhibition:
			line = "⚠ do NOT " + g.Action + " — " + g.Text
		case g.Verify != nil:
			line = "⚠ before " + g.Action + ", confirm: " + *g.Verify
		default:
			line = "⚠ " + g.Action + ": " + g.Text
		}
		for _, l := range wrapText(line, width-len(indent)-2) {
			fmt.Fprintf(b, "%s%s\n", indent, st.warn(l))
		}
	}
}

// safetyText renders a finding's destructive-action guards as one plain-text line,
// for the text-message surfaces (SARIF, JUnit). Empty when there are no guards.
func safetyText(f *model.Finding) string {
	if f == nil || f.Safety == nil || len(f.Safety.BlockingCaveats) == 0 {
		return ""
	}
	var parts []string
	for _, g := range f.Safety.BlockingCaveats {
		s := "SAFETY [" + g.Action + "]: " + g.Text
		if g.Verify != nil {
			s += " Only after: " + *g.Verify
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

// suppReason renders an ignore rule's reason, or a stand-in when none was given.
func suppReason(f model.Finding) string {
	if f.SuppressionReason != "" {
		return f.SuppressionReason
	}
	return "no reason given"
}

// renderScore prints the grade: the number, what it means, and what it does not
// cover. Under --profile=schema it grades only the schema, so it has no state.
func renderScore(b *strings.Builder, st styler, c *model.Context) {
	h := health.Of(c)
	if c.Profile == "schema" {
		fmt.Fprintf(b, "%s %s\n\n", st.dim("Schema check:"), health.Text(h))
		return
	}
	paint := st.dim
	switch h.State {
	case model.HealthHealthy:
		paint = st.good
	case model.HealthGood, model.HealthNeedsAttention:
		paint = st.warn
	case model.HealthCritical:
		paint = st.crit
	}
	fmt.Fprintf(b, "%s %s", st.dim("Database health:"), paint(health.Text(h)+" · "+health.StateText(h.State)))
	if h.Completeness != model.HealthComplete {
		fmt.Fprint(b, st.dim(fmt.Sprintf(" · %.0f%% observed", h.Coverage*100)))
	}
	fmt.Fprint(b, "\n\n")
}

// pgLower renders "postgres 16.3" for the header.
func pgLower(num int) string {
	if num == 0 {
		return "postgres"
	}
	return fmt.Sprintf("postgres %d.%d", num/10000, num%100)
}

// renderAdvice prints the recommendations no finding already tells, then the
// areas this run could not see. Both are absent on a healthy, fully visible
// database.
func renderAdvice(b *strings.Builder, st styler, c *model.Context, width int) {
	if len(c.Advice) > 0 {
		fmt.Fprintln(b, st.info("ADVICE"))
		for _, a := range c.Advice {
			where := a.Object
			if a.QueryID != "" && a.Advisor == "query" {
				where = "query " + a.QueryID
			}
			title := a.Title
			if where != "" && !strings.Contains(title, where) && a.Advisor != "index" {
				title += " (" + where + ")"
			}
			for i, l := range wrapText(title, width-4) {
				fmt.Fprintf(b, "%s %s\n", map[bool]string{true: st.info("●"), false: " "}[i == 0], l)
			}
		}
		if q := c.QueryComparison; q != nil && slices.ContainsFunc(c.Advice, func(a model.AdviceRef) bool { return a.Advisor == "query" }) {
			for _, l := range wrapText(comparisonLine(q.Source, q.Baseline, q.Current), width-4) {
				fmt.Fprintf(b, "  %s\n", st.dim(l))
			}
		}
		fmt.Fprintf(b, "%s\n\n", st.dim("  evidence, risk and SQL: pgbot advise --kind all"))
	}
	if len(c.NotChecked) > 0 {
		fmt.Fprintln(b, st.dim("NOT CHECKED"))
		for _, u := range c.NotChecked {
			for i, l := range wrapText(u.Area+": "+u.Missing, width-4) {
				fmt.Fprintf(b, "%s %s\n", map[bool]string{true: st.dim("○"), false: " "}[i == 0], st.dim(l))
			}
			fmt.Fprintf(b, "  %s\n", st.dim("→ "+u.Next))
		}
		fmt.Fprintln(b)
	}
}
