package verdict

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/pgrundev/pgbot/internal/verifydoc"
)

func median(v []float64) float64 { return quantile(v, 0.5) }

// quantile interpolates between the two nearest values.
func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return math.NaN()
	}
	s := slices.Sorted(slices.Values(v))
	pos := q * float64(len(s)-1)
	lo := int(pos)
	hi := min(lo+1, len(s)-1)
	return s[lo] + (pos-float64(lo))*(s[hi]-s[lo])
}

func stddev(v []float64) float64 {
	if len(v) < 2 {
		return 0
	}
	mean, sum := 0.0, 0.0
	for _, x := range v {
		mean += x / float64(len(v))
	}
	for _, x := range v {
		sum += (x - mean) * (x - mean)
	}
	return math.Sqrt(sum / float64(len(v)-1))
}

const resamples = 2000

// pairedEffect is the median change per round (candidate/control - 1) with a
// 95% interval from a seeded bootstrap over the rounds. The round is the unit,
// not the call: calls of one round share whatever the machine was doing.
func pairedEffect(control, candidate []float64, seed uint64) (change, lo, hi float64, ok bool) {
	var logs []float64
	for i := range min(len(control), len(candidate)) {
		if control[i] > 0 && candidate[i] > 0 {
			logs = append(logs, math.Log(candidate[i]/control[i]))
		}
	}
	if len(logs) < 2 {
		return 0, 0, 0, false
	}
	r := rand.New(rand.NewPCG(seed, 1))
	medians, sample := make([]float64, resamples), make([]float64, len(logs))
	for i := range medians {
		for j := range sample {
			sample[j] = logs[r.IntN(len(logs))]
		}
		medians[i] = median(sample)
	}
	pct := func(x float64) float64 { return math.Exp(x) - 1 }
	return pct(median(logs)), pct(quantile(medians, 0.025)), pct(quantile(medians, 0.975)), true
}

// Paired compares the time per call in equal intervals before and after a change, in
// the order of the pairs, by the rule for the rounds of a test. controlMS and
// candidateMS are the times per call of all intervals together, and calls is the
// number of calls on the side that has fewer. ok is false without two pairs.
func Paired(p verifydoc.Policy, control, candidate []float64, controlMS, candidateMS float64, calls int, seed uint64) (e Effect, ok bool) {
	if e.Change, e.Low, e.High, ok = pairedEffect(control, candidate, seed); !ok {
		return e, false
	}
	e.Outcome = outcome(p, e.Change, e.Low, e.High, controlMS, candidateMS, min(len(control), len(candidate)), calls)
	return e, true
}

// Effect is a relative change with its 95% interval, and what the policy makes of it.
type Effect struct {
	Outcome           string // a performance outcome of a test
	Change, Low, High float64
}

// node is the part of an executed plan the summary needs. The buffer counts of
// a node include its children.
type node struct {
	Type        string  `json:"Node Type"`
	Index       string  `json:"Index Name"`
	Relation    string  `json:"Relation Name"`
	Hit         float64 `json:"Shared Hit Blocks"`
	Read        float64 `json:"Shared Read Blocks"`
	TempRead    float64 `json:"Temp Read Blocks"`
	TempWritten float64 `json:"Temp Written Blocks"`
	Plans       []node  `json:"Plans"`
}

func readPlan(raw json.RawMessage) (node, error) {
	var doc []struct{ Plan node }
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc) == 0 || doc[0].Plan.Type == "" {
		return node{}, errors.New("a plan is not in PostgreSQL's JSON form")
	}
	return doc[0].Plan, nil
}

// shape names the nodes and what they read, without costs or conditions.
func (n node) shape() string {
	s := n.Type
	if on := n.Index; on != "" {
		s += " " + on
	} else if n.Relation != "" {
		s += " " + n.Relation
	}
	var kids []string
	for _, k := range n.Plans {
		kids = append(kids, k.shape())
	}
	if len(kids) > 0 {
		s += " > " + strings.Join(kids, ", ")
	}
	return s
}
