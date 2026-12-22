package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/advisor"
)

// "Nothing found" is only good news when everything was checked.
func TestAdvisorReport_goodSignOnlyWhenComplete(t *testing.T) {
	gap := advisor.Stats{QueriesConsidered: 7, Unplanned: []advisor.Unplanned{{SharePct: 93, Reason: advisor.ReasonPermission, SQLState: "42501", Object: "table orders"}}}.NotPlanned()
	for name, c := range map[string]struct {
		in   AdvisorInput
		good bool
	}{
		"complete":         {AdvisorInput{Considered: 7, Planned: 7}, true},
		"not planned":      {AdvisorInput{Considered: 7, Planned: 6, NotPlanned: gap}, false},
		"stale statistics": {AdvisorInput{Considered: 7, Planned: 7, SkippedStale: 1}, false},
		"nothing to check": {AdvisorInput{}, false},
	} {
		var b bytes.Buffer
		if err := AdvisorReport(&b, c.in); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(b.String(), "good sign") || strings.Contains(b.String(), "✓"); got != c.good {
			t.Errorf("%s: good news = %v, want %v\n%s", name, got, c.good, b.String())
		}
	}
}
