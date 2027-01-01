package report

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestHTML_showsTheFixEscaped(t *testing.T) {
	c := &model.Context{Findings: []model.Finding{{ID: "fk_unindexed", Severity: "warn", Title: "t",
		Fix: &model.Fix{SQL: `CREATE INDEX "<b>";`, Risk: "low", Notes: []string{"read this first"}}}}}
	html := Render(c, "test")
	for _, want := range []string{"CREATE INDEX &#34;&lt;b&gt;&#34;;", "low risk", "read this first"} {
		if !strings.Contains(html, want) {
			t.Errorf("no %q", want)
		}
	}
}
