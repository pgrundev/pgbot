package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/spf13/cobra"
)

type historyFlags struct {
	from, to, last string
	jsonOut        bool
	noColor        bool
	local          bool
	path           string
	opt            history.Options
}

// newHistoryCmd — `pgbot history`: what `pgbot monitor run` collected.
func newHistoryCmd() *cobra.Command {
	var f historyFlags
	cmd := &cobra.Command{
		Use:   "history [" + strings.Join(history.Sections, "|") + "]",
		Short: "Look back at a period collected by `pgbot monitor run`",
		Long: `Reads the local history file; it never connects to a database. Averages divide by
the time that was actually observed, gaps are listed, and a value that is not known
is shown as "-", never as zero. The previous equal period is compared when it was
collected.`,
		Example: `  pgbot history --last 1h
  pgbot history blocking --from 2026-03-01T02:00:00Z --to 2026-03-01T03:00:00Z
  pgbot history incidents --last 7d
  pgbot history queries --last 24h --json`,
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: history.Sections,
		RunE: func(_ *cobra.Command, args []string) error {
			f.opt.Section = argAt(args, 0)
			return runHistory(os.Stdout, f, time.Now())
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.last, "last", "", "look back this long, e.g. 90m, 24h, 7d (default 1h)")
	fl.StringVar(&f.from, "from", "", "start (RFC 3339, or \"2006-01-02 15:04\" in UTC)")
	fl.StringVar(&f.to, "to", "", "end, exclusive (default now)")
	fl.StringVar(&f.opt.Target, "target", "", "target fingerprint, when the file holds several databases")
	fl.StringVar(&f.path, "history", "", "history file (default ~/.local/state/pgbot/history.db)")
	fl.IntVar(&f.opt.Limit, "limit", 20, "rows per list")
	fl.BoolVar(&f.opt.All, "all", false, "include BEGIN, COMMIT, SET and similar statements")
	fl.BoolVar(&f.opt.Cluster, "cluster", false, "include server log events that name no database")
	fl.StringVar(&f.opt.Category, "category", "", "only this log category")
	fl.StringVar(&f.opt.QueryID, "query", "", "only this query id")
	fl.StringVar(&f.opt.PlanID, "plan", "", "one captured plan, with its sanitized tree (use --json)")
	fl.BoolVar(&f.local, "local-time", false, "show times in this machine's time zone instead of UTC")
	fl.BoolVar(&f.jsonOut, "json", false, "emit the versioned history document (times in UTC)")
	fl.BoolVar(&f.noColor, "no-color", false, "disable ANSI color")
	return cmd
}

// parseLookback accepts Go durations plus whole days ("7d").
func parseLookback(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days > 0 {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, usageErrf("--last %q: want a duration such as 90m, 24h or 7d", s)
	}
	return d, nil
}

func parseMoment(flag, s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, usageErrf("%s %q: want RFC 3339 or \"2006-01-02 15:04\" (UTC)", flag, s)
}

func (f *historyFlags) window(now time.Time) (from, to time.Time, err error) {
	if f.last != "" && f.from != "" {
		return from, to, usageErrf("use --last or --from, not both")
	}
	to = now.UTC()
	if f.to != "" {
		if to, err = parseMoment("--to", f.to); err != nil {
			return from, to, err
		}
	}
	if f.from != "" {
		from, err = parseMoment("--from", f.from)
		return from, to, err
	}
	if f.last == "" {
		f.last = "1h"
	}
	d, err := parseLookback(f.last)
	return to.Add(-d), to, err
}

func runHistory(w io.Writer, f historyFlags, now time.Time) error {
	var err error
	if f.opt.From, f.opt.To, err = f.window(now); err != nil {
		return err
	}
	if !f.opt.To.After(f.opt.From) {
		return usageErrf("the range is empty: --to must be after the start")
	}
	path := f.path
	if path == "" {
		if path, err = history.DefaultPath(); err != nil {
			return err
		}
	}
	if _, err := os.Stat(path); err != nil {
		return history.ErrNoHistory // reading must not create an empty file
	}
	s, err := history.Open(path, history.Limits{})
	if err != nil {
		return err
	}
	defer s.Close() //nolint:errcheck // read-only use
	r, err := s.Report(f.opt)
	if err != nil {
		return err
	}
	if f.jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	p := &historyPrinter{w: w, st: render.NewStyler(useColor(f.noColor)), loc: time.UTC}
	if f.local {
		p.loc = time.Local
	}
	p.print(r, f.opt)
	return nil
}

type historyPrinter struct {
	w   io.Writer
	st  render.Styler
	loc *time.Location
}

func (p *historyPrinter) f(format string, a ...any) { fmt.Fprintf(p.w, format, a...) }
func (p *historyPrinter) head(s string)             { p.f("\n%s\n", p.st.Head(s)) }
func (p *historyPrinter) at(t time.Time) string     { return t.In(p.loc).Format("2006-01-02 15:04:05") }
func (p *historyPrinter) minute(t time.Time) string { return t.In(p.loc).Format("2006-01-02 15:04") }
func (p *historyPrinter) rng(r history.Range) string {
	return p.minute(r.From) + " → " + p.minute(r.To)
}

// num prints a number that may be unknown.
func num(v *float64, format string) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf(format, *v)
}

// change compares with the previous period, when both sides are known.
func change(cur, prev *float64) string {
	switch {
	case cur == nil || prev == nil:
		return ""
	case *prev == 0:
		if *cur == 0 {
			return "same"
		}
		return "was 0"
	}
	return fmt.Sprintf("%+.0f%%", (*cur / *prev - 1)*100)
}

func (p *historyPrinter) print(r *history.Report, o history.Options) {
	zone := "UTC"
	if p.loc != time.UTC {
		zone = p.loc.String()
	}
	p.f("%s · %s · %s (%s)\n", p.st.Head("pgbot history"), r.Target.Database, p.rng(r.Range), zone)
	c := r.Coverage
	p.f("observed %.0f%% of the period", c.Ratio*100)
	if c.FailedPolls+c.MissedPolls > 0 {
		p.f(" · polls: %d ok, %d failed, %d missed", c.Polls, c.FailedPolls, c.MissedPolls)
	}
	if c.Dropped > 0 {
		p.f(" · %d items dropped by limits", c.Dropped)
	}
	p.f(" · collection started %s\n", p.at(r.CollectionStartedAt))
	for i, g := range r.Gaps {
		if i == 5 {
			p.f("%s\n", p.st.Dim(fmt.Sprintf("  … %d more gaps (--json lists all)", len(r.Gaps)-i)))
			break
		}
		p.f("%s\n", p.st.Warn(fmt.Sprintf("  gap %s: %s", p.rng(g.Range), g.Reason)))
	}
	for _, n := range r.Notes {
		p.f("%s\n", p.st.Dim("  note: "+n))
	}
	if r.Previous.Available {
		p.f("%s\n", p.st.Dim(fmt.Sprintf("  compared with %s (%.0f%% observed)", p.rng(r.Previous.Range), r.Previous.Coverage.Ratio*100)))
	} else {
		p.f("%s\n", p.st.Dim("  no comparison: "+r.Previous.Reason))
	}

	if o.Section == "incidents" || o.Section == "" && len(r.Incidents) > 0 {
		p.incidents(r.Incidents)
	}
	if r.Load != nil {
		p.load(r.Load, c.CoveredSeconds)
	}
	if o.Section == "overview" || o.Section == "" {
		p.overview(r)
	}
	if o.Section == "waits" || o.Section == "" {
		p.waits(r)
	}
	if r.Queries != nil {
		p.queries(r.Queries)
	}
	if o.Section == "blocking" || o.Section == "" {
		p.blocking(r.Blocking, c)
	}
	if r.Logs != nil && (o.Section == "logs" || r.Logs.Total+r.Logs.ClusterHidden > 0) {
		p.logs(r.Logs, r)
	}
	if o.Section == "plans" || len(r.Plans) > 0 {
		p.plans(r.Plans)
	}
	if r.Host != nil && (o.Section == "host" || r.Host.Available) {
		p.host(r.Host)
	}
}

func (p *historyPrinter) load(l *history.Load, covered float64) {
	p.head("Database load")
	if l.AAS == nil {
		p.f("  unknown: nothing was observed in this period\n")
		return
	}
	p.f("  %s average active sessions %s · %.0f database seconds in %.0f observed seconds\n",
		num(l.AAS, "%.2f"), p.st.Dim(change(l.AAS, l.PreviousAAS)), l.Seconds, covered)
	for _, w := range l.Classes {
		p.f("  %-8s %s %5.1f%%  %s\n", waitName(w.Class), bar(w.Share, 20), w.Share*100, p.st.Dim(change(w.AAS, w.PreviousAAS)))
	}
	var spark []string
	peak := 0.0
	for _, b := range l.Buckets {
		if b.AAS != nil {
			peak = max(peak, *b.AAS)
		}
	}
	for _, b := range l.Buckets {
		spark = append(spark, sparkCell(b.AAS, peak))
	}
	p.f("  %s %s\n", strings.Join(spark, ""), p.st.Dim(fmt.Sprintf("peak %.2f · blank = not observed", peak)))
}

func (p *historyPrinter) incidents(list []history.Incident) {
	p.head("Incidents")
	if len(list) == 0 {
		p.f("  none\n")
	}
	for _, in := range list {
		end := "still open when last seen " + p.at(in.SeenAt)
		if in.ResolvedAt != nil {
			end = p.at(*in.ResolvedAt) + " (" + strings.ReplaceAll(in.ResolvedReason, "_", " ") + ")"
		}
		title := in.Title
		if in.Episode > 1 {
			title += fmt.Sprintf(" (episode %d)", in.Episode)
		}
		p.f("  %-8s %s\n    %s → %s\n", in.Severity, title, p.at(in.OpenedAt), end)
		p.f("    last value: %s\n", in.ObservedText)
		p.links(in.Links)
		if in.ResolvedAt == nil {
			p.f("    %s\n", in.NextStep)
		}
	}
}

// links prints what explains an incident, and why, or what it explains.
func (p *historyPrinter) links(raw json.RawMessage) {
	var links []incident.Link
	if len(raw) == 0 || json.Unmarshal(raw, &links) != nil {
		return
	}
	for _, l := range links {
		if l.Relation == incident.Explains {
			p.f("    explains: %s\n", l.Title)
			continue
		}
		p.f("    probable cause (%s confidence): %s\n", l.Confidence, l.Title)
		for _, x := range l.For {
			p.f("      + %s\n", x)
		}
		for _, x := range l.Against {
			p.f("      - %s\n", x)
		}
		for _, x := range l.Alternatives {
			p.f("%s\n", p.st.Dim("      ? "+x))
		}
	}
}

func waitName(class string) string {
	if class == "none" {
		return "no wait" // active with no reported wait; not measured CPU
	}
	return class
}

func bar(share float64, width int) string {
	n := min(width, max(0, int(share*float64(width)+0.5)))
	return strings.Repeat("█", n) + strings.Repeat("·", width-n)
}

func sparkCell(v *float64, peak float64) string {
	if v == nil {
		return " "
	}
	cells := []rune("▁▂▃▄▅▆▇█")
	if peak <= 0 {
		return string(cells[0])
	}
	return string(cells[min(len(cells)-1, int(*v/peak*float64(len(cells))))])
}

func (p *historyPrinter) overview(r *history.Report) {
	p.head("Overview")
	if len(r.Overview) == 0 {
		p.f("  no measurements in this period\n")
		return
	}
	var zero []string
	defer func() {
		if len(zero) > 0 {
			p.f("%s\n", p.st.Dim("  observed as zero: "+strings.Join(zero, ", ")))
		}
	}()
	for _, m := range r.Overview {
		name := strings.TrimPrefix(m.Name, "pg_")
		if m.Dim != "" {
			name += "{" + m.Dim + "}"
		}
		if m.Name == "pg_load" || m.Name == "pg_covered" || strings.HasPrefix(m.Name, "collector_") {
			continue
		}
		if (m.Total != nil && *m.Total == 0) || (m.Max != nil && *m.Max == 0) {
			zero = append(zero, name)
			continue
		}
		if m.Kind == "delta" {
			p.f("  %-42s %14s total %12s/s  %s\n", name, amount(m.Total, m.Unit), amount(m.PerSec, m.Unit), p.st.Dim(change(m.PerSec, m.Previous)))
		} else {
			p.f("  %-42s %14s avg   %12s max  %s\n", name, amount(m.Average, m.Unit), amount(m.Max, m.Unit), p.st.Dim(change(m.Average, m.Previous)))
		}
	}
}

func amount(v *float64, unit string) string {
	switch {
	case v == nil:
		return "-"
	case strings.HasPrefix(unit, "bytes"):
		return render.HumanBytes(int64(*v))
	case unit == "ratio":
		return fmt.Sprintf("%.1f%%", *v*100)
	case *v == float64(int64(*v)):
		return strconv.FormatInt(int64(*v), 10)
	}
	return fmt.Sprintf("%.2f", *v)
}

func (p *historyPrinter) waits(r *history.Report) {
	p.head("Wait events")
	if r.Coverage.CoveredSeconds == 0 {
		p.f("  unknown: nothing was observed in this period\n")
		return
	}
	if len(r.Waits) == 0 {
		p.f("  no active sessions were seen\n")
	}
	for i, w := range r.Waits {
		if i == 12 {
			break
		}
		name := waitName(w.Class)
		if w.Event != "" {
			name += " / " + strings.TrimPrefix(w.Event, w.Class+":")
		}
		p.f("  %-34s %8.1fs %5.1f%%  %s\n", name, w.Seconds, w.Share*100, p.st.Dim(change(w.AAS, w.PreviousAAS)))
	}
}

func (p *historyPrinter) queries(q *history.Queries) {
	p.head("Top SQL")
	if len(q.Top) == 0 {
		p.f("  no statements were seen\n")
	}
	for _, x := range q.Top {
		text := strings.Join(strings.Fields(x.Text), " ")
		if text == "" {
			text = "(text not captured)"
		}
		if r := []rune(text); len(r) > 100 {
			text = string(r[:99]) + "…"
		}
		calls := "calls -"
		if x.Calls != nil {
			calls = fmt.Sprintf("%d calls · mean %s ms %s", *x.Calls, num(x.MeanMS, "%.2f"), change(x.MeanMS, x.PreviousMeanMS))
			if x.Partial {
				calls += " (at least)"
			}
		}
		if !x.TopLevel {
			calls += " · inside a function"
		}
		p.f("  %s  %s\n    %s\n", p.st.Dim(x.QueryID), text, strings.TrimSpace(fmt.Sprintf("load %.1fs (%.0f%%) · %s", x.LoadSeconds, x.LoadShare*100, calls)))
	}
	if q.UnattributedSeconds+q.RemainderSeconds+q.RemainderMS > 0 {
		p.f("%s\n", p.st.Dim(fmt.Sprintf("  not listed: %.1fs of load, %.0f ms of execution · no statement id: %.1fs of load",
			q.RemainderSeconds, q.RemainderMS, q.UnattributedSeconds)))
	}
	if q.HiddenHousekeeping > 0 {
		p.f("%s\n", p.st.Dim(fmt.Sprintf("  %d transaction and session commands hidden (--all shows them)", q.HiddenHousekeeping)))
	}
}

func (p *historyPrinter) blocking(chains []history.BlockChain, c history.Coverage) {
	p.head("Blocking")
	if len(chains) == 0 {
		if c.CoveredSeconds == 0 {
			p.f("  unknown: nothing was observed in this period\n")
		} else {
			p.f("  no lock waits were seen\n")
		}
		return
	}
	for _, ch := range chains {
		kind := "root blocker"
		if ch.Cycle {
			kind = "deadlock cycle through"
		}
		p.f("  %s → %s · %d waiting behind %s %s\n", p.at(ch.FirstSeen), p.at(ch.LastSeen), ch.Waiters, kind, p.session(ch.Root, "      "))
		p.tree(ch.Root.Waiters, "    ")
	}
}

func (p *historyPrinter) session(n *history.BlockNode, indent string) string {
	switch {
	case n.PID == 0:
		return "a prepared transaction"
	case n.Foreign:
		return fmt.Sprintf("pid %d in another database", n.PID)
	}
	s := fmt.Sprintf("pid %d", n.PID)
	if n.State != "" {
		s += fmt.Sprintf(" (%s, transaction open %.0fs)", n.State, n.XactSeconds)
	}
	if n.LastSeenSQL != "" {
		s += "\n" + indent + p.st.Dim("last statement seen: "+strings.Join(strings.Fields(n.LastSeenSQL), " "))
	}
	return s
}

func (p *historyPrinter) tree(ns []*history.BlockNode, indent string) {
	for _, n := range ns {
		also := ""
		if len(n.AlsoWaitsFor) > 0 {
			also = fmt.Sprintf(" [also behind %d others here]", len(n.AlsoWaitsFor))
		}
		p.f("%s└ waited %.0fs for %s: %s\n", indent, n.MaxWaitSeconds, n.LockType+also, p.session(n, indent+"  "))
		p.tree(n.Waiters, indent+"  ")
	}
}

func (p *historyPrinter) logs(l *history.Logs, r *history.Report) {
	p.head("Server log")
	if l.Total == 0 {
		p.f("  no events recorded for this database%s\n", logSourceHint(r))
	}
	for _, k := range slices.Sorted(maps.Keys(l.ByCategory)) {
		p.f("  %-16s %d\n", k, l.ByCategory[k])
	}
	for _, e := range l.Events {
		n := ""
		if e.Count > 1 {
			n = fmt.Sprintf(" ×%d", e.Count)
		}
		p.f("  %s  %-7s %-14s %s%s\n", p.at(e.At), e.Severity, e.Category, e.Summary, n)
	}
	if l.Truncated {
		p.f("%s\n", p.st.Dim("  older events not listed (--limit)"))
	}
	if l.ClusterHidden > 0 {
		p.f("%s\n", p.st.Dim(fmt.Sprintf("  %d events that name no database hidden (--cluster shows them)", l.ClusterHidden)))
	}
}

func logSourceHint(r *history.Report) string {
	for _, c := range r.Collectors {
		if c.Name == "logs" {
			return ""
		}
	}
	return " (no log source is configured)"
}

func (p *historyPrinter) plans(plans []history.Plan) {
	p.head("Captured plans")
	if len(plans) == 0 {
		p.f("  none\n")
	}
	for _, x := range plans {
		q := "query " + x.QueryID
		if x.QueryID == "" {
			q = "not linked to a query"
		}
		d := ""
		if x.DurationMS != nil {
			d = fmt.Sprintf(" · %.1f ms", *x.DurationMS)
		}
		p.f("  %s  %s · %s · %s%s · structure %.12s\n", p.at(x.ObservedAt), x.PlanID, q, x.Mode, d, x.StructureHash)
	}
}

func (p *historyPrinter) host(h *history.Host) {
	p.head("Host")
	if !h.Available {
		p.f("  unavailable: %s\n", h.Reason)
		return
	}
	if h.Latest != nil {
		p.f("  %s · %s · %s\n", h.Latest.Source, h.Latest.Scope, strings.ReplaceAll(h.Latest.Mapping, "_", " "))
		if len(h.Latest.Unavailable) > 0 {
			p.f("%s\n", p.st.Dim("  not available: "+strings.Join(h.Latest.Unavailable, ", ")))
		}
	}
	for _, m := range h.Metrics {
		name := strings.TrimPrefix(m.Name, "host_")
		if m.Dim != "" {
			name += "{" + m.Dim + "}"
		}
		p.f("  %-28s %12s avg %12s max  %s\n", name, amount(m.Average, m.Unit), amount(m.Max, m.Unit), p.st.Dim(change(m.Average, m.Previous)))
	}
}
