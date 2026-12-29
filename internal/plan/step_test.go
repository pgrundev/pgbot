package plan

import (
	"math"
	"testing"
)

func importJSON(t *testing.T, js string) *Document {
	t.Helper()
	d, err := Import([]byte(js), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func near(p *float64, want float64) bool {
	return p != nil && math.Abs(*p-want) <= 1e-6*math.Max(1, want)
}

func TestTopStep_estimated(t *testing.T) {
	// 1000 cheap lookups cost more than the scan that drives them.
	s := importJSON(t, `[{"Plan":{"Node Type":"Nested Loop","Total Cost":9100,"Plan Rows":1000,"Plans":[
		{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"a","Total Cost":100,"Plan Rows":1000},
		{"Node Type":"Index Scan","Parent Relationship":"Inner","Relation Name":"b","Index Name":"b_k","Total Cost":8.5,"Plan Rows":2}]}}]`).TopStep()
	if s.Node.Relation != "b" || s.Measured || s.Loops != 1000 || !near(s.RowsReturned, 2000) || !near(s.RowsRead, 2000) || s.Share < 0.9 {
		t.Errorf("%+v", s)
	}
	// A LIMIT pays for a part of the scan below it; the scan is still the largest step.
	s = importJSON(t, `[{"Plan":{"Node Type":"Limit","Total Cost":50,"Plan Rows":10,"Plans":[
		{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"a","Total Cost":5000,"Plan Rows":1000,"Filter":"(k = $1)"}]}}]`).TopStep()
	if s.Node.Relation != "a" || !s.Limited || s.Share != 1 || s.RowsRead != nil {
		t.Errorf("%+v", s)
	}
	if s.SeqScanReads(1e6); !near(s.RowsRead, 1e6) {
		t.Errorf("a scan reads its table: %v", s.RowsRead)
	}
	// Two workers and the leader each return their part.
	s = importJSON(t, `[{"Plan":{"Node Type":"Gather","Workers Planned":2,"Total Cost":1000,"Plan Rows":240,"Plans":[
		{"Node Type":"Seq Scan","Parallel Aware":true,"Parent Relationship":"Outer","Relation Name":"a","Total Cost":900,"Plan Rows":100}]}}]`).TopStep()
	if !near(s.RowsReturned, 240) {
		t.Errorf("rows of one worker: %v", *s.RowsReturned)
	}
	if importJSON(t, `[{"Plan":{"Node Type":"Result"}}]`).TopStep() != nil || (*Document)(nil).TopStep() != nil {
		t.Error("no costs, no largest step")
	}
}

func TestTopStep_measured(t *testing.T) {
	// The planner thought the sort was the expensive part; the scan took the time.
	s := importJSON(t, `[{"Plan":{"Node Type":"Sort","Total Cost":9000,"Plan Rows":10,"Actual Rows":10,"Actual Loops":1,"Actual Startup Time":99,"Actual Total Time":100,"Plans":[
		{"Node Type":"Seq Scan","Parent Relationship":"Outer","Relation Name":"a","Total Cost":100,"Plan Rows":10,"Filter":"(k = 1)",
		 "Actual Rows":10,"Actual Loops":1,"Actual Startup Time":0,"Actual Total Time":90,"Rows Removed by Filter":49990}]},"Execution Time":101}]`).TopStep()
	if s.Node.Relation != "a" || !s.Measured || !near(s.OwnMS, 90) || !near(&s.Share, 0.9) || !near(s.RowsRead, 50000) || !near(s.RowsReturned, 10) {
		t.Errorf("%+v", s)
	}
	for _, name := range []string{"pg16_before", "pg16_after", "pg16_spill", "pg16_timing_off", "pg18_before", "pg16_estimated"} {
		if s := capture(t, name).TopStep(); s == nil || s.Share <= 0 || s.Share > 1 {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
