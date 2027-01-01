// Package analysis is PGBot's one set of deterministic advisors. It reads
// collected evidence only — a model.Context, optional earlier ones, query
// windows and sanitized plans — and never a database, a clock or a file, so
// `inspect`, `advise --kind`, `analyze --stdin`, MCP and any other client that
// sends the same evidence get the same answer.
package analysis

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/health"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
)

// exactEstimated labels values PostgreSQL itself estimates (dead tuples, planner
// costs), as opposed to counters it counts.
const exactEstimated = "estimated"

// Confidence ceilings by basis: statistics alone never assert, and a planner
// estimate is still an estimate.
const (
	maxWorkloadConfidence = 0.8
	maxPlannerConfidence  = 0.7
)

// Evidence is everything the advisors may look at.
type Evidence struct {
	Snapshot *model.Context
	Previous *model.Context // an earlier snapshot of the same target, if any
	// Windows are two periods of pg_stat_statements movement. When absent they
	// are derived from Previous and Snapshot.
	Windows *WindowPair
	Plans   []*plan.Document
	// PlanFlags are appended to the plan diff commands: where the plans are kept
	// when that is not the default place.
	PlanFlags string
	// Validated are index candidates the planner confirmed with HypoPG, and
	// Planned the queries it was asked about: for those the workload guess is
	// dropped, because the planner has already answered.
	Validated []advice.Advice
	Planned   map[int64]bool
	// Unplanned are the queries the planner could not be asked about, and
	// PlannerNote says why it was not asked about any.
	Unplanned []advisor.Unplanned
	// Stale are the queries with an index candidate that was not tested because
	// the statistics of its table are stale.
	Stale map[int64]bool
	// Dismissed advice IDs: what somebody turned down cannot stand in for
	// another recommendation.
	Dismissed   map[string]bool
	PlannerNote string
}

// Analyze computes findings when the snapshot has none yet, then runs the
// requested advisors ("" or "all" = every one).
func Analyze(ev Evidence, kind string) *Report {
	c := ev.Snapshot
	r := &Report{SchemaVersion: SchemaVersion, CollectedAt: c.CollectedAt, Target: Target{
		Database: c.Server.Database, Fingerprint: c.Fingerprint, VersionNum: c.Server.VersionNum,
	}, Kind: cmp.Or(kind, "all"), Advice: []advice.Advice{}}
	r.Findings = c.Findings
	if r.Findings == nil {
		r.Findings = findings.Compute(c)
	}
	if r.Findings == nil {
		r.Findings = []model.Finding{}
	}
	scored := *c
	scored.Findings = r.Findings
	r.HealthScore, r.Outlook = health.Of(&scored), c.Outlook
	want := func(k string) bool { return r.Kind == "all" || r.Kind == k }
	add := func(as []advice.Advice, notes []string) {
		r.Advice = append(r.Advice, as...)
		r.Notes = append(r.Notes, notes...)
	}
	if want(advice.AdvisorVacuum) {
		add(Vacuum(c))
	}
	if want(advice.AdvisorIndex) {
		add(Indexes(ev))
	}
	if want(advice.AdvisorQuery) {
		pair := ev.Windows
		if pair == nil {
			pair = WindowsFromSnapshots(nil, ev.Previous, c)
		}
		cmpr := CompareQueries(pair, ev.Plans)
		for i := range cmpr.Changes {
			if p := cmpr.Changes[i].Plans; p != nil && p.Diff != "" {
				p.Diff += ev.PlanFlags
			}
		}
		r.Comparison = cmpr
		add(Queries(c, cmpr))
	}
	if want(advice.AdvisorPlan) {
		add(Plans(ev.Plans), nil)
	}
	r.NotChecked = NotChecked(c)
	if want(advice.AdvisorIndex) {
		if gap := (advisor.Stats{Unplanned: ev.Unplanned}).NotPlanned(); gap != nil {
			r.NotChecked = append(r.NotChecked, model.Unchecked{Area: "index planning", Missing: gap.Summary(), Next: gap.Next})
		} else if ev.Planned == nil {
			r.Notes = append(r.Notes, "index: "+cmp.Or(ev.PlannerNote, "the planner was not asked, so proposals rest on workload statistics only"))
		}
	}
	rank(r.Advice)
	return r
}

// Evaluated names the advisors of this report that had the evidence to judge.
// Only their silence means an earlier recommendation is settled. Plans are
// single captures, so their silence never does.
func (r *Report) Evaluated(c *model.Context) map[string]bool {
	ran := func(k string) bool { return r.Kind == "all" || r.Kind == k }
	ok := func(s model.Section) bool { return s.Exactness != model.ExactnessUnavailable }
	return map[string]bool{
		advice.AdvisorVacuum: ran(advice.AdvisorVacuum) && c.Tables != nil && ok(c.Tables.Section) && !c.Server.InRecovery,
		advice.AdvisorIndex: ran(advice.AdvisorIndex) && c.Indexes != nil && ok(c.Indexes.Section) && len(c.Indexes.Catalog) > 0 &&
			c.Queries != nil && c.Queries.Enabled && ok(c.Queries.Section) && c.Queries.PgssHidden == 0,
		advice.AdvisorQuery: ran(advice.AdvisorQuery) && r.Comparison != nil && r.Comparison.Unavailable == "",
	}
}

// Kinds are the values of `advise --kind`.
var Kinds = []string{"index", "query", "vacuum", "plan", "all"}

var severityOrder = map[string]int{model.SeverityCritical: 0, model.SeverityWarn: 1, model.SeverityInfo: 2}

// rank orders advice by severity, then confidence, then a stable name — so equal
// evidence always gives the same document.
func rank(as []advice.Advice) {
	slices.SortStableFunc(as, func(a, b advice.Advice) int {
		return cmp.Or(cmp.Compare(severityOrder[a.Severity], severityOrder[b.Severity]),
			cmp.Compare(weight(b), weight(a)), cmp.Compare(b.Confidence, a.Confidence),
			cmp.Compare(a.Rule, b.Rule), cmp.Compare(a.Object+a.QueryID, b.Object+b.QueryID))
	})
}

// weight sorts query advice by its extra execution time, the question users ask.
func weight(a advice.Advice) float64 {
	for _, e := range a.Evidence {
		if e.Name == evExtraTime && e.Value != nil {
			return *e.Value
		}
	}
	return 0
}

// finish fills the fields every advice derives the same way.
func finish(a advice.Advice) advice.Advice {
	id := a.QueryID
	if a.Advisor == advice.AdvisorIndex {
		id = "" // the index is the subject; which query argues for it can vary
	}
	a.ID = advice.StableID(a.Rule, sameIndex(a.Object), id)
	limit := maxWorkloadConfidence
	if a.Basis == advice.BasisPlanner {
		limit = maxPlannerConfidence
	}
	a.Confidence = math.Round(math.Min(a.Confidence, limit)*100) / 100
	return a
}

func num(name string, v float64, unit, exactness string) advice.Evidence {
	v = roundSig(v)
	return advice.Evidence{Name: name, Value: &v, Unit: unit, Exactness: exactness}
}

func versus(name string, base, now float64, unit, exactness string) advice.Evidence {
	e := num(name, now, unit, exactness)
	base = roundSig(base)
	e.Baseline = &base
	return e
}

func text(name, s string) advice.Evidence {
	return advice.Evidence{Name: name, Text: s, Exactness: model.ExactnessScraped}
}

// roundSig keeps four decimals: enough for a ratio, no float noise in documents.
func roundSig(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if r := math.Round(v*1e4) / 1e4; r != 0 {
		return r
	}
	return 0 // never -0: it would print as "-0"
}

// quoted returns a schema-qualified identifier safe to paste into SQL.
func quoted(schema, name string) string { return conn.QuoteIdent(schema) + "." + conn.QuoteIdent(name) }

// setting reads a server parameter as a number; ok is false when the snapshot
// does not carry it, so a default can be named as an assumption.
func setting(c *model.Context, name string) (float64, bool) {
	if c.Settings == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(c.Settings.Params[name], 64)
	return v, err == nil
}

func param(c *model.Context, name string) string {
	if c.Settings == nil {
		return ""
	}
	return c.Settings.Params[name]
}

// allTables is the size-ranked list plus the neglected smaller ones.
func allTables(c *model.Context) []model.TableStat {
	if c.Tables == nil {
		return nil
	}
	return append(slices.Clone(c.Tables.Top), c.Tables.Watch...)
}

// statsWindow is the period the cumulative counters cover, nil when unknown.
func statsWindow(c *model.Context) *advice.Window {
	if c.Window.WindowAgeSeconds == nil || *c.Window.WindowAgeSeconds <= 0 {
		return nil
	}
	return &advice.Window{From: c.CollectedAt.Add(-time.Duration(*c.Window.WindowAgeSeconds) * time.Second).UTC(), To: c.CollectedAt.UTC()}
}

// statsDays is the same period in days; 0 means unknown.
func statsDays(c *model.Context) float64 {
	if c.Window.WindowAgeSeconds == nil {
		return 0
	}
	return float64(*c.Window.WindowAgeSeconds) / 86400
}

func count(f float64) string {
	switch a := math.Abs(f); {
	case a >= 1e9:
		return fmt.Sprintf("%.1fB", f/1e9)
	case a >= 1e6:
		return fmt.Sprintf("%.1fM", f/1e6)
	case a >= 1e4:
		return fmt.Sprintf("%.0fk", f/1e3)
	}
	return strconv.FormatFloat(math.Round(f), 'f', 0, 64)
}

func bytesText(n int64) string {
	units, v, i := []string{"B", "kB", "MB", "GB", "TB"}, float64(n), 0
	for v >= 1024 && i < len(units)-1 {
		v, i = v/1024, i+1
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + units[i]
}
