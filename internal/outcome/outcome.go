// Package outcome judges whether an applied fix helped in production. It compares
// the statements the fix was for over equal periods before and after the change, and
// says confirmed, no_change, worse or inconclusive, with the numbers, the reasons and
// everything else that changed in the same time.
//
// It does no I/O and reads no clock. A store asks twice: first with the fix and the
// check, for the periods to read; then again with their rows.
package outcome

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// Version is the version of the documents of this package.
const Version = "1.0.0"

// Verdicts.
const (
	Confirmed    = "confirmed"
	NoChange     = "no_change"
	Worse        = "worse"
	Inconclusive = "inconclusive"
)

// Kinds of a fix. Those of a recommendation keep the name they have there.
const (
	CreateIndex  = "create_index"
	DropIndex    = "drop_index"
	Rewrite      = "rewrite"
	SetReloption = "set_reloption"
	SetConfig    = "set_config"
	Other        = "other"
)

// Kinds lists them.
var Kinds = []string{CreateIndex, DropIndex, Rewrite, SetReloption, SetConfig, Other}

// States of a fix. An incident says what happened, a fix says what was done; neither
// changes the other.
const (
	StateProposed     = "proposed"
	StateVerified     = "verified" // tested on a branch; optional
	StateApplied      = "applied"
	StateConfirmed    = "confirmed"
	StateNotConfirmed = "not_confirmed" // the verdict says no_change or worse
	StateReopened     = "reopened"      // it had helped, and the problem came back
)

var states = []string{StateProposed, StateVerified, StateApplied, StateConfirmed, StateNotConfirmed, StateReopened}

// Where the time of the change came from.
const (
	SourceEvent = "schema_event"
	SourceUser  = "user"
	SourceCI    = "ci"
)

// Who may be given the credit for a difference.
const (
	CreditOnly    = "only_known_change"
	CreditShared  = "shared"  // another change could explain it as well
	CreditUnknown = "unknown" // nobody watched what else changed
)

// Check is one time at which a fix is judged.
type Check struct {
	Name         string `json:"name"`
	AfterSeconds int64  `json:"after_seconds"` // since the change
	// BackSeconds: the period before the change is the same one, this much earlier.
	BackSeconds int64 `json:"back_seconds"`
	StepSeconds int64 `json:"step_seconds"` // of the intervals that are compared in pairs
	// RecentSteps at the end of the period are judged on their own too, or an effect
	// that is gone again would hide in the average. 0: the period is too short.
	RecentSteps int `json:"recent_steps,omitempty"`
}

// Policy is every threshold in use.
type Policy struct {
	Checks               []Check `json:"checks"`
	SettleSeconds        int64   `json:"settle_seconds"`
	MinEffect            float64 `json:"min_effect"`
	MinAbsoluteMS        float64 `json:"min_absolute_ms"`
	MinIntervals         int     `json:"min_intervals"`
	MinCalls             int64   `json:"min_calls"`
	MinIntervalCalls     int64   `json:"min_interval_calls"`
	MinCoverage          float64 `json:"min_coverage"`
	TrafficRatio         float64 `json:"traffic_ratio"`
	MinShare             float64 `json:"min_share"`
	MinIndexObserved     float64 `json:"min_index_observed"`
	MaxUnwatchedSeconds  int64   `json:"max_unwatched_seconds"`
	MaxStatements        int     `json:"max_statements"`
	MaxWritingStatements int     `json:"max_writing_statements"`
}

const (
	day = 24 * 3600

	// settleSeconds on both sides of the change are left out: the change itself takes
	// locks and reads the table, and afterwards caches are cold and plans are made anew.
	settleSeconds = 300
	// minEffect: a tested change is judged by 10% on two copies that differ in nothing
	// else. Two days in production differ by that much with nothing changed.
	minEffect = 0.20
	// minAbsoluteMS is the one of a tested change: below it the clock and the
	// scheduler decide.
	minAbsoluteMS = 0.05
	// minIntervals is the fewest pairs an interval of confidence can rest on, as for
	// a tested change.
	minIntervals = 5
	// minCalls on each side, as for a tested change. Fewer are an anecdote.
	minCalls = 100
	// minIntervalCalls: with fewer, one slow call is the mean of its interval.
	minIntervalCalls = 5
	// minCoverage of a period, and of an interval to be paired: with less, the part
	// nobody saw could say the opposite. The comparison of queries uses the same.
	minCoverage = 0.5
	// trafficRatio is the change of the call rate or the rows per call from which the
	// work is not the same any more. The comparison of queries uses the same.
	trafficRatio = 1.5
	// minShare of the statements' time before the change must agree, so that a rare
	// statement does not speak for the one that costs.
	minShare = 0.5
	// minIndexObserved is the part of the period after which an index without a scan
	// counts as unused. In the first hour the newest reading can be half an hour old,
	// because an inspection runs every 30 minutes.
	minIndexObserved = 0.25
	// maxUnwatchedSeconds: changes are seen by inspections, so the last minutes are
	// always open. More than two inspections missing is time nobody watched.
	maxUnwatchedSeconds = 3600
	// maxStatements and maxWriting bound a request.
	maxStatements = 50
	maxWriting    = 20
)

// Defaults is the policy in use.
var Defaults = Policy{
	Checks: []Check{
		// The hour of the day before is the nearest one with the same traffic. Five
		// minutes give eleven pairs.
		{Name: "1h", AfterSeconds: 3600, BackSeconds: day, StepSeconds: 300},
		// Six hours at the end are enough pairs, and less than a quarter of the day.
		{Name: "24h", AfterSeconds: day, BackSeconds: day, StepSeconds: 3600, RecentSteps: 6},
		// A week before is the only period with the same weekdays.
		{Name: "7d", AfterSeconds: 7 * day, BackSeconds: 7 * day, StepSeconds: 3600, RecentSteps: 24},
	},
	SettleSeconds: settleSeconds, MinEffect: minEffect, MinAbsoluteMS: minAbsoluteMS, MinIntervals: minIntervals, MinCalls: minCalls,
	MinIntervalCalls: minIntervalCalls, MinCoverage: minCoverage, TrafficRatio: trafficRatio, MinShare: minShare, MinIndexObserved: minIndexObserved,
	MaxUnwatchedSeconds: maxUnwatchedSeconds, MaxStatements: maxStatements, MaxWritingStatements: maxWriting,
}

// Fix is what was done about a problem.
type Fix struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Object is what was changed, as schema events name it: schema.table.index for an
	// index (schema.index is understood too), schema.table, or the name of a setting.
	Object string `json:"object,omitempty"`
	Table  string `json:"table,omitempty"` // schema.table that the change belongs to
	// QueryIDs are the statements it was meant to help.
	QueryIDs []string `json:"query_ids"`
	// ReplacedBy: a rewritten statement has a new id. Old id to new id.
	ReplacedBy map[string]string `json:"replaced_by,omitempty"`
	State      string            `json:"state,omitempty"`
	// AppliedAt is when the change was in effect. BeganAt is the earliest moment it
	// can have begun: the start of a long build, or the inspection before the one
	// that saw it.
	AppliedAt        *time.Time   `json:"applied_at,omitempty"`
	BeganAt          *time.Time   `json:"began_at,omitempty"`
	AppliedSource    string       `json:"applied_source,omitempty"` // schema_event | user | ci
	ProposedAt       *time.Time   `json:"proposed_at,omitempty"`
	Incident         *IncidentRef `json:"incident,omitempty"`
	RecommendationID string       `json:"recommendation_id,omitempty"`
}

// IncidentRef names the incident a fix is for.
type IncidentRef struct {
	Kind    string `json:"kind"`
	Key     string `json:"key,omitempty"`
	Episode int    `json:"episode"`
}

// began is the earliest moment of the change.
func (f *Fix) began() time.Time {
	if f.BeganAt != nil {
		return f.BeganAt.UTC()
	}
	return f.AppliedAt.UTC()
}

// newID is the statement's id after the change.
func (f *Fix) newID(id string) string {
	if n := f.ReplacedBy[id]; n != "" {
		return n
	}
	return id
}

// Request asks for one check of one fix.
type Request struct {
	Now   time.Time `json:"now"`
	Fix   Fix       `json:"fix"`
	Check string    `json:"check,omitempty"` // a name of the checks; not needed before the fix is applied
	// Kept is what the store holds of the database.
	Kept timeline.Kept `json:"kept"`
	// Statements with their text show which ones write to the table of the fix.
	Statements []Statement `json:"statements,omitempty"`
	// Changes null: nobody watched them.
	Changes *Changes `json:"changes,omitempty"`
	// OtherFixes of the same database, in any state.
	OtherFixes []Fix `json:"other_fixes,omitempty"`
	// Index is what inspections read of the fix's own index.
	Index []IndexReading `json:"index,omitempty"`

	Before    *Rows `json:"before,omitempty"`
	JustAhead *Rows `json:"just_ahead,omitempty"`
	After     *Rows `json:"after,omitempty"`
}

// Statement is one statement's text, without literals.
type Statement struct {
	QueryID string `json:"query_id"`
	Text    string `json:"text"`
}

// Changes are the events of the database that a store kept.
type Changes struct {
	// Watched is the time between the first and the last inspection that could have
	// seen a change. Null: none did.
	Watched *timeline.Range `json:"watched"`
	Events  []Change        `json:"events"`
}

// Change is one event, by the kinds of an inspection's events. It happened after
// After and not later than Before; the two are equal when the moment is known.
type Change struct {
	Kind   string    `json:"kind"`
	Object string    `json:"object,omitempty"`
	After  time.Time `json:"occurred_after"`
	Before time.Time `json:"occurred_before"`
}

// IndexReading is what one inspection said about the index. Scans count from the
// creation of the index or the last reset of the statistics.
type IndexReading struct {
	At    time.Time `json:"at"`
	Scans *int64    `json:"scans"`
	Bytes *int64    `json:"bytes"`
}

// Rows is what a store has of one period.
type Rows struct {
	Intervals []Interval `json:"intervals"` // one per step; one that is missing was not observed
}

// Interval is one step of a period.
type Interval struct {
	At time.Time `json:"at"` // its start: the period's, plus whole steps
	// StatementSeconds is the time for which the movement of pg_stat_statements was
	// measured. Null is unknown and counts as not observed. A reset, a restart and a
	// stopped collector all make it shorter.
	StatementSeconds *float64 `json:"statement_seconds"`
	Dropped          int64    `json:"dropped,omitempty"` // records the collector left out at its limits
	Reason           string   `json:"reason,omitempty"`  // why nothing was observed, as in a history's coverage
	// Counters of the wanted statements, summed. One without calls can be left out.
	Counters []timeline.CounterRow `json:"counters"`
}

// Reason is one sentence of the verdict. The code is stable.
type Reason struct {
	Code    string `json:"code"`
	QueryID string `json:"query_id,omitempty"`
	Text    string `json:"text"`
}

// Report is the answer. Observed holds what was measured; verdict, credit and
// statements are what the engine concludes from it.
type Report struct {
	FixID string `json:"fix_id"`
	Check string `json:"check,omitempty"`
	// Applied is set when an event shows that a proposed fix was carried out.
	Applied *Applied `json:"applied,omitempty"`
	// DueAt is the first moment at which the check can be made.
	DueAt *time.Time `json:"due_at,omitempty"`
	Due   bool       `json:"due"`
	// Periods and Read say which rows to send.
	Periods *Periods `json:"periods,omitempty"`
	Read    *Read    `json:"read,omitempty"`

	Verdict    string      `json:"verdict,omitempty"` // confirmed | no_change | worse | inconclusive
	Credit     string      `json:"credit,omitempty"`  // with confirmed and worse
	State      string      `json:"state"`             // of the fix after this answer
	Reasons    []Reason    `json:"reasons,omitempty"`
	Statements []Judgement `json:"statements,omitempty"`
	Observed   *Observed   `json:"observed,omitempty"`
}

// Applied is when and where a proposed fix was seen.
type Applied struct {
	At      time.Time `json:"at"`
	BeganAt time.Time `json:"began_at"`
	Source  string    `json:"source"`
	Object  string    `json:"object"`
	Table   string    `json:"table,omitempty"`
}

// Periods are what is compared. Each is read in steps from its start; the last
// step can be shorter.
type Periods struct {
	Before timeline.Range `json:"before"`
	After  timeline.Range `json:"after"`
	// JustAhead is the equal time directly ahead of the change. It is used when
	// Before was not observed, and has other traffic.
	JustAhead   *timeline.Range `json:"just_ahead,omitempty"`
	StepSeconds int64           `json:"step_seconds"`
	Resolution  int64           `json:"resolution_seconds"` // of the stored buckets it needs
	// Changes is the range in which any other change matters.
	Changes timeline.Range `json:"changes"`
}

// Read are the statements to read, with the ids they had and have.
type Read struct {
	QueryIDs      []string `json:"query_ids"`
	WriteQueryIDs []string `json:"write_query_ids"` // they write to the table of the fix
}

// Judgement is the conclusion for one statement. The change is that of the time per
// call in the typical interval, with a 95% range; below zero is faster.
type Judgement struct {
	QueryID   string    `json:"query_id"`
	Outcome   string    `json:"outcome"` // a verdict
	ChangePct *float64  `json:"change_pct,omitempty"`
	CI95Pct   []float64 `json:"ci95_pct,omitempty"`
}

// Observed is what was measured. A number that is not known is absent.
type Observed struct {
	// Compared names the earlier period in use: before, or just_ahead.
	Compared   string         `json:"compared,omitempty"`
	SameTime   bool           `json:"same_time_of_day"`
	Before     *Coverage      `json:"before,omitempty"`
	After      *Coverage      `json:"after,omitempty"`
	Statements []Measured     `json:"statements"`
	Index      *Index         `json:"index,omitempty"`
	Writes     []Measured     `json:"writes,omitempty"`
	Changes    []ListedChange `json:"changes"` // without the fix itself
	// Watched is the time in which changes would have been seen.
	Watched *timeline.Range `json:"changes_watched,omitempty"`
	// Unknown names what could not be measured.
	Unknown []string `json:"unknown,omitempty"`
}

// Coverage is how much of a period the statement counters were read.
type Coverage struct {
	timeline.Range
	timeline.Coverage
	Gaps []timeline.Gap `json:"gaps"`
}

// Measured is one statement in both periods, over the intervals observed in both.
type Measured struct {
	QueryID    string `json:"query_id"`
	NewQueryID string `json:"new_query_id,omitempty"`
	Before     Side   `json:"before"`
	After      Side   `json:"after"`
	Intervals  int    `json:"intervals"` // pairs with enough calls on both sides
	// Restarted intervals are left out: the entry was reset or evicted in them.
	Restarted int `json:"restarted_intervals,omitempty"`
}

// Side is one period's total for a statement.
type Side struct {
	Calls       int64    `json:"calls"`
	CallsPerSec *float64 `json:"calls_per_sec,omitempty"`
	TotalMS     float64  `json:"total_ms"`
	MeanMS      *float64 `json:"mean_ms,omitempty"`
	RowsPerCall *float64 `json:"rows_per_call,omitempty"`
	BlksPerCall *float64 `json:"shared_blks_per_call,omitempty"`
	TempPerCall *float64 `json:"temp_blks_per_call,omitempty"`
	WALPerCall  *float64 `json:"wal_bytes_per_call,omitempty"`
}

// Index is a new index's use and size.
type Index struct {
	Object string `json:"object"`
	// Scans since it was created, by any statement: PostgreSQL does not say by which.
	Scans  *int64     `json:"scans,omitempty"`
	Bytes  *int64     `json:"bytes,omitempty"`
	ReadAt *time.Time `json:"read_at,omitempty"`
}

// ListedChange is another change that lies in or between the periods.
type ListedChange struct {
	Change
	FixID string `json:"fix_id,omitempty"` // when it is a fix of its own
	Where string `json:"where"`            // before | between | after
	// CouldExplain: it can move the time of statements that it does not name.
	CouldExplain bool `json:"could_explain"`
}

// ErrFix is a mistake in the record of a fix.
var ErrFix = errors.New("the fix")

// Validate checks a fix. A store calls it before it keeps one.
func (f *Fix) Validate() error {
	bad := func(format string, a ...any) error { return fmt.Errorf("%w: %s", ErrFix, fmt.Sprintf(format, a...)) }
	switch {
	case f.ID == "":
		return bad("id is required")
	case !slices.Contains(Kinds, f.Kind):
		return bad("unknown kind %.40q (valid: %s)", f.Kind, strings.Join(Kinds, ", "))
	case len(f.QueryIDs) == 0:
		return bad("query_ids must name the statements it is for")
	case len(f.QueryIDs) > maxStatements:
		return bad("more than %d statements", maxStatements)
	case f.State != "" && !slices.Contains(states, f.State):
		return bad("unknown state %.40q", f.State)
	case f.AppliedAt != nil && f.AppliedAt.IsZero(), f.BeganAt != nil && f.AppliedAt == nil:
		return bad("began_at needs applied_at")
	case f.BeganAt != nil && f.BeganAt.After(*f.AppliedAt):
		return bad("it began after it was applied")
	case f.AppliedAt != nil && !slices.Contains([]string{SourceEvent, SourceUser, SourceCI}, f.AppliedSource):
		return bad("applied_source must be schema_event, user or ci")
	}
	for i, id := range f.QueryIDs {
		if id == "" || id == timeline.FoldedID || slices.Contains(f.QueryIDs[:i], id) {
			return bad("%.40q is no query id, or is listed twice", id)
		}
	}
	for old, id := range f.ReplacedBy {
		if id == "" || id == timeline.FoldedID || !slices.Contains(f.QueryIDs, old) {
			return bad("replaced_by must lead from one of query_ids to a query id")
		}
	}
	return nil
}

// Next is the state of a fix after a verdict. A fix that had helped and does not any
// more is reopened, once: after that somebody has to look. Inconclusive changes nothing.
func Next(state, verdict string) string {
	helped := verdict == Confirmed
	failed := verdict == NoChange || verdict == Worse
	switch {
	case state == StateConfirmed && failed:
		return StateReopened
	case (state == StateApplied || state == StateNotConfirmed) && helped:
		return StateConfirmed
	case state == StateApplied && failed:
		return StateNotConfirmed
	}
	return state
}

func (q *Request) validate() error {
	if q.Now.IsZero() {
		return errors.New("now is required")
	}
	if err := q.Fix.Validate(); err != nil {
		return err
	}
	if (q.Before == nil) != (q.After == nil) {
		return errors.New("the rows of both periods are needed")
	}
	if len(q.Statements) > telemetry.MaxItems || len(q.OtherFixes) > telemetry.MaxItems || len(q.Index) > telemetry.MaxItems || q.Changes != nil && len(q.Changes.Events) > telemetry.MaxItems {
		return fmt.Errorf("more than %d entries in a list", telemetry.MaxItems)
	}
	for _, x := range q.Index {
		if x.At.IsZero() || x.Scans != nil && *x.Scans < 0 || x.Bytes != nil && *x.Bytes < 0 {
			return errors.New("a reading of the index has no time or a negative number")
		}
	}
	if q.Changes != nil {
		for _, c := range q.Changes.Events {
			if c.Kind == "" || c.Before.IsZero() || c.After.IsZero() || c.Before.Before(c.After) {
				return errors.New("a change needs a kind, occurred_after and occurred_before")
			}
		}
	}
	return nil
}

func ptr[T any](v T) *T { return &v }
