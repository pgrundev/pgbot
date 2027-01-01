package incident

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

const (
	// recurWithin: a problem that returns this soon is the same incident again.
	recurWithin = 24 * time.Hour
	// lateAfter: a batch sent this long after its end describes the past. A source
	// clock may run ahead by as much before it is distrusted.
	lateAfter = 10 * time.Minute
	// usualAfter: an unusual rate that has lasted a day is the usual one now.
	usualAfter = 24 * time.Hour
	// quietAfter: observed time without a query before what is known of it ends.
	// Longer than the pause of an hourly job; a daily one comes back as a recurrence.
	quietAfter = 6 * time.Hour
	// A baseline not touched for baselineAge, or beyond the maxBaselines newest, is
	// dropped, so a caller that keeps the whole state does not keep a growing one.
	baselineAge  = 30 * 24 * time.Hour
	maxBaselines = 5000
)

// Actions of a transition.
const (
	Opened    = "opened"
	Recurred  = "recurred"
	Updated   = "updated" // still in breach
	Escalated = "escalated"
	Resolved  = "resolved"
)

// Reasons for a resolution.
const (
	Recovered    = "recovered"
	RuleDisabled = "rule_disabled"
	NotSeen      = "query_not_seen" // the query stopped running; its speed now is unknown
	BecameUsual  = "became_usual"   // the rate stayed for a day and is the baseline now
	Suppressed   = "suppressed"     // the finding is still there, and somebody chose to ignore it
	Covered      = "covered"        // a rule of its own follows the finding again
)

// Why a batch was not evaluated.
const (
	SkippedBackfill   = "backfill"
	SkippedLate       = "late"
	SkippedOutOfOrder = "out_of_order"
)

// Input is one step: a batch, or the news that none has come.
type Input struct {
	Now      time.Time        `json:"now"`
	Batch    *telemetry.Batch `json:"batch,omitempty"`
	Silence  *Silence         `json:"silence,omitempty"`
	Findings []Finding        `json:"findings,omitempty"` // of the batch's inspection, shown beside the evidence
	// FollowFindings says that Findings are all findings of the inspection in
	// Batch.Snapshot, with their objects. Only then do critical ones open incidents,
	// and only then does a missing one mean that it is gone.
	FollowFindings bool       `json:"follow_findings,omitempty"`
	Rules          []Override `json:"rules,omitempty"` // later ones win
	State          *State     `json:"state,omitempty"` // from the last answer; nil at the start
	// What changed in the last day, and the texts and captured plans of the statements in
	// the batch. With them an incident can name the change that explains it. All of it is
	// optional; the events of the inspection in Batch.Snapshot are read as well.
	Changes    []outcome.Change       `json:"changes,omitempty"`
	Statements []outcome.Statement    `json:"statements,omitempty"`
	Plans      []telemetry.PlanRecord `json:"plans,omitempty"`
}

// Silence is how long no live batch has come.
type Silence struct {
	Seconds     float64    `json:"seconds"`
	LastBatchAt *time.Time `json:"last_batch_at,omitempty"`
	Reason      string     `json:"reason,omitempty"` // clock_skew: batches come, with times that cannot be judged
}

type Finding struct {
	ID         string `json:"id"`
	Severity   string `json:"severity"`
	Suppressed bool   `json:"suppressed,omitempty"`
	// The rest is needed with FollowFindings only.
	Object      string   `json:"object,omitempty"`
	Objects     []string `json:"objects,omitempty"`
	Title       string   `json:"title,omitempty"`
	Evidence    []string `json:"evidence,omitempty"`
	Remediation string   `json:"remediation,omitempty"`
}

// Result is the answer to one step.
type Result struct {
	Evaluated   bool         `json:"evaluated"`
	Skipped     string       `json:"skipped,omitempty"`
	Transitions []Transition `json:"transitions"`
	Notices     []Notice     `json:"notices"` // one for each problem people should hear about
	State       *State       `json:"state"`
	Problems    []Problem    `json:"problems,omitempty"` // overrides that were left out
}

// State is what one step has to know of the ones before.
type State struct {
	LastEnd         *time.Time `json:"last_end,omitempty"` // source clock
	ObservedSeconds float64    `json:"observed_seconds"`
	Signals         []Signal   `json:"signals"`
	Incidents       []Incident `json:"incidents"` // active, or resolved less than a day ago
	Baselines       []Baseline `json:"baselines"`
}

// Signal is a streak of observed time in or out of breach.
type Signal struct {
	Kind          string  `json:"kind"`
	Key           string  `json:"key"`
	BreachSeconds float64 `json:"breach_seconds"`
	ClearSeconds  float64 `json:"clear_seconds"`
	QuietSeconds  float64 `json:"quiet_seconds"` // observed time without the query
}

// Incident is one problem of one group (a root blocker, a query, a file system, a
// finding with its object). Key is "" where a rule has a single group.
type Incident struct {
	Kind       string     `json:"kind"`
	Key        string     `json:"key"`
	Active     bool       `json:"active"`
	Severity   string     `json:"severity"`
	Episode    int        `json:"episode"`
	Title      string     `json:"title"`
	OpenedAt   time.Time  `json:"opened_at"` // of this episode
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	Observed   *float64   `json:"observed,omitempty"`
	Peak       *float64   `json:"peak,omitempty"`
	Expected   *float64   `json:"expected,omitempty"`
	Role       string     `json:"role,omitempty"`
	Links      []Link     `json:"links,omitempty"`     // of this episode, also to what ended before it
	NextStep   string     `json:"next_step,omitempty"` // where it is not that of the rule
	Reason     string     `json:"resolved_reason,omitempty"`
	// What people were told: the message this incident is part of, the severity in
	// it, which incident led it, and the next step.
	Message  string `json:"message,omitempty"`
	Told     string `json:"told,omitempty"`
	Lead     string `json:"lead,omitempty"`
	ToldStep string `json:"told_next_step,omitempty"`
}

// Baseline is what is usual, learned from calm intervals only. The key of a
// query's baseline begins with the query id and a slash; the keys without a slash
// are about the whole database: walKey, where Calls counts bytes, callsKey, and
// replicaKey and risingKey, where Calls is a number of replicas.
type Baseline struct {
	Key     string     `json:"key"`
	Calls   float64    `json:"calls"`
	TotalMS float64    `json:"total_ms"`
	Seconds float64    `json:"seconds"` // in which the calls were counted
	At      *time.Time `json:"at,omitempty"`
	// Blocks of a query, over the calls they were counted in. Zero IOCalls: not known.
	IOCalls float64 `json:"io_calls,omitempty"`
	Reads   float64 `json:"shared_blks_read,omitempty"`
	Temp    float64 `json:"temp_blks,omitempty"`
}

// Transition is something that happened to an incident in this step.
type Transition struct {
	Action   string    `json:"action"`
	Kind     string    `json:"kind"`
	Key      string    `json:"key"`
	Episode  int       `json:"episode"`
	Severity string    `json:"severity"`
	Title    string    `json:"title"`
	Unit     string    `json:"unit"`
	Observed float64   `json:"observed"`
	Peak     float64   `json:"peak"`
	Expected float64   `json:"expected"`
	At       time.Time `json:"at"`
	OpenedAt time.Time `json:"opened_at"`
	Coverage *float64  `json:"coverage,omitempty"`
	Reason   string    `json:"reason,omitempty"` // of a resolution
	// Evidence is left out of an update that is not the worst moment so far: what
	// was sent before still says more.
	Evidence     map[string]any `json:"evidence,omitempty"`
	NextStep     string         `json:"next_step"` // of the cause, while that is open
	ObservedText string         `json:"observed_text"`
	ExpectedText string         `json:"expected_text"`
	Quality      string         `json:"quality"`
	Role         string         `json:"role"`
	Links        []Link         `json:"links,omitempty"` // concluded, unlike the evidence
	Message      string         `json:"message"`         // the notice it belongs to
}

type id struct{ kind, key string }

func byID(a, b id) int {
	return cmp.Or(strings.Compare(a.kind, b.kind), strings.Compare(a.key, b.key))
}

// step is the evaluation of one input.
type step struct {
	at         time.Time
	wall       float64 // length of the batch
	seconds    float64 // of it, observed
	total      float64 // observed in this database's life
	coverage   *float64
	rules      map[string]Rule
	signals    map[id]*Signal
	incidents  map[id]*Incident
	baselines  map[string]*Baseline
	findings   []map[string]string
	given      []Finding   // with an inspection: all of its findings
	seen       *inspection // nil: the batch says nothing about findings
	facts      facts
	changes    []outcome.Change
	statements []outcome.Statement
	plans      []telemetry.PlanRecord
	breached   map[id]bool // in this batch
	relinked   map[id]bool // incidents whose links changed
	out        []Transition
}

// Evaluate judges one step.
func Evaluate(in Input) (*Result, error) {
	switch {
	case (in.Batch == nil) == (in.Silence == nil):
		return nil, errors.New("give either a batch or a silence")
	case in.Now.IsZero():
		return nil, errors.New("now is missing")
	}
	rules, problems := Effective(in.Rules)
	old := in.State
	if old == nil {
		old = &State{}
	}
	s := &step{at: in.Now.UTC(), total: old.ObservedSeconds, rules: map[string]Rule{}, signals: map[id]*Signal{},
		incidents: map[id]*Incident{}, baselines: map[string]*Baseline{}, breached: map[id]bool{}, relinked: map[id]bool{}, out: []Transition{}}
	for _, r := range rules {
		s.rules[r.Kind] = r
	}
	for _, x := range old.Signals {
		s.signals[id{x.Kind, x.Key}] = &x
	}
	for _, x := range old.Incidents {
		x.Links = slices.Clone(x.Links)  // the caller's state is not ours to change
		if x.Active && x.Message == "" { // from an engine that knew no messages: it was told
			x.Message, x.Told = messageID(&x), x.Severity
		}
		s.incidents[id{x.Kind, x.Key}] = &x
	}
	for _, x := range old.Baselines {
		s.baselines[x.Key] = &x
	}
	res := &Result{Evaluated: true, Problems: problems}
	end := old.LastEnd
	if in.Silence != nil {
		s.disabled()
		s.silence(*in.Silence)
	} else {
		b := in.Batch
		if !b.End.After(b.Start) || b.Start.IsZero() {
			return nil, errors.New("the batch must end after its start")
		}
		if res.Skipped = skip(b, old.LastEnd); res.Skipped != "" {
			// Nothing ages by a batch that is not evaluated.
			if old.LastEnd != nil {
				s.at = *old.LastEnd
			}
			res.Evaluated = false
			res.Transitions, res.Notices, res.State = s.out, []Notice{}, s.state(old.LastEnd)
			return res, nil
		}
		for _, f := range in.Findings {
			if !f.Suppressed && rank(f.Severity) > 0 && len(s.findings) < 20 {
				s.findings = append(s.findings, map[string]string{"id": f.ID, "severity": f.Severity})
			}
		}
		if s.seen = inspected(in); s.seen != nil {
			s.given = in.Findings
		}
		s.changed(in)
		s.disabled()
		s.batch(b, old.LastEnd)
		// A clock that runs ahead must not make every later batch look old.
		e := b.End.UTC()
		if limit := in.Now.Add(lateAfter).UTC(); e.After(limit) {
			e = limit
		}
		end = &e
	}
	res.Notices = s.finish()
	res.Transitions, res.State = s.out, s.state(end)
	return res, nil
}

func skip(b *telemetry.Batch, last *time.Time) string {
	switch {
	case b.Backfill:
		return SkippedBackfill
	case !b.SentAt.IsZero() && b.SentAt.Sub(b.End) > lateAfter:
		return SkippedLate
	case last != nil && !b.End.After(*last):
		return SkippedOutOfOrder
	}
	return ""
}

func (s *step) state(end *time.Time) *State {
	st := &State{LastEnd: end, ObservedSeconds: s.total, Signals: []Signal{}, Incidents: []Incident{}, Baselines: []Baseline{}}
	for _, x := range s.signals {
		if x.BreachSeconds > 0 || s.active(id{x.Kind, x.Key}) != nil {
			st.Signals = append(st.Signals, *x)
		}
	}
	for _, x := range s.incidents {
		if x.Active || s.recent(x) {
			x.Role = x.role()
			st.Incidents = append(st.Incidents, *x)
		}
	}
	for _, x := range s.baselines {
		if x.At == nil || s.at.Sub(*x.At) < baselineAge {
			st.Baselines = append(st.Baselines, *x)
		}
	}
	slices.SortFunc(st.Signals, func(a, b Signal) int { return byID(id{a.Kind, a.Key}, id{b.Kind, b.Key}) })
	slices.SortFunc(st.Incidents, func(a, b Incident) int { return byID(id{a.Kind, a.Key}, id{b.Kind, b.Key}) })
	if len(st.Baselines) > maxBaselines {
		slices.SortFunc(st.Baselines, func(a, b Baseline) int {
			x, y := time.Time{}, time.Time{}
			set(&x, a.At)
			set(&y, b.At)
			return cmp.Or(y.Compare(x), strings.Compare(a.Key, b.Key))
		})
		st.Baselines = st.Baselines[:maxBaselines]
	}
	slices.SortFunc(st.Baselines, func(a, b Baseline) int { return strings.Compare(a.Key, b.Key) })
	return st
}

func (s *step) active(k id) *Incident {
	if in := s.incidents[k]; in != nil && in.Active {
		return in
	}
	return nil
}

func (s *step) recent(in *Incident) bool {
	return in.ResolvedAt != nil && s.at.Sub(*in.ResolvedAt) <= recurWithin
}

// known lists the groups of a kind that have a streak or an active incident.
func (s *step) known(kind string) []id {
	var out []id
	for k := range s.signals {
		if k.kind == kind {
			out = append(out, k)
		}
	}
	for k, in := range s.incidents {
		if k.kind == kind && in.Active && s.signals[k] == nil {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, byID)
	return out
}

// disabled closes what belongs to a rule somebody turned off.
func (s *step) disabled() {
	for kind, rule := range s.rules {
		for _, k := range s.known(kind) {
			// Whoever turned off the rule for a problem does not want it as a finding.
			if rule.Enabled && (kind != CriticalFinding || !s.unwanted(findingOf(k.key))) {
				continue
			}
			delete(s.signals, k)
			if in := s.active(k); in != nil {
				s.resolve(k, value(in.Observed), RuleDisabled)
			}
		}
	}
	slices.SortStableFunc(s.out, func(a, b Transition) int { return byID(id{a.Kind, a.Key}, id{b.Kind, b.Key}) })
}

func value(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func (s *step) batch(b *telemetry.Batch, last *time.Time) {
	s.at, s.wall = b.End.UTC(), b.End.Sub(b.Start).Seconds()
	s.seconds = math.Max(0, math.Min(b.Coverage.CoveredSeconds, s.wall))
	s.total += s.seconds
	ratio := b.Coverage.Ratio()
	s.coverage = &ratio
	// Time nobody observed ends a streak: it is neither breach nor calm.
	if last != nil && b.Start.Sub(*last) > max(time.Minute, 2*b.End.Sub(b.Start)) {
		for _, x := range s.signals {
			x.BreachSeconds, x.ClearSeconds, x.QuietSeconds = 0, 0, 0
		}
	}
	s.facts.read(b)
	readings := s.readings(b)
	for _, r := range readings {
		s.judge(r)
	}
	if s.seen != nil {
		s.criticals(b, readings)
	}
	s.unseen(b)
	s.link()
}

// judge moves one streak, and with it opens, updates or resolves an incident.
func (s *step) judge(r reading) {
	rule, in, x := s.rules[r.kind], s.active(r.id), s.signals[r.id]
	if !rule.Enabled {
		return
	}
	breach, calm := r.low >= rule.Threshold && !r.minor, r.high <= rule.Recover || r.minor
	if x == nil {
		if !breach && in == nil {
			return
		}
		x = &Signal{Kind: r.kind, Key: r.key}
		s.signals[r.id] = x
	}
	s.breached[r.id] = breach
	seconds := s.seconds
	if r.kind == SourceDown {
		seconds = s.wall // nothing is observed while the source is down
	}
	switch {
	case breach:
		x.BreachSeconds, x.ClearSeconds = x.BreachSeconds+seconds, 0
	case calm:
		x.BreachSeconds, x.ClearSeconds = 0, x.ClearSeconds+seconds
	default:
		x.BreachSeconds, x.ClearSeconds = 0, 0
	}
	switch {
	case in != nil && r.sample != nil && !calm && s.at.Sub(in.OpenedAt) >= usualAfter:
		s.baselines[r.sample.Key] = r.sample
		s.resolve(r.id, r.high, BecameUsual)
	case in != nil && breach:
		s.update(r, in)
	case in != nil && calm && (r.certain || x.ClearSeconds >= float64(rule.RecoverForSeconds)):
		s.resolve(r.id, r.high, Recovered)
	case in == nil && breach && (r.certain || x.BreachSeconds >= float64(rule.ForSeconds) && s.total >= float64(rule.ColdStart)):
		s.open(r)
	}
}

func (s *step) open(r reading) {
	rule, prev := s.rules[r.kind], s.incidents[r.id]
	in := &Incident{Kind: r.kind, Key: r.key, Active: true, Severity: rule.severity(r.high), Episode: 1, Title: cmp.Or(r.title, rule.Title),
		OpenedAt: s.at, Observed: at(r.high), Peak: at(r.high), Expected: at(rule.Threshold), NextStep: r.next}
	action := Opened
	if prev != nil && s.recent(prev) {
		action, in.Episode = Recurred, prev.Episode+1
	}
	s.incidents[r.id] = in
	s.emit(action, in, "", r.evidence)
}

func (s *step) update(r reading, in *Incident) {
	action, sev := Updated, s.rules[r.kind].severity(r.high)
	if rank(sev) > rank(in.Severity) { // it never falls within an episode
		action, in.Severity = Escalated, sev
	}
	worst := in.Peak == nil || r.high >= *in.Peak
	if worst {
		in.Peak = at(r.high)
	}
	in.Observed, in.Title, in.NextStep = at(r.high), cmp.Or(r.title, in.Title), r.next
	if !worst {
		r.evidence = nil
	}
	s.emit(action, in, "", r.evidence)
}

func (s *step) resolve(k id, v float64, reason string) {
	in, now := s.incidents[k], s.at
	in.Active, in.ResolvedAt, in.Observed, in.Reason = false, &now, at(v), reason
	delete(s.signals, k)
	s.emit(Resolved, in, reason, nil)
}

func (s *step) emit(action string, in *Incident, reason string, evidence map[string]any) {
	rule := s.rules[in.Kind]
	if evidence != nil && len(s.findings) > 0 {
		evidence["findings"] = s.findings
	}
	t := Transition{Action: action, Kind: in.Kind, Key: in.Key, Episode: in.Episode, Severity: in.Severity, Title: in.Title, Unit: rule.Unit,
		Observed: value(in.Observed), Peak: value(in.Peak), Expected: value(in.Expected), At: s.at, OpenedAt: in.OpenedAt, Coverage: s.coverage,
		Reason: reason, Evidence: evidence, NextStep: s.nextStep(in), Quality: quality(s.coverage)}
	t.ObservedText, t.ExpectedText = s.texts(in, reason)
	s.out = append(s.out, t)
}

func (s *step) nextStep(in *Incident) string {
	if l := in.changeOf(); l != nil && in.Active {
		return indexStep(l.Key)
	}
	return cmp.Or(in.NextStep, s.rules[in.Kind].NextStep)
}

// texts writes what was observed of an incident and what was expected.
func (s *step) texts(in *Incident, reason string) (observed, expected string) {
	unit := s.rules[in.Kind].Unit
	observed, expected = text(value(in.Observed), unit), "below "+text(value(in.Expected), unit)
	switch {
	case reason == NotSeen:
		observed, expected = fmt.Sprintf("the query did not run for %.0f observed hours; its speed now is not known", quietAfter.Hours()), ""
	case reason == BecameUsual:
		observed, expected = observed+" for a day, which is taken as usual from now on", ""
	case in.Kind == Deadlocks || in.Kind == ArchiveFailures:
		expected = "none"
	case in.Kind == ReplicaGone:
		expected = "as many as usual"
	case in.Kind == CriticalFinding:
		expected = "not found"
		switch reason {
		case Recovered:
			observed = "not found any more"
		case Suppressed:
			observed = "still found, and ignored from now on"
		case Covered:
			observed = "followed by its own rule from now on"
		}
	case in.Kind == SourceDown:
		observed, expected = "connection failed", "connection accepted"
		if reason == Recovered {
			observed = "connection accepted"
		}
	}
	return observed, expected
}

// Describe writes the last value of an incident and what was expected, for a caller that
// kept only the state. Both are empty when the kind or the value is not known.
func Describe(in Incident) (observed, expected string) {
	r, ok := RuleOf(in.Kind)
	if !ok || in.Observed == nil || in.Expected == nil {
		return "", ""
	}
	return (&step{rules: map[string]Rule{in.Kind: r}}).texts(&in, in.Reason)
}

func quality(coverage *float64) string {
	switch {
	case coverage == nil:
		return "from the collector's heartbeat"
	case *coverage >= 0.8:
		return fmt.Sprintf("good: %.0f%% of the interval observed", *coverage*100)
	}
	return fmt.Sprintf("partial: %.0f%% of the interval observed", *coverage*100)
}

// silence judges that no batch came. Only a live batch ends such an incident.
func (s *step) silence(x Silence) {
	rule := s.rules[SignalLoss]
	if !rule.Enabled || s.total < float64(rule.ColdStart) || x.Seconds < rule.Threshold {
		return
	}
	r := reading{id: id{SignalLoss, ""}, high: x.Seconds, evidence: map[string]any{"silent_seconds": x.Seconds}}
	if x.LastBatchAt != nil {
		r.evidence["last_batch_at"] = x.LastBatchAt.UTC()
	}
	if x.Reason == "clock_skew" { // it is alive, and nothing it sends can be judged
		r.title, r.evidence["reason"] = "Alerts are off: the collector's clock is wrong", x.Reason
	}
	if in := s.active(r.id); in != nil {
		s.update(r, in)
		return
	}
	s.open(r)
}
