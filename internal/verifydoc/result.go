package verifydoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// ResultVersion is the result schema this build reads; any 1.x is accepted.
const ResultVersion = "1.0.0"

// Verdict says whether the change may proceed. How the timings moved is a
// separate question, answered by the performance outcome.
const (
	VerdictPass        = "pass"
	VerdictFail        = "fail"
	VerdictUnsupported = "unsupported"
	VerdictIncomplete  = "incomplete"
	VerdictError       = "error"

	PerfImproved     = "improved"
	PerfRegressed    = "regressed"
	PerfUnchanged    = "unchanged"
	PerfInconclusive = "inconclusive"
)

// MinP95Calls is the fewest timed calls a 95th percentile may rest on.
const MinP95Calls = 100

// MinEffect is the smallest relative change in speed worth calling one, unless
// the requester says otherwise.
const MinEffect = 0.10

// Result is what a runner reports after testing one change on two matched copies:
// the untouched control and the candidate that received the change.
type Result struct {
	SchemaVersion string     `json:"verify_result_schema_version"`
	JobID         string     `json:"job_id"`
	RequestID     string     `json:"request_id,omitempty"`
	AdviceID      string     `json:"advice_id,omitempty"`
	TargetAlias   string     `json:"target_alias,omitempty"`
	Verdict       string     `json:"verdict"`
	Performance   string     `json:"performance"`
	Reasons       []string   `json:"reasons"`
	Change        Applied    `json:"change"`
	Manifest      Manifest   `json:"manifest"`
	Checks        []Check    `json:"checks"`
	Queries       []Query    `json:"queries"`
	Cleanup       Cleanup    `json:"cleanup"`
	Provenance    Provenance `json:"provenance"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    time.Time  `json:"finished_at"`
	Scope         string     `json:"scope"` // what the evidence covers, in words
}

// Applied describes the change the candidate received.
type Applied struct {
	Kind         string   `json:"kind"`
	SHA256       string   `json:"sha256"` // of the text that was executed
	SQL          string   `json:"sql,omitempty"`
	SchemaDiff   []string `json:"schema_diff,omitempty"`
	ApplyMS      *float64 `json:"apply_ms,omitempty"`
	AddedBytes   *int64   `json:"added_bytes,omitempty"`
	ReviewedBy   string   `json:"reviewed_by,omitempty"`
	ControlDrift []string `json:"control_drift,omitempty"` // anything here means the control was not a control
}

// Manifest is the experiment's setup, fixed before anything was timed.
type Manifest struct {
	Provider        string            `json:"provider"`
	Snapshot        string            `json:"snapshot"`
	ControlLease    string            `json:"control_lease"`
	CandidateLease  string            `json:"candidate_lease"`
	PostgresVersion string            `json:"postgres_version"`
	Settings        map[string]string `json:"settings"`
	Host            map[string]string `json:"host"`
	Seed            int64             `json:"seed"`
	Rounds          int               `json:"rounds"`
	CallsPerRound   int               `json:"calls_per_round"`
	Concurrency     int               `json:"concurrency"`
	WarmupCalls     int               `json:"warmup_calls"`
	Cache           string            `json:"cache"`
	WorkloadSHA256  string            `json:"workload_sha256"`
	Policy          Policy            `json:"policy"`
}

// Policy is the pass rule the runner committed to in advance.
type Policy struct {
	MinEffect          float64 `json:"min_effect"` // relative: 0.10 is 10%
	MinAbsoluteMS      float64 `json:"min_absolute_ms"`
	MinRounds          int     `json:"min_rounds"`
	MinCalls           int     `json:"min_calls"` // per side
	RequireImprovement bool    `json:"require_improvement"`
	AllowRegression    bool    `json:"allow_regression"` // for neighbouring queries
}

// Check is one yes/no assertion. "skipped" is not a pass.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Query is one measured statement on both copies.
type Query struct {
	ID          string    `json:"id"`
	QueryID     string    `json:"query_id,omitempty"`
	Role        string    `json:"role"` // target | neighbor
	Kind        string    `json:"kind"` // read | write
	Outcome     string    `json:"outcome"`
	Control     Side      `json:"control"`
	Candidate   Side      `json:"candidate"`
	ChangePct   *float64  `json:"change_pct,omitempty"` // below zero is faster
	CI95Pct     []float64 `json:"ci95_pct,omitempty"`
	Rounds      int       `json:"rounds"`
	Correctness string    `json:"correctness"` // identical | different | nondeterministic | not_compared
	Note        string    `json:"note,omitempty"`
}

// Side holds one copy's measurements; a nil number was not measured.
type Side struct {
	Calls        int      `json:"calls"`
	Errors       int      `json:"errors"`
	MedianMS     *float64 `json:"median_ms,omitempty"`
	P95MS        *float64 `json:"p95_ms,omitempty"`
	StddevMS     *float64 `json:"stddev_ms,omitempty"`
	CallsPerSec  *float64 `json:"calls_per_sec,omitempty"`
	SharedBlocks *float64 `json:"shared_blocks_per_call,omitempty"`
	TempBlocks   *float64 `json:"temp_blocks_per_call,omitempty"`
	PlanShape    string   `json:"plan_shape,omitempty"`
}

// Cleanup says what became of the copies.
type Cleanup struct {
	Status string   `json:"status"` // clean | pending | failed | not_needed
	Leases []string `json:"leases,omitempty"`
	Detail string   `json:"detail,omitempty"`
}

// Provenance identifies the runner and the revision it tested.
type Provenance struct {
	Runner         string `json:"runner"`
	RunnerRevision string `json:"runner_revision"`
	Repository     string `json:"repository,omitempty"`
	PullRequest    int    `json:"pull_request,omitempty"`
	BaseSHA        string `json:"base_sha,omitempty"`
	HeadSHA        string `json:"head_sha,omitempty"`
	Digest         string `json:"digest"`
	Signature      string `json:"signature,omitempty"`
}

// ReadOptions are the expectations a caller can hold a result to.
type ReadOptions struct {
	Key     []byte   // verify the signature with this key
	HeadSHA string   // refuse a result for another commit
	Request *Request // refuse a result for another request or another change
}

// ReadResult decodes and checks a result. It refuses one that is damaged,
// incomplete, contradictory, from an incompatible schema or for something other
// than what the caller expects. The string describes the signature.
func ReadResult(raw []byte, opt ReadOptions) (*Result, string, error) {
	if len(raw) > MaxBytes {
		return nil, "", fmt.Errorf("verify result is %d bytes, limit %d", len(raw), MaxBytes)
	}
	var v struct {
		Version string `json:"verify_result_schema_version"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, "", errors.New("verify result: not valid JSON")
	}
	if err := checkMajor("verify result", v.Version, ResultVersion); err != nil {
		return nil, "", err
	}
	var r Result
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, "", errors.New("verify result: a field has the wrong type")
	}
	sig, err := checkIntegrity(raw, r.Provenance.Digest, r.Provenance.Signature, opt.Key)
	if err != nil {
		return nil, "", fmt.Errorf("verify result: %w", err)
	}
	if err := r.validate(); err != nil {
		return nil, "", fmt.Errorf("verify result: %w", err)
	}
	if opt.HeadSHA != "" && !strings.EqualFold(opt.HeadSHA, r.Provenance.HeadSHA) {
		return nil, "", fmt.Errorf("verify result is stale: it tested commit %s, not %s", orNone(r.Provenance.HeadSHA), clean(opt.HeadSHA))
	}
	if q := opt.Request; q != nil {
		if r.RequestID != q.RequestID {
			return nil, "", fmt.Errorf("verify result answers request %s, not %s", orNone(r.RequestID), q.RequestID)
		}
		if r.Verdict != VerdictUnsupported && !strings.EqualFold(r.Change.SHA256, q.Change.SHA256) {
			return nil, "", errors.New("verify result tested another change than the request asked for")
		}
	}
	return &r, sig, nil
}

var reSHA256 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// validate refuses a result that lacks what its own verdict needs.
func (r *Result) validate() error {
	switch {
	case r.JobID == "":
		return errors.New("incomplete: no job_id")
	case !in(r.Verdict, VerdictPass, VerdictFail, VerdictUnsupported, VerdictIncomplete, VerdictError):
		return fmt.Errorf("unknown verdict %.40q", r.Verdict)
	case !in(r.Performance, PerfImproved, PerfRegressed, PerfUnchanged, PerfInconclusive):
		return fmt.Errorf("unknown performance outcome %.40q", r.Performance)
	case r.Change.Kind == "" || !reSHA256.MatchString(r.Change.SHA256):
		return errors.New("incomplete: the tested change is not identified")
	case r.Provenance.Runner == "" || r.Provenance.RunnerRevision == "":
		return errors.New("incomplete: the runner is not identified")
	case r.StartedAt.IsZero() || r.FinishedAt.Before(r.StartedAt):
		return errors.New("incomplete: start and finish times are missing or reversed")
	case !in(r.Cleanup.Status, "clean", "pending", "failed", "not_needed"):
		return fmt.Errorf("unknown cleanup status %.40q", r.Cleanup.Status)
	}
	passed := 0
	for _, c := range r.Checks {
		if c.Name == "" || !in(c.Status, "pass", "fail", "skipped") {
			return fmt.Errorf("check %.60q has unknown status %.40q", c.Name, c.Status)
		}
		if c.Status == "pass" {
			passed++
		}
	}
	for _, q := range r.Queries {
		if !in(q.Outcome, PerfImproved, PerfRegressed, PerfUnchanged, PerfInconclusive) || !in(q.Role, "target", "neighbor") ||
			!in(q.Correctness, "identical", "different", "nondeterministic", "not_compared") {
			return fmt.Errorf("query %.60q has an unknown role, outcome or correctness", q.ID)
		}
		for _, s := range []Side{q.Control, q.Candidate} {
			if s.Calls < 0 || s.Errors < 0 || negative(s.MedianMS) || negative(s.P95MS) {
				return fmt.Errorf("query %.60q has a negative measurement", q.ID)
			}
			if s.P95MS != nil && s.Calls < MinP95Calls {
				return fmt.Errorf("query %.60q reports a P95 from %d calls; at least %d are needed", q.ID, s.Calls, MinP95Calls)
			}
		}
		if in(q.Outcome, PerfImproved, PerfRegressed) && (q.Control.MedianMS == nil || q.Candidate.MedianMS == nil) {
			return fmt.Errorf("query %.60q claims %s without both medians", q.ID, q.Outcome)
		}
	}
	if r.Verdict != VerdictPass {
		return nil
	}
	return r.validatePass(passed)
}

// validatePass re-derives the reasons a pass is impossible, so a result cannot
// carry a green verdict over red evidence.
func (r *Result) validatePass(passed int) error {
	no := func(format string, a ...any) error {
		return fmt.Errorf("contradictory: verdict is pass but "+format, a...)
	}
	if passed == 0 {
		return no("no check passed")
	}
	for _, c := range r.Checks {
		if c.Status == "fail" {
			return no("check %.60q failed", c.Name)
		}
	}
	if len(r.Change.ControlDrift) > 0 {
		return no("the control copy changed during the test")
	}
	p := r.Manifest.Policy
	if p.RequireImprovement && r.Performance != PerfImproved {
		return no("the policy requires an improvement and performance is %s", r.Performance)
	}
	for _, q := range r.Queries {
		if q.Correctness == "different" {
			return no("query %.60q returned different results", q.ID)
		}
		if q.Outcome == PerfRegressed && (q.Role == "target" || !p.AllowRegression) {
			return no("query %.60q regressed", q.ID)
		}
	}
	return nil
}

func checkMajor(doc, got, supported string) error {
	g, _, _ := strings.Cut(got, ".")
	s, _, _ := strings.Cut(supported, ".")
	if got == "" {
		return fmt.Errorf("%s: no schema version — not this kind of document", doc)
	}
	if g != s {
		return fmt.Errorf("%s: schema version %.20q is not supported (this build reads %s.x)", doc, got, s)
	}
	return nil
}

func in(s string, set ...string) bool {
	for _, x := range set {
		if s == x {
			return true
		}
	}
	return false
}

func negative(f *float64) bool { return f != nil && (*f < 0 || math.IsNaN(*f)) }

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return clean(s)
}

// clean makes foreign text safe to print on one line.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return ' '
		}
		return r
	}, s)
}
