package analysis

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// TopVersion versions the `pgbot queries --analyze --json` document.
const TopVersion = "1.0.0"

// TopCount is how many queries are analyzed.
const TopCount = 5

// Thresholds of the comments.
const (
	slowCallMS    = 100.0
	fastCallMS    = 10.0
	dominantShare = 0.5 // of a query's samples in one wait class
	minBlockLooks = 2   // one look, or recorded poll, can catch a lock that is gone the next moment
)

// Where the waits of a query were read.
const (
	WaitsHistory = "monitor_history"
	WaitsLive    = "live_sample"
)

// What stands behind a plan step.
const (
	PlanCaptured  = "captured"  // of a real run, by auto_explain or an import
	PlanEstimated = "estimated" // the planner was asked now; nothing was executed
)

// Results of the fix step.
const (
	FixFound   = "found"
	FixBlocked = "blocked"
	FixNothing = "nothing_found"
)

// TopEvidence is what TopQueries judges. Everything but Snapshot may be missing.
type TopEvidence struct {
	Snapshot *model.Context
	// Report and Advisors are what the advisors said and what they knew.
	Report   *Report
	Advisors Evidence
	// History are the waits `pgbot monitor run` recorded, and Live a short look now.
	History *WaitHistory
	Live    *model.QuerySample
	Plans   map[int64]TopPlan
	Sizes   []plan.TableSize
}

// WaitHistory is a period of recorded waits and blocking.
type WaitHistory struct {
	From, To time.Time
	Load     []telemetry.LoadSample
	Blocking []timeline.BlockChain
}

// Has says whether the history saw the query at all.
func (h *WaitHistory) Has(queryID int64) bool {
	id := strconv.FormatInt(queryID, 10)
	return h != nil && slices.ContainsFunc(h.Load, func(l telemetry.LoadSample) bool { return l.QueryID == id && l.Samples > 0 })
}

// TopPlan is the plan of one query, or why there is none.
type TopPlan struct {
	Doc         *plan.Document
	Generic     bool // planned without the values of its parameters
	Unavailable string
}

// TopReport explains the queries that take the most time.
type TopReport struct {
	SchemaVersion string     `json:"query_analysis_schema_version"`
	CollectedAt   time.Time  `json:"collected_at"`
	Target        Target     `json:"target"`
	Available     bool       `json:"available"`
	Reason        string     `json:"reason,omitempty"` // why not
	Headline      string     `json:"headline"`
	CoveredShare  *float64   `json:"covered_share,omitempty"` // of all execution time, 0..1
	CoveredMS     float64    `json:"covered_ms"`
	TotalMS       float64    `json:"total_exec_ms"`
	StatsSince    *time.Time `json:"stats_since,omitempty"`
	Queries       []TopQuery `json:"queries"`
	Notes         []string   `json:"notes,omitempty"`
}

// TopQuery is one query in four steps.
type TopQuery struct {
	Rank    int      `json:"rank"`
	QueryID string   `json:"query_id"`
	Query   string   `json:"query"` // normalized and scrubbed
	Load    LoadStep `json:"load"`
	Waits   WaitStep `json:"waits"`
	Plan    PlanStep `json:"plan"`
	Fix     FixStep  `json:"fix"`
}

// LoadStep is what the query costs, from pg_stat_statements.
type LoadStep struct {
	Share   *float64 `json:"share,omitempty"` // of all execution time, 0..1
	Calls   int64    `json:"calls"`
	MeanMS  float64  `json:"mean_ms"`
	TotalMS float64  `json:"total_ms"`
	Comment string   `json:"comment"`
}

// WaitStep is what the query's own sessions waited for. Shares are of Samples.
type WaitStep struct {
	Source  string      `json:"source,omitempty"` // monitor_history | live_sample; absent: nothing could be sampled
	From    *time.Time  `json:"from,omitempty"`
	To      *time.Time  `json:"to,omitempty"`
	Samples int         `json:"samples"`
	Enough  bool        `json:"enough"` // samples for a conclusion
	Classes []WaitClass `json:"classes"`
	Comment string      `json:"comment"`
}

// WaitClass is one wait class of a query.
type WaitClass struct {
	Class    string  `json:"class" jsonschema:"description=wait class; CPU means no reported wait\\, not measured CPU"`
	TopEvent string  `json:"top_event,omitempty"`
	Samples  int     `json:"samples"`
	Share    float64 `json:"share"` // 0..1
}

// PlanStep is the step of the plan that takes the most.
type PlanStep struct {
	Source      string     `json:"source,omitempty"`      // captured | estimated
	Unavailable string     `json:"unavailable,omitempty"` // why there is no plan
	ObservedAt  *time.Time `json:"observed_at,omitempty"` // of a captured plan
	Generic     bool       `json:"generic_plan,omitempty"`
	Step        string     `json:"step,omitempty"`
	Measured    bool       `json:"measured"`         // share and own_ms are of the run time, not of the planner's cost
	Share       *float64   `json:"share,omitempty"`  // of the whole plan, 0..1
	OwnMS       *float64   `json:"own_ms,omitempty"` // without the steps below it
	Table       string     `json:"table,omitempty"`  // absent when the step reads no table
	Filter      string     `json:"filter,omitempty"` // without constants
	TableRows   *float64   `json:"table_rows,omitempty"`
	TableBytes  *int64     `json:"table_bytes,omitempty"`
	RowsRead    *float64   `json:"rows_read,omitempty"` // absent when the plan does not tell
	RowsOut     *float64   `json:"rows_returned,omitempty"`
	StopsEarly  bool       `json:"may_stop_early,omitempty"` // a LIMIT above can end it: rows_read is the worst case
	Comment     string     `json:"comment"`
}

// FixStep is what to do about the query.
type FixStep struct {
	Result  string          `json:"result"` // found | blocked | nothing_found
	Blocker *RootBlocker    `json:"root_blocker,omitempty"`
	Advice  []advice.Advice `json:"advice"`
	// NotChecked is what "nothing found" does not cover.
	NotChecked []string `json:"not_checked,omitempty"`
	Comment    string   `json:"comment"`
}

// RootBlocker is the session at the head of the queue the query waits in.
type RootBlocker struct {
	PID         int       `json:"pid"` // 0: a prepared transaction
	State       string    `json:"state,omitempty"`
	XactSeconds float64   `json:"xact_seconds,omitempty"`
	Query       string    `json:"last_query,omitempty"` // scrubbed; not proof of which statement took the lock
	User        string    `json:"user,omitempty"`
	App         string    `json:"app,omitempty"`
	OtherDB     bool      `json:"other_database,omitempty"`
	Cycle       bool      `json:"cycle,omitempty"` // the sessions wait for each other
	Source      string    `json:"source"`          // monitor_history | live_sample
	SeenAt      time.Time `json:"seen_at"`
}

// SelectTop returns the statements TopQueries explains, most time first.
func SelectTop(c *model.Context) []model.QueryStat {
	if c.Queries == nil || !c.Queries.Enabled || c.Queries.Exactness == model.ExactnessUnavailable {
		return nil
	}
	top := mergeByID(c.Queries.Top) // one row per user and level otherwise
	slices.SortStableFunc(top, func(a, b model.QueryStat) int { return cmp.Compare(b.TotalMS, a.TotalMS) })
	return top[:min(len(top), TopCount)]
}

// TopQueries explains the queries that take the most time: what each costs, what
// it waits for, the largest step of its plan and what to do. Every comment follows
// from a rule.
func TopQueries(ev TopEvidence) *TopReport {
	c := ev.Snapshot
	r := &TopReport{SchemaVersion: TopVersion, CollectedAt: c.CollectedAt, Queries: []TopQuery{}, Target: Target{
		Database: c.Server.Database, Fingerprint: c.Fingerprint, VersionNum: c.Server.VersionNum}}
	switch q := c.Queries; {
	case q == nil || !q.Enabled:
		r.Reason = "pg_stat_statements not enabled"
		if q != nil && q.Reason != "" {
			r.Reason = q.Reason
		}
	case q.Exactness == model.ExactnessUnavailable:
		r.Reason = "pg_stat_statements could not be read" // the error can name the server
	}
	if r.Reason != "" {
		r.Headline = "No query can be analyzed: pgbot reads the load of queries from pg_stat_statements."
		return r
	}
	r.Available, r.TotalMS, r.StatsSince = true, c.Queries.TotalExecMS, c.Queries.PgssResetAt
	if n := c.Queries.PgssHidden; n > 0 {
		r.Notes = append(r.Notes, fmt.Sprintf("%d statements are hidden from this role, so shares are of the visible ones only; grant pg_read_all_stats to see all", n))
	}
	if c.Queries.PgssDealloc > 0 {
		r.Notes = append(r.Notes, "pg_stat_statements dropped statements for lack of space (pg_stat_statements.max), so totals are incomplete")
	}
	for i, q := range SelectTop(c) {
		t := TopQuery{Rank: i + 1, QueryID: strconv.FormatInt(q.QueryID, 10), Query: q.Query, Load: loadStep(q, r.TotalMS)}
		t.Waits = ev.waits(q.QueryID)
		var doc *plan.DocNode
		t.Plan, doc = ev.plan(q.QueryID)
		t.Fix = ev.fix(q.QueryID, t.Waits, t.Plan, doc)
		r.CoveredMS = roundSig(r.CoveredMS + q.TotalMS)
		r.Queries = append(r.Queries, t)
	}
	r.Headline = topHeadline(r)
	return r
}

func topHeadline(r *TopReport) string {
	n := len(r.Queries)
	if n == 0 || r.TotalMS <= 0 {
		return "No statement has been recorded yet."
	}
	share := roundSig(math.Min(1, r.CoveredMS/r.TotalMS))
	r.CoveredShare = &share
	who := fmt.Sprintf("The top %d queries take", n)
	if n == 1 {
		who = "One query takes"
	}
	return fmt.Sprintf("%s %s of all execution time.", who, shareText(share))
}

// shareText does not round a part up to all, or something down to nothing.
func shareText(v float64) string {
	switch p := v * 100; {
	case p >= 99.5 && v < 1:
		return "over 99%"
	case p > 0 && p < 1:
		return "less than 1%"
	default:
		return fmt.Sprintf("%.0f%%", p)
	}
}

func loadStep(q model.QueryStat, total float64) LoadStep {
	s := LoadStep{Calls: q.Calls, MeanMS: q.MeanMS, TotalMS: q.TotalMS}
	if total > 0 {
		v := roundSig(q.TotalMS / total)
		s.Share = &v
	}
	switch {
	case q.Calls == 1:
		s.Comment = "It ran only once."
	case q.MeanMS >= slowCallMS:
		s.Comment = "Each call is slow: the time per call is what to bring down."
	case q.MeanMS < fastCallMS:
		s.Comment = "Each call is fast: the time comes from the number of calls."
	default:
		s.Comment = "Both the time per call and the number of calls matter."
	}
	return s
}

func (ev TopEvidence) waits(id int64) WaitStep {
	s := WaitStep{Classes: []WaitClass{}}
	counts := map[[2]string]int{} // class and event
	where := ""
	switch {
	case ev.History.Has(id):
		h := ev.History
		s.Source, s.From, s.To, where = WaitsHistory, &h.From, &h.To, "the recorded history"
		for _, l := range h.Load {
			if l.QueryID == strconv.FormatInt(id, 10) {
				class, event := model.CountedWait(l.WaitClass, l.WaitEvent)
				if class == noWait || class == "" {
					class, event = model.NoWait, ""
				}
				counts[[2]string{class, event}] += l.Samples
			}
		}
	case ev.Live == nil || ev.Live.Polls == 0:
		s.Comment = "Its waits are unknown: there is no history of it, and live sampling did not work."
		return s
	case ev.Snapshot.Server.VersionNum < 140000:
		s.Comment = "Its waits are unknown: PostgreSQL shows which query a session runs only from version 14 on."
		return s
	default:
		l := ev.Live
		s.Source, s.From, s.To = WaitsLive, &l.From, &l.To
		where = fmt.Sprintf("a live sample of %.0f seconds", l.To.Sub(l.From).Seconds())
		for _, w := range l.Waits {
			if w.QueryID == id {
				counts[[2]string{w.Class, w.Event}] += w.Samples
			}
		}
	}

	classes, top := map[string]*WaitClass{}, map[string]int{}
	for k, n := range counts {
		s.Samples += n
		c := classes[k[0]]
		if c == nil {
			c = &WaitClass{Class: k[0]}
			classes[k[0]] = c
		}
		c.Samples += n
		if k[1] != "" && (n > top[k[0]] || n == top[k[0]] && k[1] < c.TopEvent) {
			top[k[0]], c.TopEvent = n, k[1]
		}
	}
	for _, c := range classes {
		c.Share = roundSig(float64(c.Samples) / float64(s.Samples))
		s.Classes = append(s.Classes, *c)
	}
	slices.SortFunc(s.Classes, func(a, b WaitClass) int {
		return cmp.Or(cmp.Compare(b.Samples, a.Samples), cmp.Compare(a.Class, b.Class))
	})
	s.Enough = s.Samples >= model.WaitMinSamples
	switch {
	case s.Samples == 0:
		s.Comment = "It was not running during " + where + ", so its waits are unknown."
	case !s.Enough:
		s.Comment = fmt.Sprintf("Too few samples for a conclusion: %d in %s, %d needed.", s.Samples, where, model.WaitMinSamples)
	default:
		s.Comment = waitComment(s.Classes[0])
	}
	return s
}

func waitComment(top WaitClass) string {
	if top.Share < dominantShare {
		return "No single kind of wait dominates."
	}
	switch top.Class {
	case model.NoWait:
		return "It mostly runs without a reported wait: neither locks nor the disk hold it up."
	case "Lock":
		return "It mostly waits for locks that other sessions hold."
	case "IO":
		return "It is disk-bound: it mostly waits for reads or writes."
	case "LWLock":
		return "It mostly waits for access to shared memory, a sign of many sessions doing the same thing."
	case "Client":
		return "It mostly waits for the client to take the rows or to send data."
	}
	return "It mostly waits for " + cmp.Or(strings.TrimPrefix(top.TopEvent, top.Class+":"), top.Class) + " (" + top.Class + ")."
}

// dominated says whether the query mostly waits in one class, on enough samples.
func (s WaitStep) dominated(class string) bool {
	return s.Enough && s.Classes[0].Class == class && s.Classes[0].Share >= dominantShare
}

func (ev TopEvidence) plan(id int64) (PlanStep, *plan.DocNode) {
	p, ok := ev.Plans[id]
	why := p.Unavailable
	if !ok {
		why = "it was not asked for"
	}
	var step *plan.Step
	if p.Doc != nil {
		if step = p.Doc.TopStep(); step == nil {
			why = "it has no costs to compare"
		}
	}
	if step == nil {
		return PlanStep{Unavailable: why, Comment: "No plan: " + why + "."}, nil
	}
	n := step.Node
	s := PlanStep{Source: PlanEstimated, Generic: p.Generic, Step: n.Label(), Measured: step.Measured, OwnMS: step.OwnMS,
		Table: step.Name(), Filter: n.Filter, StopsEarly: step.Limited}
	if p.Doc.Mode == plan.ModeExecuted { // its rows are counted, wherever it stopped
		s.StopsEarly = false
		at := p.Doc.ObservedAt
		s.Source, s.ObservedAt = PlanCaptured, &at
	}
	share := roundSig(step.Share)
	s.Share = &share
	size := findSize(ev.Sizes, n)
	if size != nil {
		s.TableBytes = &size.Bytes
		if size.Rows > 0 {
			s.TableRows = &size.Rows
			step.SeqScanReads(size.Rows)
		}
	}
	s.RowsRead, s.RowsOut = step.RowsRead, step.RowsReturned
	s.Comment = planComment(s, step)
	return s, n
}

func findSize(sizes []plan.TableSize, n *plan.DocNode) *plan.TableSize {
	var hit *plan.TableSize
	for i := range sizes {
		if s := &sizes[i]; n.Relation != "" && s.Name == n.Relation && (n.Schema == "" || n.Schema == s.Schema) {
			if hit != nil {
				return nil
			}
			hit = s
		}
	}
	return hit
}

// planComment describes the step and leaves what to do to the fix step.
func planComment(s PlanStep, step *plan.Step) string {
	n, loops := step.Node, math.Max(1, step.Loops)
	if n.ParallelAware {
		loops = 1 // the loops are workers that share one pass
	}
	most := "The planner expects this step to cost the most."
	if s.Measured {
		most = "This step took the most time."
	}
	if n.Spilled() {
		return "This step did not fit in memory and wrote temporary files."
	}
	if n.Relation == "" {
		return most
	}
	// An estimated sequential scan is judged by its table below.
	if (s.Source == PlanCaptured || n.Type != "Seq Scan") && s.RowsRead != nil && s.RowsOut != nil &&
		*s.RowsRead >= 1000 && *s.RowsRead >= 10*math.Max(1, *s.RowsOut) {
		return fmt.Sprintf("It reads %s rows to keep %s.", plan.HumanRows(*s.RowsRead), plan.HumanRows(*s.RowsOut))
	}
	if n.Type != "Seq Scan" {
		if strings.HasPrefix(n.Type, "Index") || strings.HasPrefix(n.Type, "Bitmap") {
			return "It finds its rows through an index."
		}
		return most
	}
	if s.TableRows == nil {
		return "It reads the whole table, whose size is unknown: it was never analyzed."
	}
	switch plan.JudgeSeqScan(*s.TableRows, *s.RowsOut/loops, n.Filter != "") {
	case plan.ScanSelective:
		if s.StopsEarly {
			return fmt.Sprintf("It reads up to all %s rows of the table until enough match.", plan.HumanRows(*s.TableRows))
		}
		return fmt.Sprintf("It reads the whole table, %s rows, to keep %s.", plan.HumanRows(*s.TableRows), plan.HumanRows(*s.RowsOut/loops))
	case plan.ScanSmall:
		if loops >= 1000 {
			return fmt.Sprintf("The table is small, but it is read %s times.", plan.HumanRows(loops))
		}
		return "The table is small, so reading all of it is cheap."
	}
	return "It needs much of the table, so reading all of it is reasonable."
}

func (ev TopEvidence) fix(id int64, w WaitStep, p PlanStep, n *plan.DocNode) FixStep {
	s := FixStep{Advice: []advice.Advice{}}
	b := ev.liveBlocker(id)
	// A queue recorded in several polls is evidence by itself, also with few samples.
	if b == nil && w.Source == WaitsHistory && w.Classes[0].Class == "Lock" && w.Classes[0].Share >= dominantShare {
		b = ev.recordedBlocker(id)
	}
	if b != nil || w.dominated("Lock") {
		// Time spent in a queue says nothing about the plan: an index does not shorten it.
		s.Result, s.Blocker, s.Comment = FixBlocked, b, blockerComment(b)
		return s
	}
	dismissed := false
	if ev.Report != nil {
		for _, a := range ev.Report.Advice {
			if !concerns(a, id, p, n) {
				continue
			}
			if ev.Advisors.Dismissed[a.ID] {
				dismissed = true
				continue
			}
			s.Advice = append(s.Advice, a)
		}
	}
	s.NotChecked = ev.notChecked(id)
	if ev.Live == nil || len(ev.Live.Looks) < minBlockLooks || ev.Snapshot.Server.VersionNum < 140000 {
		s.NotChecked = append(s.NotChecked, "whether another session blocks it now")
	}
	if len(s.Advice) > 0 {
		s.Result, s.Comment = FixFound, strings.TrimSuffix(s.Advice[0].Title, ".")+"."
		return s
	}
	s.Result, s.Comment = FixNothing, "The advisors found nothing to fix here."
	if dismissed {
		s.Comment = "Nothing new: what the advisors found for this query was dismissed earlier."
	} else if len(s.NotChecked) > 0 {
		s.Comment = "The advisors found nothing, but not everything could be checked."
	}
	return s
}

// concerns links a recommendation to a query: it names the query, or it is about
// the table its largest step reads.
func concerns(a advice.Advice, id int64, p PlanStep, n *plan.DocNode) bool {
	q := strconv.FormatInt(id, 10)
	if a.QueryID == q || slices.ContainsFunc(a.Evidence, func(e advice.Evidence) bool { return e.Name == "query "+q }) {
		return true
	}
	if n == nil || p.Table == "" {
		return false
	}
	switch {
	case a.Rule == "index.missing": // one proposal is kept for all queries it serves
		table, keys, ok := splitObject(a.Object)
		return ok && table == p.Table && len(keys) > 0 && n.Type == "Seq Scan" && mentions(n.Filter, keys[0])
	case a.Advisor == advice.AdvisorVacuum:
		return a.Object == p.Table && a.Severity != model.SeverityInfo
	}
	return false
}

// mentions says whether an expression has the column as a word of its own.
func mentions(expr, column string) bool {
	ts, ok := tokenize(expr)
	return ok && slices.ContainsFunc(ts, func(t token) bool { return t.s == strings.Trim(column, `"`) })
}

// notChecked is why the index advisor may have missed something for this query.
func (ev TopEvidence) notChecked(id int64) []string {
	if ev.Report == nil {
		return []string{"the advisors did not run"}
	}
	for _, u := range ev.Advisors.Unplanned {
		if u.QueryID == id {
			return []string{"the planner could not test indexes for it: " + u.Why()}
		}
	}
	switch {
	case ev.Advisors.Stale[id]:
		return []string{"an index was not tested because the statistics of its table are stale; run ANALYZE first"}
	case ev.Advisors.Planned == nil:
		return []string{cmp.Or(ev.Advisors.PlannerNote, "the planner was not asked about indexes")}
	case !ev.Advisors.Planned[id]:
		return []string{"the planner tests indexes for the slowest plain SELECTs only"}
	}
	return nil
}

// liveBlocker finds who holds up a query now. It has to wait in more than one
// look; the root is the one seen most often, then the latest.
func (ev TopEvidence) liveBlocker(id int64) *RootBlocker {
	if ev.Live == nil || id == 0 {
		return nil
	}
	blocked, seen := 0, map[int]int{}
	last := map[int]RootBlocker{}
	order := []int{}
	for _, look := range ev.Live.Looks {
		roots := rootsOf(look, id)
		if len(roots) > 0 {
			blocked++
		}
		for _, r := range roots {
			r.Source, r.SeenAt = WaitsLive, ev.Live.To
			seen[r.PID]++
			last[r.PID] = r
			order = append(slices.DeleteFunc(order, func(p int) bool { return p == r.PID }), r.PID)
		}
	}
	if blocked < minBlockLooks {
		return nil
	}
	best := order[len(order)-1]
	for _, p := range slices.Backward(order) {
		if seen[p] > seen[best] {
			best = p
		}
	}
	b := last[best]
	return &b
}

// rootsOf follows every session that runs the query to the heads of its queue.
func rootsOf(look model.LockLook, id int64) (out []RootBlocker) {
	waits := map[int][]int{}
	for _, w := range look.Waiters {
		waits[w.PID] = w.BlockedBy
	}
	added := map[int]bool{}
	add := func(pid int, cycle bool) {
		if added[pid] {
			return
		}
		added[pid] = true
		b := RootBlocker{PID: pid, Cycle: cycle}
		for _, h := range look.Holders {
			if h.PID == pid {
				b.State, b.XactSeconds, b.Query, b.User, b.App, b.OtherDB = h.State, h.XactS, h.Query, h.User, h.App, h.OtherDB
			}
		}
		out = append(out, b)
	}
	for _, w := range look.Waiters {
		if w.QueryID != id {
			continue
		}
		found, visited := false, map[int]bool{w.PID: true}
		for queue := slices.Clone(w.BlockedBy); len(queue) > 0; queue = queue[1:] {
			pid := queue[0]
			if visited[pid] {
				continue
			}
			visited[pid] = true
			if len(waits[pid]) == 0 {
				found = true
				add(pid, false)
			}
			queue = append(queue, waits[pid]...)
		}
		if !found && len(w.BlockedBy) > 0 {
			add(w.BlockedBy[0], true)
		}
	}
	return out
}

// recordedBlocker is the root of the newest recorded queue the query stood in.
func (ev TopEvidence) recordedBlocker(id int64) *RootBlocker {
	q := strconv.FormatInt(id, 10)
	var waits func(n *timeline.BlockNode) bool
	waits = func(n *timeline.BlockNode) bool {
		return slices.ContainsFunc(n.Waiters, func(w *timeline.BlockNode) bool { return w.QueryID == q || waits(w) })
	}
	var newest *timeline.BlockChain
	for i := range ev.History.Blocking {
		if c := &ev.History.Blocking[i]; c.Observations >= minBlockLooks && waits(c.Root) && (newest == nil || c.LastSeen.After(newest.LastSeen)) {
			newest = c
		}
	}
	if newest == nil {
		return nil
	}
	r := newest.Root
	return &RootBlocker{PID: r.PID, State: r.State, XactSeconds: r.XactSeconds, Query: r.LastSeenSQL, OtherDB: r.Foreign && r.PID != 0,
		Cycle: newest.Cycle, Source: WaitsHistory, SeenAt: newest.LastSeen}
}

func blockerComment(b *RootBlocker) string {
	if b == nil {
		return "It waits for locks, but the session that holds them was not seen. `pgbot waits --duration 60s` can name it."
	}
	who := fmt.Sprintf("session %d", b.PID)
	switch {
	case b.PID == 0:
		who = "a prepared transaction"
	case b.OtherDB:
		who += " of another database"
	}
	if b.State != "" {
		who += " (" + b.State
		if b.XactSeconds >= 1 {
			who += ", transaction open for " + shortDur(b.XactSeconds)
		}
		who += ")"
	}
	if b.Source == WaitsHistory {
		return fmt.Sprintf("It was blocked by %s, last seen at %s. Find out why that transaction held its locks so long.", who, b.SeenAt.UTC().Format("2006-01-02 15:04 UTC"))
	}
	next := "Let that transaction finish, or end it once you know what it does."
	switch {
	case b.Cycle:
		return fmt.Sprintf("It is in a deadlock with %s. PostgreSQL ends one of them after deadlock_timeout.", who)
	case b.PID == 0:
		next = "Look in pg_prepared_xacts, then commit it or roll it back."
	case strings.HasPrefix(b.State, "idle in transaction"):
		next = "Commit or roll back that transaction, and find out why the application left it open."
	}
	return fmt.Sprintf("It is blocked by %s. %s", who, next)
}

// TopSchema is the committed JSON Schema of the document.
func TopSchema() []byte {
	return model.ReflectSchema(&TopReport{}, "https://pgbot.dev/schema/pgbot-query-analysis-"+TopVersion+".json",
		"The queries that take the most time, explained: pgbot queries --analyze --json.")
}
