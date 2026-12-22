package analysis

import (
	"slices"
	"strings"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
)

// maxFolded is how many recommendations an inspection carries.
const maxFolded = 5

// toldBy maps a rule to the findings that already say the same thing.
var toldBy = map[string][]string{
	"vacuum.overdue":             {"autovacuum_starved", "table_bloat", "table_never_vacuumed"},
	"vacuum.autovacuum_disabled": {"autovacuum_disabled_on_table"},
	"vacuum.freeze_overdue":      {"txid_wraparound", "mxid_wraparound"},
	"vacuum.horizon_blocked":     {"vacuum_horizon_blocked", "prepared_xact_abandoned"},
	"vacuum.analyze_overdue":     {"stale_statistics", "never_analyzed"},
	"index.invalid":              {"index_invalid"},
	"index.duplicate":            {"redundant_indexes"},
	"index.overlapping":          {"redundant_indexes"},
	"index.unused":               {"unused_indexes"},
	"index.foreign_key":          {"fk_unindexed"},
	"query.slower_per_call":      {"query_slowdown"},
	"query.spills_every_call":    {"work_mem_low"},
}

// always are worth a line at info severity too: they are the findings' blind
// spot, and quiet unless there is real evidence.
var always = []string{"index.missing", "query.more_calls", "query.slower_per_call"}

// Fold adds to an inspection the few strongest recommendations its findings do
// not already tell, and the areas it could not see. A healthy database gets
// neither. It needs c.Findings. ev carries windows and plans of the local
// history; without windows, c.Baseline is what queries are compared with.
func Fold(c *model.Context, ev Evidence) {
	ev.Snapshot, ev.Previous, ev.Dismissed = c, c.Baseline, c.Dismissed
	r := Analyze(ev, "all")
	c.QueryComparison = nil
	if q := r.Comparison; q != nil && q.Baseline != nil && q.Source != "" {
		c.QueryComparison = &model.ComparedPeriods{Source: q.Source, Baseline: model.Period(*q.Baseline), Current: model.Period(*q.Current)}
	}
	c.NotChecked = r.NotChecked
	if slices.ContainsFunc(c.Findings, func(f model.Finding) bool { return f.ID == "pg_stat_statements_missing" }) {
		c.NotChecked = slices.DeleteFunc(c.NotChecked, func(u model.Unchecked) bool { return u.Area == "query workload" })
	}
	c.Advice = nil
	for _, a := range r.Advice {
		if len(c.Advice) == maxFolded {
			break
		}
		if c.Dismissed[a.ID] || a.Confidence < 0.5 || a.Severity == model.SeverityInfo && !slices.Contains(always, a.Rule) || told(c.Findings, a) {
			continue
		}
		c.Advice = append(c.Advice, model.AdviceRef{ID: a.ID, Advisor: a.Advisor, Rule: a.Rule, Severity: a.Severity,
			Title: a.Title, Object: a.Object, QueryID: a.QueryID, Basis: a.Basis, Confidence: a.Confidence})
	}
}

func told(fs []model.Finding, a advice.Advice) bool {
	for _, f := range fs {
		if !slices.Contains(toldBy[a.Rule], f.ID) {
			continue
		}
		// A finding about other objects does not cover this one.
		switch {
		case a.QueryID != "":
			// query_slowdown names only the worst query.
			if f.ID != "query_slowdown" || strings.Contains(f.Title, "Query "+a.QueryID+" ") {
				return true
			}
		case len(f.Objects) == 0 || slices.Contains(f.Objects, a.Object):
			return true
		case strings.HasPrefix(a.Rule, "index.") && slices.ContainsFunc(f.Objects, func(o string) bool { return strings.HasPrefix(a.Object, o+"(") }):
			return true
		}
	}
	return false
}
