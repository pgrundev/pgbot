package sampler

import (
	"fmt"
	"testing"
	"time"
)

// The text map is bounded. Emptying it must not turn PGBot's own statements into
// the application's, in whichever part of a poll that happens.
func TestOwnStatementsStayOwnWhenTheTextMapIsFull(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	deltas := []StmtDelta{{Key: StmtKey{QueryID: 1}}, {Key: StmtKey{QueryID: 2}}, {Key: StmtKey{QueryID: 3}}}
	for i := range deltas {
		deltas[i].Calls = 1
	}
	fill := func(s *Sampler, n int) {
		for i := range n {
			s.remember(fmt.Sprintf("x%d", i), stmtText{text: "select"})
		}
	}
	check := func(name string, s *Sampler) {
		t.Helper()
		for _, q := range s.queries {
			if q.QueryID != "3" {
				t.Errorf("%s: PGBot's own statement %s was counted", name, q.QueryID)
			}
		}
		if len(s.queries) != 1 {
			t.Errorf("%s: %d statements, want the application's one", name, len(s.queries))
		}
	}

	// While the fetched texts are stored: 1 is known as own, 2 is learned now.
	s := clockSampler(t, at)
	s.remember("1", stmtText{own: true, final: true})
	fill(s, 19998)
	s.unknownStatements(deltas)
	s.addStatements(at, time.Second, deltas, []statementText{{QueryID: 2, Own: true}, {QueryID: 3, Query: "select 3"}})
	check("storing texts", s)

	// While the texts are being fetched: the activity poll fills the map.
	s = clockSampler(t, at)
	s.remember("1", stmtText{own: true, final: true})
	fill(s, 19990)
	s.unknownStatements(deltas)
	for i := range 20 {
		s.remember(fmt.Sprintf("y%d", i), stmtText{text: "select"})
	}
	s.addStatements(at, time.Second, deltas, []statementText{{QueryID: 2, Own: true}, {QueryID: 3, Query: "select 3"}})
	check("during the query", s)
	fill(s, 60000)
	if len(s.texts) > 20003 {
		t.Errorf("the map grew to %d", len(s.texts))
	}
}
