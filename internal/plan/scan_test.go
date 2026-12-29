package plan

import (
	"strings"
	"testing"
)

// A scan is judged by the rows it reads. Before, only the rows it returned were
// looked at, so the missing index was the one case that stayed silent.
func TestObserve_seqScanIsJudgedByWhatItReads(t *testing.T) {
	const index = "An index on the filter's columns"
	for _, c := range []struct {
		name     string
		n        Node
		want     string // "" = no observation
		noAdvice bool
	}{
		{name: "few rows of a large table", n: Node{TableRows: 5e6, PlanRows: 12, Filter: "(customer_id = $1)"}, want: index},
		{name: "most of a large table", n: Node{TableRows: 5e6, PlanRows: 4e6, Filter: "(status = $1)"}, want: "too large a part", noAdvice: true},
		{name: "all of a large table", n: Node{TableRows: 5e6, PlanRows: 5e6}, want: "no condition", noAdvice: true},
		{name: "few rows of a small table", n: Node{TableRows: 900, PlanRows: 1, Filter: "(code = $1)"}},
		{name: "size unknown, small result", n: Node{PlanRows: 12, Filter: "(a = $1)"}},
		{name: "size unknown, large result", n: Node{PlanRows: 2.5e6, Filter: "(a = $1)"}, want: "if that filter is selective"},
	} {
		c.n.NodeType, c.n.RelationName = "Seq Scan", "orders"
		obs := Observe(&c.n)
		if c.want == "" {
			if len(obs) != 0 {
				t.Errorf("%s: want silence, got %+v", c.name, obs)
			}
			continue
		}
		if len(obs) != 1 || obs[0].Level != LevelWarn || !strings.Contains(obs[0].Text, c.want) {
			t.Errorf("%s: %+v", c.name, obs)
		} else if c.noAdvice && strings.Contains(obs[0].Text, index) {
			t.Errorf("%s: an index would not help: %s", c.name, obs[0].Text)
		}
	}
}

func TestObserve_seqScanParallelAndLimited(t *testing.T) {
	// 2 workers and the leader: 200K rows each are 480K in all, 48% of the table.
	n := &Node{NodeType: "Gather", WorkersPlanned: 2, Plans: []Node{
		{NodeType: "Seq Scan", ParallelAware: true, RelationName: "e", TableRows: 1e6, PlanRows: 2e5, Filter: "(k = $1)"}}}
	if obs := Observe(n); len(obs) != 1 || !strings.Contains(obs[0].Text, "480.0K") {
		t.Errorf("rows of one worker are not the result: %+v", obs)
	}
	scan := Node{NodeType: "Seq Scan", RelationName: "e", TableRows: 1e6, PlanRows: 50, Filter: "(k = $1)"}
	if obs := Observe(&Node{NodeType: "Limit", Plans: []Node{scan}}); len(obs) != 1 || !strings.Contains(obs[0].Text, "at worst all 1.0M") {
		t.Errorf("a LIMIT can end the scan early: %+v", obs)
	}
	sorted := &Node{NodeType: "Limit", Plans: []Node{{NodeType: "Sort", PlanRows: 50, Plans: []Node{scan}}}}
	if obs := Observe(sorted); len(obs) != 1 || !strings.Contains(obs[0].Text, "reads the whole table") {
		t.Errorf("a sort reads everything first: %+v", obs)
	}
}
