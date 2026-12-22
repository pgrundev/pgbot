package analysis

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

// FromPlanner turns HypoPG-validated candidates into advice.
func FromPlanner(c *model.Context, recs []advisor.Recommendation) []advice.Advice {
	var out []advice.Advice
	for _, r := range recs {
		t, _ := findTable(c, r.Schema, r.Table)
		t.Schema, t.Name = r.Schema, r.Table
		keys := make([]string, len(r.Columns))
		for i, col := range r.Columns {
			keys[i] = conn.QuoteIdent(col)
			if i < len(r.Candidate.Order) && r.Candidate.Order[i] != "" {
				keys[i] += " " + r.Candidate.Order[i]
			}
		}
		a := advice.Advice{
			Advisor: advice.AdvisorIndex, Rule: "index.missing", Severity: model.SeverityWarn, Basis: advice.BasisPlanner,
			Object: indexObject(r.Schema, r.Table, keys), QueryID: strconv.FormatInt(r.QueryID, 10),
			Title:      fmt.Sprintf("Index on %s.%s (%s): the planner would use it, estimated cost %.0f%% lower", r.Schema, r.Table, strings.Join(keys, ", "), r.ImprovementPct()),
			Confidence: r.Confidence,
			Evidence: []advice.Evidence{
				versus("planner cost", r.CostBefore, r.CostAfter, "cost units", exactEstimated),
				num("index size", float64(r.EstimatedBytes), "bytes", exactEstimated),
				num("calls", float64(r.Calls), "calls", model.ExactnessCumulative),
				num("share of all execution time", r.SharePct/100, "ratio", model.ExactnessCumulative),
				text("query "+strconv.FormatInt(r.QueryID, 10), clipText(conn.ScrubQueryText(r.QueryText), 300)),
			},
			Assumptions: []string{"table statistics are current and the generic plan is representative of real parameter values"},
			Verify:      advice.Verify{Eligible: true, Kind: "create_index"},
		}
		for _, cv := range r.Caveats {
			if !strings.HasPrefix(cv, "build with CREATE INDEX CONCURRENTLY") { // the action says so
				a.Limitations = append(a.Limitations, cv)
			}
		}
		if r.Calls < minCandidateCalls {
			a.Severity, a.Confidence = model.SeverityInfo, min(a.Confidence, 0.3)
			a.Limitations = append(a.Limitations, fmt.Sprintf("the query ran only %d time(s); an index must earn its upkeep", r.Calls))
		} else if r.SharePct < 100*minCandidateShare {
			a.Severity = model.SeverityInfo
		}
		createIndex(c, &a, t, keys)
		out = append(out, a)
	}
	return out
}
