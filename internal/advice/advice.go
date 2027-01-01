// Package advice is the common shape of every deterministic recommendation —
// index, query, vacuum and plan advisors all emit it, and the CLI, JSON, MCP,
// review prompts, workbooks and any other client render it. A recommendation
// carries its evidence, what is not known, the risk, and how to check it; it
// never claims more than the evidence supports.
package advice

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// SchemaVersion versions the advice documents.
const SchemaVersion = "1.0.0"

// Advisors.
const (
	AdvisorIndex  = "index"
	AdvisorQuery  = "query"
	AdvisorVacuum = "vacuum"
	AdvisorPlan   = "plan"
)

// Basis says what kind of proof stands behind a recommendation, strongest last.
const (
	BasisWorkload = "workload_evidence"  // statistics only; the planner was not asked
	BasisPlanner  = "planner_validated"  // the planner picked it hypothetically; an estimate
	BasisMeasured = "measured_on_branch" // timed on an isolated copy
)

// Advice is one recommendation or a clearly labelled lead to investigate.
type Advice struct {
	ID       string `json:"id"`      // stable across re-evaluations: see StableID
	Rule     string `json:"rule"`    // e.g. "index.missing"
	Advisor  string `json:"advisor"` // index | query | vacuum | plan
	Title    string `json:"title"`
	Severity string `json:"severity"` // model severities
	Object   string `json:"object,omitempty"`
	QueryID  string `json:"query_id,omitempty"`

	Window     *Window `json:"window,omitempty"`
	Comparison *Window `json:"comparison,omitempty"`

	Basis       string     `json:"basis"`
	Confidence  float64    `json:"confidence"` // 0..1, capped by basis
	Evidence    []Evidence `json:"evidence"`
	Assumptions []string   `json:"assumptions,omitempty"`
	Limitations []string   `json:"limitations,omitempty"`

	Action   string   `json:"action"`
	Command  string   `json:"command,omitempty"` // a pgbot command that shows more; it runs no query
	SQL      string   `json:"sql,omitempty"`     // for review; PGBot never runs it
	Risks    []string `json:"risks,omitempty"`
	Rollback string   `json:"rollback,omitempty"`
	Verify   Verify   `json:"verify"`
}

// Window is a half-open UTC interval and how much of it was observed.
type Window struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Coverage *float64  `json:"coverage,omitempty"`
}

// Evidence is one observed value. Baseline is set for comparisons.
type Evidence struct {
	Name      string   `json:"name"`
	Value     *float64 `json:"value,omitempty"`
	Baseline  *float64 `json:"baseline,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Text      string   `json:"text,omitempty"` // non-numeric evidence, already scrubbed
	Exactness string   `json:"exactness"`      // model exactness labels, plus "estimated"
}

// Verify says whether an isolated branch can test this and what would count.
type Verify struct {
	Eligible bool   `json:"eligible"`
	Kind     string `json:"kind,omitempty"`   // create_index | drop_index | rewrite | set_reloption
	Reason   string `json:"reason,omitempty"` // why not, or what a branch cannot prove
}

// StableID identifies one issue on one target by rule and subject only, so
// changing numbers update the same recommendation instead of creating another.
func StableID(rule, object, queryID string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{rule, object, queryID}, "\x00")))
	return "adv_" + hex.EncodeToString(sum[:8])
}

// Lifecycle states persisted for an Advice across evaluations.
const (
	StateNew       = "new"
	StateChanged   = "changed"
	StateOpen      = "open"
	StateDismissed = "dismissed"
	StateReopened  = "reopened"
	StateResolved  = "resolved"
)
