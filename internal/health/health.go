// Package health turns the findings of one inspection into the 0-100 score every
// surface shows. It is a pure function of the inspection: no clock, no history
// and no smoothing.
package health

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
)

// What an open finding costs. The total and every category use the same prices,
// so the points lost in the categories and in Other add up to the points lost in
// total (until a score reaches 0).
const (
	costCritical = 10
	costWarn     = 3
	costInfo     = 1

	// A finding below this confidence is worded as "possible": it asks for a look
	// and is not a verdict, so it costs what a note costs. A critical one keeps its
	// price, because being wrong about it is worse than a lower number.
	tentative = 0.5

	// The lowest scores of the states.
	healthyFrom        = 90
	goodFrom           = 75
	needsAttentionFrom = 50

	// With less of the weight observed, silence is not good news.
	minCoverage = 0.6
)

// weights say how much of the picture a category is; they sum to 1. They decide
// coverage only: a finding costs the same wherever it belongs. Without performance
// and one more large part the rest is under minCoverage, so silence is not good news.
var weights = []struct {
	category string
	weight   float64
}{
	{model.CategoryPerformance, 0.30}, // what users notice first and what changes from hour to hour
	{model.CategoryReliability, 0.25}, // the worst outcome, lost data, but it changes rarely
	{model.CategoryCapacity, 0.20},    // stops the database, and is announced long before
	{model.CategorySecurity, 0.15},    // as bad as lost data, but few things are checked: little is known without a finding
	{model.CategoryIndexing, 0.10},    // costs time and space and never stops the database
}

// Of returns the inspection's score, computing it when the document has none.
func Of(c *model.Context) *model.HealthScore {
	if c.HealthScore != nil {
		return c.HealthScore
	}
	return Compute(c)
}

// Compute grades c by its findings and by what it could see.
func Compute(c *model.Context) *model.HealthScore {
	observed, gaps := visible(c)
	h := &model.HealthScore{Completeness: model.HealthComplete, Gaps: gaps}
	if len(gaps) > 0 {
		h.Completeness = model.HealthPartial
	}

	all := tally{}
	byCategory := map[string]*tally{}
	for _, f := range c.Findings {
		if f.Suppressed {
			continue
		}
		all.add(f)
		cat := findings.Category(f.ID)
		if byCategory[cat] == nil {
			byCategory[cat] = &tally{}
		}
		byCategory[cat].add(f)
	}

	var coverage float64
	for _, w := range weights {
		s := model.CategoryScore{Category: w.category, Weight: w.weight, State: model.HealthUnknown}
		t := byCategory[w.category]
		if observed[w.category] {
			coverage += w.weight
		}
		// A finding is evidence of its own: what it found counts even where the rest
		// of the category was hidden.
		if t != nil || observed[w.category] {
			t = cmp.Or(t, &tally{})
			score := t.score()
			s.Score, s.State, s.IDs = &score, t.state(), t.ids()
			if !observed[w.category] {
				s.State = doubt(s.State)
			}
		}
		h.Categories = append(h.Categories, s)
	}
	h.Coverage = math.Round(coverage*100) / 100
	if t := byCategory[""]; t != nil {
		h.Other = t.ids()
	}

	h.State = all.state()
	switch {
	case blind(c):
		h.Completeness, h.State = model.HealthUnavailable, model.HealthUnknown
		if all.critical {
			h.State = model.HealthCritical
		}
		return h
	case h.Coverage < minCoverage:
		h.State = doubt(h.State)
	case h.Completeness == model.HealthPartial && h.State == model.HealthHealthy:
		h.State = model.HealthGood
	}
	score := all.score()
	h.Score = &score
	return h
}

// doubt withdraws a good state that rests on too little; a bad one stands.
func doubt(state string) string {
	if state == model.HealthHealthy || state == model.HealthGood {
		return model.HealthUnknown
	}
	return state
}

// Text is the score as people read it: "84/100", or "not graded".
func Text(h *model.HealthScore) string {
	if h == nil || h.Score == nil {
		return "not graded"
	}
	return fmt.Sprintf("%d/100", *h.Score)
}

// StateText is a state in words.
func StateText(state string) string {
	if state == model.HealthNeedsAttention {
		return "needs attention"
	}
	return cmp.Or(state, model.HealthUnknown)
}

type tally struct {
	lost     int
	critical bool
	cost     map[string]int // by finding id
}

func (t *tally) add(f model.Finding) {
	c := costInfo
	switch {
	case f.Severity == model.SeverityCritical:
		c, t.critical = costCritical, true
	case f.Severity == model.SeverityWarn && (f.Confidence >= tentative || f.Confidence == 0): // 0: a document from before confidences
		c = costWarn
	}
	if t.cost == nil {
		t.cost = map[string]int{}
	}
	t.cost[f.ID] += c
	t.lost += c
}

func (t *tally) score() int { return max(0, 100-t.lost) }

func (t *tally) state() string {
	switch s := t.score(); {
	case t.critical || s < needsAttentionFrom:
		return model.HealthCritical
	case s < goodFrom:
		return model.HealthNeedsAttention
	case s < healthyFrom:
		return model.HealthGood
	}
	return model.HealthHealthy
}

func (t *tally) ids() []string {
	var out []string
	for id := range t.cost {
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(t.cost[b], t.cost[a]), cmp.Compare(a, b))
	})
	return out
}

// blind reports that neither the database's own counters nor its sessions could
// be read. A schema check does not look at them, and says so as a gap.
func blind(c *model.Context) bool {
	if c.Profile == "schema" {
		return false
	}
	return (c.Health == nil || !read(c.Health.Section)) && (c.Activity == nil || !read(c.Activity.Section))
}

func read(s model.Section) bool { return s.Exactness != model.ExactnessUnavailable }

// visible reports which categories c has evidence for and names what is missing.
func visible(c *model.Context) (observed map[string]bool, gaps []string) {
	observed = map[string]bool{}
	gap := func(area, why string) { gaps = append(gaps, area+": "+cmp.Or(why, "not visible to this role")) }
	// see notes one section and reports whether it could be read.
	see := func(area string, present bool, s model.Section) bool {
		switch {
		case !present:
			gap(area, "not collected")
		case !read(s):
			gap(area, s.Reason)
		default:
			return true
		}
		return false
	}
	section := func(area string, s *model.Section) bool {
		if s == nil {
			return see(area, false, model.Section{})
		}
		return see(area, true, *s)
	}

	if c.Profile == "schema" {
		gaps = []string{"only the schema was checked, not the running database"}
		observed[model.CategoryIndexing] = c.Indexes != nil && read(c.Indexes.Section)
		observed[model.CategorySecurity] = section("privileges and policies", sectionOf(c.Security))
		return observed, gaps
	}
	if !c.Server.HasPgMonitor {
		gaps = append(gaps, "the role lacks pg_monitor, so some statistics are hidden")
	}

	// known is section for what an older version or a standby does not have: only a
	// refused read is a gap.
	known := func(area string, s *model.Section) bool { return s == nil || section(area, s) }

	section("database counters", sectionOf(c.Health))
	sessions := section("sessions", sectionOf(c.Activity))
	limits := section("connection limits", sectionOf(c.Limits))
	locks := section("blocking", sectionOf(c.Locks))
	if l := c.Limits; l != nil && l.ConnectionsUnclassified > 0 {
		gap("sessions", fmt.Sprintf("the state of %d other sessions is hidden", l.ConnectionsUnclassified))
		sessions = false // their transactions, or how many of them idle, may be the problem
	}
	queries := false
	switch q := c.Queries; {
	case q != nil && !q.Enabled:
		gap("queries", "pg_stat_statements is not enabled")
	case q != nil && q.PgssHidden > 0:
		gap("queries", fmt.Sprintf("%d statements of other roles are hidden", q.PgssHidden))
	case q == nil:
		gap("queries", "not collected")
	default:
		queries = see("queries", true, q.Section)
	}
	tables := section("tables", sectionOf(c.Tables))
	indexes := section("indexes", sectionOf(c.Indexes))
	replication := section("replication", sectionOf(c.Replication))
	if c.Replication != nil {
		for _, m := range c.Replication.Unavailable {
			gap("replication", m)
			replication = false
		}
	}
	settings := known("settings", sectionOf(c.Settings))
	sequences := known("sequences", sectionOf(c.Sequences))
	archiving := c.Server.InRecovery || known("WAL archiving", sectionOf(c.Archiver))
	checksums := c.Server.VersionNum < 120000 || known("checksums", sectionOf(c.Checksums))
	collations := c.Server.VersionNum < 150000 || known("collations", sectionOf(c.Collation))
	security := section("privileges and policies", sectionOf(c.Security))

	observed[model.CategoryPerformance] = queries && sessions && locks && tables && settings
	observed[model.CategoryIndexing] = indexes && tables
	observed[model.CategoryReliability] = tables && replication && archiving && checksums && collations && settings
	observed[model.CategoryCapacity] = limits && sessions && tables && sequences && settings
	observed[model.CategorySecurity] = security && settings
	return observed, gaps
}

// sectionOf is the status of a part of the inspection, nil when it is absent.
func sectionOf[T any, P interface {
	*T
	Status() model.Section
}](p P) *model.Section {
	if p == nil {
		return nil
	}
	s := p.Status()
	return &s
}
