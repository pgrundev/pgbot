package verdict

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/verifydoc"
)

func TestOutcome(t *testing.T) {
	for _, c := range []struct {
		change, lo, hi, control, candidate float64
		rounds, calls                      int
		want                               string
	}{
		{-0.9, -0.95, -0.85, 20, 2, 7, 140, "improved"},
		{-0.9, -0.95, -0.85, 20, 2, 1, 140, "inconclusive"},   // one round
		{-0.9, -0.95, -0.85, 20, 2, 7, 20, "inconclusive"},    // few calls
		{-0.2, -0.4, 0.1, 20, 16, 7, 140, "inconclusive"},     // wide interval
		{-0.12, -0.14, -0.09, 20, 17, 7, 140, "inconclusive"}, // interval touches the threshold
		{0.5, 0.4, 0.6, 10, 15, 7, 140, "regressed"},
		{0.01, -0.02, 0.03, 10, 10.1, 7, 140, "unchanged"},
		{0.5, 0.4, 0.6, 0.02, 0.03, 7, 140, "unchanged"}, // ten microseconds
	} {
		if got := outcome(DefaultPlan.Policy, c.change, c.lo, c.hi, c.control, c.candidate, c.rounds, c.calls); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

func TestPairedEffect(t *testing.T) {
	if _, _, _, ok := pairedEffect([]float64{0, 1}, []float64{1, 1}, 1); ok {
		t.Error("a control round of zero must be skipped, not divided by")
	}
	if ch, lo, hi, _ := pairedEffect([]float64{10, 10, 10}, []float64{5, 5, 5}, 1); math.Abs(ch+0.5) > 1e-9 || lo > ch+1e-9 || hi < ch-1e-9 {
		t.Errorf("effect %v [%v, %v]", ch, lo, hi)
	}
}

// rounds are n rounds of 20 calls around the two medians, with a small wave.
func rounds(n int, control, candidate float64) (out []Round) {
	for i := range n {
		var r Round
		for j := range 20 {
			f := 1 + 0.02*float64((i*7+j*3)%5-2)
			r.Control, r.Candidate = append(r.Control, control*f), append(r.Candidate, candidate*f)
		}
		out = append(out, r)
	}
	return out
}

func evidence(change func(*Evidence)) Evidence {
	e := Evidence{Policy: DefaultPlan.Policy, Seed: 1,
		Checks: []verifydoc.Check{{Name: CheckApplies, Status: "pass"}, {Name: CheckEffect, Status: "pass"}, {Name: "existing_rows", Status: "pass"}, {Name: CheckIdentical, Status: "pass"}},
		Queries: []Measured{{ID: "main", Role: "target", Kind: "read", Correctness: "identical", Rounds: rounds(15, 10, 1)},
			{ID: "other", Role: "neighbor", Kind: "write", Correctness: "not_compared", Rounds: rounds(15, 5, 5)}}}
	change(&e)
	return e
}

func TestJudge(t *testing.T) {
	failCheck := func(name, detail string) func(*Evidence) {
		return func(e *Evidence) {
			for i := range e.Checks {
				if e.Checks[i].Name == name {
					e.Checks[i].Status, e.Checks[i].Detail = "fail", detail
				}
			}
		}
	}
	for _, c := range []struct {
		name, verdict, performance, reason string
		change                             func(*Evidence)
	}{
		{"faster", "pass", "improved", "faster: -90%", func(*Evidence) {}},
		{"no gain", "fail", "unchanged", "expected improvement", func(e *Evidence) { e.Queries[0].Rounds = rounds(15, 10, 10) }},
		{"no gain is accepted", "pass", "unchanged", "", func(e *Evidence) { e.Queries[0].Rounds, e.Policy.RequireImprovement = rounds(15, 10, 10), false }},
		{"slower", "fail", "regressed", "target query got slower: +50%", func(e *Evidence) { e.Queries[0].Rounds = rounds(15, 10, 15) }},
		{"neighbour slower", "fail", "improved", "other got slower", func(e *Evidence) { e.Queries[1].Rounds = rounds(15, 5, 9) }},
		{"neighbour may be slower", "pass", "improved", "", func(e *Evidence) { e.Queries[1].Rounds, e.Policy.AllowRegression = rounds(15, 5, 9), true }},
		{"wrong rows", "fail", "inconclusive", "faster wrong answer", func(e *Evidence) { e.Queries[0].Correctness = "different"; failCheck(CheckIdentical, "")(e) }},
		{"query breaks", "fail", "inconclusive", "no longer runs: undefined column", func(e *Evidence) {
			e.Queries[0].Correctness, e.Queries[0].Failed, e.Queries[0].Note = "different", true, "undefined column"
		}},
		{"errors while timed", "fail", "improved", "raised 2 error(s)", func(e *Evidence) { e.Queries[1].Candidate.Errors = 2 }},
		{"does not apply", "fail", "inconclusive", "failed to apply: SQLSTATE 42P01", failCheck(CheckApplies, "SQLSTATE 42P01")},
		{"rows altered", "fail", "improved", "altered existing rows", failCheck("existing_rows", "")},
		{"nothing changed", "incomplete", "improved", "no difference in schema", failCheck(CheckEffect, "")},
		{"nondeterministic", "incomplete", "improved", "nondeterministic", func(e *Evidence) { e.Queries[0].Correctness = "nondeterministic" }},
		{"few rounds", "incomplete", "inconclusive", "do not support", func(e *Evidence) { e.Queries[0].Rounds = rounds(3, 10, 1) }},
		{"not timed", "incomplete", "inconclusive", "do not support", func(e *Evidence) { e.Queries[0].Rounds = nil }},
	} {
		e := evidence(c.change)
		v, err := Judge(e)
		if err != nil || v.Verdict != c.verdict || v.Performance != c.performance || !strings.Contains(strings.Join(v.Reasons, "; "), c.reason) {
			t.Errorf("%s: %s, %s, %q, %v", c.name, v.Verdict, v.Performance, v.Reasons, err)
		}
		if again, _ := Judge(e); !reflect.DeepEqual(v, again) {
			t.Errorf("%s: not repeatable", c.name)
		}
	}
}

func TestJudgeRefusesBadEvidence(t *testing.T) {
	for name, change := range map[string]func(*Evidence){
		"no policy":     func(e *Evidence) { e.Policy = verifydoc.Policy{} },
		"no target":     func(e *Evidence) { e.Queries[0].Role = "neighbor" },
		"two targets":   func(e *Evidence) { e.Queries[1].Role = "target" },
		"no partner":    func(e *Evidence) { e.Queries[0].Rounds[0].Control = []float64{1} },
		"negative time": func(e *Evidence) { e.Queries[0].Rounds[0].Control[0] = -1 },
		"role":          func(e *Evidence) { e.Queries[0].Role = "x" },
		"correctness":   func(e *Evidence) { e.Queries[0].Correctness = "" },
		"check":         func(e *Evidence) { e.Checks[0].Status = "ok" },
		"plan":          func(e *Evidence) { e.Queries[0].Control.Plans = []json.RawMessage{json.RawMessage(`{}`)} },
	} {
		if v, err := Judge(evidence(change)); err == nil {
			t.Errorf("%s: judged %+v", name, v)
		}
	}
}

func TestPlansAreSummarized(t *testing.T) {
	plan := json.RawMessage(`[{"Plan":{"Node Type":"Sort","Shared Hit Blocks":90,"Shared Read Blocks":10,"Temp Read Blocks":4,"Temp Written Blocks":4,
		"Plans":[{"Node Type":"Index Scan","Index Name":"orders_pkey","Relation Name":"orders"},{"Node Type":"Seq Scan","Relation Name":"customers"}]}}]`)
	v, err := Judge(evidence(func(e *Evidence) { e.Queries[0].Candidate.Plans = []json.RawMessage{plan, plan} }))
	if err != nil {
		t.Fatal(err)
	}
	s := v.Queries[0].Candidate
	if *s.SharedBlocks != 100 || *s.TempBlocks != 8 || s.PlanShape != "Sort > Index Scan orders_pkey, Seq Scan customers" || s.Calls != 300 || s.P95MS == nil {
		t.Errorf("%+v", s)
	}
}

func TestCriteria(t *testing.T) {
	x, no := 0.25, false
	p, err := Criteria{MinEffect: &x, RequireImprovement: &no, Rounds: 7}.Resolve()
	if err != nil || p.Policy.MinEffect != 0.25 || p.Policy.RequireImprovement || p.Rounds != 7 || p.CallsPerRound != 20 || p.Policy.MinCalls != 100 {
		t.Errorf("%+v %v", p, err)
	}
	for _, bad := range []float64{0, 0.01, 0.96, math.NaN()} {
		if _, err := (Criteria{MinEffect: &bad}).Resolve(); err == nil {
			t.Errorf("min_effect %v accepted", bad)
		}
	}
}
