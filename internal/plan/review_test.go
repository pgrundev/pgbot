package plan

import (
	"encoding/json"
	"strings"
	"testing"
)

func observe(t *testing.T, js string) []Finding {
	t.Helper()
	d, err := Import([]byte(js), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d.Observations()
}

// A HAVING filter works on groups: no index avoids making them.
func TestObservations_groupFilterIsNotAnIndexCase(t *testing.T) {
	for _, f := range observe(t, `[{"Plan":{"Node Type":"Aggregate","Strategy":"Hashed","Plan Rows":100,"Actual Rows":100,"Actual Loops":1,
		"Filter":"(count(*) > 100)","Rows Removed by Filter":900000}}]`) {
		if f.Rule == "filter_discard" {
			t.Errorf("index advice for a group filter: %+v", f)
		}
	}
}

// EXISTS stops at the first row, so fewer rows than planned proves nothing.
func TestObservations_existsStopsEarly(t *testing.T) {
	for _, f := range observe(t, `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"a","Plan Rows":5000,"Actual Rows":5000,"Actual Loops":1,"Plans":[
		{"Node Type":"Seq Scan","Parent Relationship":"SubPlan","Subplan Name":"SubPlan 1","Relation Name":"b","Plan Rows":100000,"Actual Rows":1,"Actual Loops":5000}]}}]`) {
		if f.Rule == "estimate_miss" {
			t.Errorf("a subplan that stopped early is called a wrong estimate: %+v", f)
		}
	}
}

// Every read cleans the text again. If that changed it, the id would no longer
// match and the next read would refuse the document as edited.
func TestDocument_survivesRepeatedReads(t *testing.T) {
	for _, q := range []string{
		"SELECT a -- the owner's\nFROM t /* x */ WHERE b = 1", "SELECT f($$a$$, $$b$$)", `SELECT "a""b", "unclosed`, "SELECT '", "SELECT $x$ cut",
		"SELECT " + strings.Repeat("a.b = 'x' /* c */ AND ", 200), strings.Repeat("é'x'", 900), "SELECT '" + strings.Repeat("x", 5000), "SELECT 1 - - 2 -", "SELECT --", "a -/*x*/- b, $$x$$/**/$$y$$",
		"a -- x\n-- y\n/* z */ - /* w */ - b",
	} {
		if once := CleanExpr(q); CleanExpr(once) != once || len(once) > maxExprBytes {
			t.Errorf("%.60q: cleaned again %.80q becomes %.80q", q, once, CleanExpr(once))
		}
		js, _ := json.Marshal(map[string]any{"Query Text": q, "Plan": map[string]any{"Node Type": "Result", "Filter": q}})
		d, err := Import(js, ImportOptions{})
		for i := 0; i < 3 && err == nil; i++ {
			js, _ = json.Marshal(d)
			d, err = DecodeDocument(js)
		}
		if err != nil {
			t.Errorf("%.60q: %v", q, err)
		}
	}
}
