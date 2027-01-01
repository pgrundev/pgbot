package analysis

import (
	"fmt"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
)

// Plans reads captured plans that really ran. An estimated plan has nothing to
// check its guesses against, so it yields no advice.
func Plans(docs []*plan.Document) []advice.Advice {
	var out []advice.Advice
	seen := map[string]bool{}
	for _, d := range docs {
		if d.Mode != plan.ModeExecuted || seen[d.StructureHash+d.QueryID] {
			continue
		}
		seen[d.StructureHash+d.QueryID] = true
		for i, o := range d.Observations() {
			a := advice.Advice{
				Advisor: advice.AdvisorPlan, Rule: "plan." + o.Rule, Severity: model.SeverityInfo, Title: o.Title,
				Object: o.Object, QueryID: d.QueryID, Basis: advice.BasisWorkload, Confidence: 0.6,
				Window:      &advice.Window{From: d.ObservedAt, To: d.ObservedAt},
				Evidence:    []advice.Evidence{text("plan", d.PlanID), text("step", o.Step)},
				Limitations: []string{"one captured execution; other parameter values may plan and run differently"},
				Action:      o.Next, Rollback: "nothing is changed by this advice",
				Verify: advice.Verify{Reason: "needs an index or a rewrite to test"},
			}
			for _, v := range o.Values {
				a.Evidence = append(a.Evidence, num(v.Name, v.Value, v.Unit, model.ExactnessScraped))
			}
			// A step without a table, or a plan without a query, names no subject by
			// itself: the plan's shape and the step's place in the list do.
			if a = finish(a); o.Object == "" || d.QueryID == "" {
				a.ID = advice.StableID(a.Rule, o.Object, fmt.Sprint(d.QueryID, "/", d.StructureHash, "/", i))
			}
			out = append(out, a)
		}
	}
	return out
}
