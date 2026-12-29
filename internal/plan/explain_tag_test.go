package plan

import (
	"strings"
	"testing"
)

// The EXPLAIN pgbot sends carries its marker after the first keyword, so the
// top-queries filter keeps it out of the application's statements.
func TestExplainStatement_isMarkedAsPGBots(t *testing.T) {
	for _, v := range []struct {
		version int
		verbose bool
		want    string
	}{
		{180000, false, "EXPLAIN /* pgbot:engine */ (GENERIC_PLAN, FORMAT JSON) SELECT 1"},
		{180000, true, "EXPLAIN /* pgbot:engine */ (GENERIC_PLAN, VERBOSE, FORMAT JSON) SELECT 1"},
		{150000, false, "EXPLAIN /* pgbot:engine */ (FORMAT JSON) SELECT 1"},
	} {
		got, err := explainStatement("SELECT 1", v.version, v.verbose)
		if err != nil || got != v.want {
			t.Errorf("%d verbose=%v: %q, %v", v.version, v.verbose, got, err)
		}
	}
	if _, err := explainStatement("UPDATE t SET a = 1", 180000, false); err == nil {
		t.Error("a write must not be explained")
	}
	if got, _ := explainStatement("SELECT 1", 180000, false); strings.Count(got, "/* pgbot:") != 1 {
		t.Errorf("one marker: %q", got)
	}
}
