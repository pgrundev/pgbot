// Package verdict judges one tested change from what a verification runner
// measured on an untouched control and on the changed candidate. The runner
// provisions, applies and times; it records facts and leaves every conclusion
// to this package, so any runner gives the same answer for the same numbers.
package verdict

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/pgrundev/pgbot/internal/verifydoc"
)

// Version is the version of the documents of this package.
const Version = "1.0.0"

// Plan is fixed before the first measurement. Adding rounds after seeing an
// undecided result would bias the interval.
type Plan struct {
	Policy        verifydoc.Policy `json:"policy"`
	Rounds        int              `json:"rounds"`          // paired rounds per query
	CallsPerRound int              `json:"calls_per_round"` // on each side
	CompareSets   int              `json:"compare_sets"`    // parameter sets whose results are compared
}

// DefaultPlan is the documented rule.
var DefaultPlan = Plan{Rounds: 15, CallsPerRound: 20, CompareSets: 25,
	Policy: verifydoc.Policy{MinEffect: verifydoc.MinEffect, MinAbsoluteMS: 0.05, MinRounds: 5, MinCalls: 100, RequireImprovement: true}}

// Criteria is what a requester may change; nil or zero keeps the default.
type Criteria struct {
	MinEffect          *float64 `json:"min_effect,omitempty"`
	RequireImprovement *bool    `json:"require_improvement,omitempty"`
	AllowRegression    bool     `json:"allow_regression,omitempty"`
	Rounds             int      `json:"rounds,omitempty"`
	CallsPerRound      int      `json:"calls_per_round,omitempty"`
}

// Resolve applies the criteria to the default plan.
func (c Criteria) Resolve() (Plan, error) {
	p := DefaultPlan
	p.Policy.AllowRegression = c.AllowRegression
	if v := c.MinEffect; v != nil {
		if !(*v >= 0.02 && *v <= 0.95) {
			return p, errors.New("min_effect must be between 0.02 and 0.95")
		}
		p.Policy.MinEffect = *v
	}
	if c.RequireImprovement != nil {
		p.Policy.RequireImprovement = *c.RequireImprovement
	}
	if c.Rounds < 0 || c.CallsPerRound < 0 {
		return p, errors.New("rounds and calls_per_round cannot be negative")
	}
	if c.Rounds > 0 {
		p.Rounds = c.Rounds
	}
	if c.CallsPerRound > 0 {
		p.CallsPerRound = c.CallsPerRound
	}
	return p, nil
}

// Checks with a meaning of their own; any other failed check fails the change.
const (
	CheckApplies   = "change_applies"
	CheckEffect    = "change_has_effect"
	CheckIdentical = "identical_results"
)

// Evidence is everything a runner recorded.
type Evidence struct {
	Policy  verifydoc.Policy  `json:"policy"`
	Seed    int64             `json:"seed"` // of the bootstrap, so the interval can be reproduced
	Checks  []verifydoc.Check `json:"checks"`
	Queries []Measured        `json:"queries"`
}

// Measured is one workload query on both sides.
type Measured struct {
	ID          string `json:"id"`
	QueryID     string `json:"query_id,omitempty"`
	Role        string `json:"role"`             // target | neighbor
	Kind        string `json:"kind"`             // read | write
	Correctness string `json:"correctness"`      // identical | different | nondeterministic | not_compared
	Failed      bool   `json:"failed,omitempty"` // the candidate raised an error; Note says which
	Note        string `json:"note,omitempty"`
	// Rounds hold the calls that succeeded on both sides, in milliseconds.
	Rounds    []Round `json:"rounds,omitempty"`
	Control   Side    `json:"control"`
	Candidate Side    `json:"candidate"`
}

// Round pairs calls made back to back with the same inputs.
type Round struct {
	Control   []float64 `json:"control_ms"`
	Candidate []float64 `json:"candidate_ms"`
}

// Side is what one side adds to the timings. Plans come from separate runs, so
// that instrumentation does not distort the timings.
type Side struct {
	Errors int               `json:"errors,omitempty"`
	Plans  []json.RawMessage `json:"plans,omitempty"` // executed plans with buffer counts, in PostgreSQL's JSON form
}

// Verdict answers two questions: may the change proceed under the policy, and
// how did the target query's speed change. Blocking a pull request over either
// is the reader's rule, not part of the answer.
type Verdict struct {
	Verdict     string            `json:"verdict"`
	Performance string            `json:"performance"`
	Reasons     []string          `json:"reasons"`
	Queries     []verifydoc.Query `json:"queries"`
}

// Judge turns the evidence into the verdict. A faster wrong answer is a failure,
// and too little evidence is never a pass.
func Judge(e Evidence) (Verdict, error) {
	v := Verdict{Verdict: verifydoc.VerdictPass, Performance: verifydoc.PerfInconclusive, Reasons: []string{}, Queries: []verifydoc.Query{}}
	p := e.Policy
	if !(p.MinEffect > 0 && p.MinEffect < 1) || p.MinRounds < 2 || p.MinCalls < 1 || !(p.MinAbsoluteMS >= 0) {
		return v, errors.New("the policy is missing or incomplete")
	}
	say := func(f string, a ...any) { v.Reasons = append(v.Reasons, fmt.Sprintf(f, a...)) }
	fail := func(f string, a ...any) { v.Verdict = verifydoc.VerdictFail; say(f, a...) }

	noEffect, broken := false, []string{}
	for _, c := range e.Checks {
		switch {
		case c.Status != "pass" && c.Status != "fail" && c.Status != "skipped":
			return v, fmt.Errorf("check %.60q has unknown status %.40q", c.Name, c.Status)
		case c.Status != "fail" || c.Name == CheckIdentical: // the queries say which one differs
		case c.Name == CheckApplies:
			fail("%s", strings.TrimSuffix("the change failed to apply: "+c.Detail, ": "))
			return v, nil // nothing after this was put to the test
		case c.Name == CheckEffect:
			noEffect = true
		default:
			broken = append(broken, c.Name)
		}
	}
	var target *verifydoc.Query
	for _, m := range e.Queries {
		q, err := m.measure(p, e.Seed)
		if err != nil {
			return v, fmt.Errorf("query %.60q: %w", m.ID, err)
		}
		v.Queries = append(v.Queries, q)
	}
	for i := range v.Queries {
		if q := &v.Queries[i]; q.Role == "target" {
			if target != nil {
				return v, errors.New("there is more than one target query")
			}
			target = q
		}
	}
	if target == nil {
		return v, errors.New("no query has the role target")
	}
	v.Performance = target.Outcome

	if len(broken) > 0 {
		fail("the change left invalid constraints, indexes or altered existing rows (%s)", strings.Join(broken, ", "))
	}
	different, failed, comparable := false, false, true
	for i, m := range e.Queries {
		if m.Failed {
			failed = true
			fail("%s no longer runs: %s", m.ID, m.Note)
		}
		different = different || m.Correctness == "different"
		comparable = comparable && m.Correctness != "nondeterministic"
		if m.Candidate.Errors > 0 {
			fail("%s raised %d error(s) on the candidate", m.ID, m.Candidate.Errors)
		}
		if q := v.Queries[i]; q.Role == "neighbor" && q.Outcome == verifydoc.PerfRegressed && !p.AllowRegression {
			fail("%s got slower: %+.0f%%", q.ID, *q.ChangePct)
		}
	}
	if different && !failed {
		fail("results differ from the control: a faster wrong answer is a failure")
	}
	if v.Verdict == verifydoc.VerdictFail {
		return v, nil
	}
	switch target.Outcome {
	case verifydoc.PerfRegressed:
		fail("the target query got slower: %+.0f%%", *target.ChangePct)
	case verifydoc.PerfInconclusive:
		v.Verdict = verifydoc.VerdictIncomplete
		say("the measurements do not support a conclusion for the target query")
	case verifydoc.PerfUnchanged:
		if p.RequireImprovement {
			fail("the expected improvement was not observed")
		}
	case verifydoc.PerfImproved:
		say("the target query is faster: %+.0f%% (paired median)", *target.ChangePct)
	}
	if noEffect {
		say("no difference in schema or rows was seen after the change")
		if v.Verdict == verifydoc.VerdictPass {
			v.Verdict = verifydoc.VerdictIncomplete // nothing was put to the test
		}
	}
	if !comparable && v.Verdict == verifydoc.VerdictPass {
		v.Verdict = verifydoc.VerdictIncomplete
		say("some results are nondeterministic, so correctness could not be confirmed")
	}
	return v, nil
}

// measure summarizes one query and decides how its speed changed.
func (m Measured) measure(p verifydoc.Policy, seed int64) (verifydoc.Query, error) {
	q := verifydoc.Query{ID: m.ID, QueryID: m.QueryID, Role: m.Role, Kind: m.Kind, Correctness: m.Correctness, Note: m.Note, Outcome: verifydoc.PerfInconclusive}
	switch {
	case m.Role != "target" && m.Role != "neighbor":
		return q, fmt.Errorf("unknown role %.40q", m.Role)
	case !slices.Contains([]string{"identical", "different", "nondeterministic", "not_compared"}, m.Correctness):
		return q, fmt.Errorf("unknown correctness %.40q", m.Correctness)
	}
	var a, b, ra, rb []float64
	for _, r := range m.Rounds {
		if len(r.Control) != len(r.Candidate) {
			return q, errors.New("a round has calls without a partner")
		}
		for _, x := range slices.Concat(r.Control, r.Candidate) {
			if !(x >= 0) || math.IsInf(x, 0) {
				return q, errors.New("a timing is not a number of milliseconds")
			}
		}
		if len(r.Control) > 0 {
			a, b = append(a, r.Control...), append(b, r.Candidate...)
			ra, rb = append(ra, median(r.Control)), append(rb, median(r.Candidate))
		}
	}
	var err error
	if q.Control, err = m.Control.summary(a); err != nil {
		return q, err
	}
	if q.Candidate, err = m.Candidate.summary(b); err != nil {
		return q, err
	}
	q.Rounds = len(ra)
	if m.Correctness == "different" {
		return q, nil // the speed of a wrong answer means nothing
	}
	if change, lo, hi, ok := pairedEffect(ra, rb, uint64(seed)); ok {
		pct := change * 100
		q.ChangePct, q.CI95Pct = &pct, []float64{lo * 100, hi * 100}
		q.Outcome = outcome(p, change, lo, hi, *q.Control.MedianMS, *q.Candidate.MedianMS, q.Rounds, len(a))
	}
	return q, nil
}

func (s Side) summary(ms []float64) (verifydoc.Side, error) {
	out := verifydoc.Side{Calls: len(ms), Errors: s.Errors}
	if s.Errors < 0 {
		return out, errors.New("a number of errors is negative")
	}
	if len(ms) > 0 {
		m, sd, busy := median(ms), stddev(ms), 0.0
		for _, x := range ms {
			busy += x / 1000
		}
		out.MedianMS, out.StddevMS = &m, &sd
		if len(ms) >= verifydoc.MinP95Calls {
			p := quantile(ms, 0.95)
			out.P95MS = &p
		}
		if busy > 0 {
			r := float64(len(ms)) / busy
			out.CallsPerSec = &r
		}
	}
	if len(s.Plans) == 0 {
		return out, nil
	}
	var shared, temp float64
	for _, raw := range s.Plans {
		n, err := readPlan(raw)
		if err != nil {
			return out, err
		}
		shared += n.Hit + n.Read
		temp += n.TempRead + n.TempWritten
		out.PlanShape = n.shape()
	}
	shared /= float64(len(s.Plans))
	temp /= float64(len(s.Plans))
	out.SharedBlocks, out.TempBlocks = &shared, &temp
	return out, nil
}

// outcome applies the policy. The whole interval has to clear the threshold: one
// fast round cannot make an improvement.
func outcome(p verifydoc.Policy, change, lo, hi, controlMS, candidateMS float64, rounds, calls int) string {
	switch {
	case rounds < p.MinRounds || calls < p.MinCalls:
		return verifydoc.PerfInconclusive
	case math.Abs(candidateMS-controlMS) < p.MinAbsoluteMS:
		return verifydoc.PerfUnchanged
	case hi <= -p.MinEffect:
		return verifydoc.PerfImproved
	case lo >= p.MinEffect:
		return verifydoc.PerfRegressed
	case lo > -p.MinEffect && hi < p.MinEffect:
		return verifydoc.PerfUnchanged
	}
	return verifydoc.PerfInconclusive
}
