package analysis

import (
	"fmt"
	"slices"
	"time"

	"github.com/pgrundev/pgbot/internal/plan"
)

// PlanRef names one captured plan.
type PlanRef struct {
	PlanID        string    `json:"plan_id"`
	ObservedAt    time.Time `json:"observed_at"`
	Mode          string    `json:"mode"` // estimated | executed
	StructureHash string    `json:"structure_hash"`
}

// PlanEvidence links a changed query to the plans captured around the change.
// One side can be missing; Summary then says so.
type PlanEvidence struct {
	Before *PlanRef `json:"before,omitempty"` // the last one before the current window
	After  *PlanRef `json:"after,omitempty"`  // the first one since that differs from Before, else the first
	// StructureChanged is unknown (absent) with one side missing.
	StructureChanged *bool  `json:"structure_changed,omitempty"`
	Summary          string `json:"summary"`
	Diff             string `json:"diff_command,omitempty"`
}

// plansAround picks the plans on both sides of c's start, nil when none was
// captured for this query. A plan taken after the window ended is still "after":
// the history runs a minute or two behind, and a plan is often imported just now.
func plansAround(plans []*plan.Document, id string, b, c *QueryWindow) *PlanEvidence {
	var before *plan.Document
	var after []*plan.Document
	for _, p := range plans {
		switch {
		case p.QueryID != id || p.Linkage != plan.LinkQueryID:
		case !p.ObservedAt.Before(c.From):
			after = append(after, p)
		case before == nil || p.ObservedAt.After(before.ObservedAt):
			before = p
		}
	}
	if before == nil && len(after) == 0 {
		return nil
	}
	ref := func(p *plan.Document) *PlanRef {
		return &PlanRef{PlanID: p.PlanID, ObservedAt: p.ObservedAt.UTC(), Mode: p.Mode, StructureHash: p.StructureHash}
	}
	named := func(p *plan.Document) string {
		return fmt.Sprintf("%s (%s)", p.PlanID, p.ObservedAt.UTC().Format("2006-01-02 15:04:05 MST"))
	}
	split := c.From.UTC().Format("15:04 MST")
	if len(after) == 0 {
		return &PlanEvidence{Before: ref(before),
			Summary: fmt.Sprintf("%s was captured before %s and none since, so whether the plan changed is unknown", named(before), split)}
	}
	slices.SortFunc(after, func(x, y *plan.Document) int { return x.ObservedAt.Compare(y.ObservedAt) })
	next := after[0]
	if before == nil {
		return &PlanEvidence{After: ref(next),
			Summary: fmt.Sprintf("%s was captured after %s and none before, so whether the plan changed is unknown", named(next), split)}
	}
	// The change can fall later than the window's start, so the first plan with
	// another structure tells more than the first plan.
	changed := false
	if i := slices.IndexFunc(after, func(p *plan.Document) bool { return p.StructureHash != before.StructureHash }); i >= 0 {
		next, changed = after[i], true
	}
	e := &PlanEvidence{Before: ref(before), After: ref(next), StructureChanged: &changed,
		Diff: "pgbot plan diff " + before.PlanID + " " + next.PlanID}
	word := "the structure is the same"
	if changed {
		word = "the structure changed"
	}
	e.Summary = fmt.Sprintf("%s: last before %s, first after %s", word, named(before), named(next))
	if before.ObservedAt.Before(b.From) {
		e.Summary += "; the earlier one is older than the baseline period"
	}
	if before.Mode != next.Mode {
		e.Summary += "; one is only estimated"
	}
	return e
}
