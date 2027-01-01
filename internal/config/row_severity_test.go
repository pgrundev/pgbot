package config

import (
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

// Ignoring the one table that made a finding critical leaves the severity of the rest.
func TestApply_ignoredRowNoLongerSetsTheSeverity(t *testing.T) {
	finding := func() []model.Finding {
		return []model.Finding{{ID: "table_exposed_without_rls", Severity: "critical", Title: "2 table(s) open",
			Objects: []string{"public.a", "public.b"}, Evidence: []string{"a", "b"}, RowSeverities: []string{"critical", "warn"}}}
	}
	for object, want := range map[string]string{"public.a": "warn", "public.b": "critical"} {
		c := &Config{Ignore: []IgnoreRule{{Finding: "table_exposed_without_rls", Object: object}}}
		if f := c.Apply(finding(), time.Now())[0]; f.Severity != want || f.Suppressed || len(f.RowSeverities) != 1 {
			t.Errorf("without %s: %+v", object, f)
		}
	}
	c := &Config{Severity: map[string]string{"table_exposed_without_rls": "info"}, Ignore: []IgnoreRule{{Finding: "table_exposed_without_rls", Object: "public.a"}}}
	if f := c.Apply(finding(), time.Now())[0]; f.Severity != "info" {
		t.Errorf("a configured severity was changed: %s", f.Severity)
	}
}
