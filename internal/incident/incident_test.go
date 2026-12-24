package incident

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// source plays batches of a database, one after another.
type source struct {
	t      *testing.T
	at     time.Time
	length time.Duration
	state  *State
	rules  []Override
	log    []string // action kind, without updates
	last   *Result
}

type change = func(*telemetry.Batch)

func play(t *testing.T) *source { return &source{t: t, at: epoch, length: time.Minute} }

func (s *source) batch(changes ...change) *telemetry.Batch {
	sec := s.length.Seconds()
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, Start: s.at, End: s.at.Add(s.length), SentAt: s.at.Add(s.length + time.Second),
		Coverage:   telemetry.Coverage{WallSeconds: sec, CoveredSeconds: sec, Polls: 6},
		Collectors: []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusOK}, {Name: "statements", Status: telemetry.StatusOK}}}
	s.at = b.End
	gauge("pg_up", 1)(b)
	for _, c := range changes {
		c(b)
	}
	return b
}

func (s *source) send(changes ...change) *Result {
	s.t.Helper()
	return s.step(Input{Now: s.at.Add(time.Second), Batch: s.batch(changes...)})
}

func (s *source) times(n int, changes ...change) {
	s.t.Helper()
	for range n {
		s.send(changes...)
	}
}

// step hands the state over as JSON, as a caller does.
func (s *source) step(in Input) *Result {
	s.t.Helper()
	in.Rules = s.rules
	if s.state != nil {
		raw, err := json.Marshal(s.state)
		if err != nil {
			s.t.Fatal(err)
		}
		in.State = new(State)
		if err := json.Unmarshal(raw, in.State); err != nil {
			s.t.Fatal(err)
		}
	}
	r, err := Evaluate(in)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := json.Marshal(r); err != nil {
		s.t.Fatal(err)
	}
	s.state, s.last = r.State, r
	for _, x := range r.Transitions {
		if x.Action != Updated {
			line := x.Action + " " + x.Kind
			if x.Reason != "" {
				line += " " + x.Reason
			}
			s.log = append(s.log, line)
		}
	}
	return r
}

func (s *source) expect(what, want string) {
	s.t.Helper()
	if got := strings.Join(s.log, ", "); got != want {
		s.t.Errorf("%s:\n got %s\nwant %s", what, got, want)
	}
	s.log = nil
}

func (s *source) incident(kind string) Incident {
	s.t.Helper()
	for _, in := range s.state.Incidents {
		if in.Kind == kind {
			return in
		}
	}
	s.t.Fatalf("no incident %s", kind)
	return Incident{}
}

func gauge(name string, v float64) change {
	return func(b *telemetry.Batch) {
		m := telemetry.Metric{Name: name, Kind: telemetry.Metrics[name].Kind, Unit: telemetry.Metrics[name].Unit, At: b.End.Add(-time.Second), Value: v}
		if m.Kind == telemetry.KindDelta {
			m.IntervalSeconds = b.End.Sub(b.Start).Seconds()
		}
		if err := m.Validate(); err != nil {
			panic(err)
		}
		b.Metrics = append(b.Metrics, m)
	}
}

func query(name string, calls int64, mean float64) change {
	return func(b *telemetry.Batch) {
		b.Queries = append(b.Queries, telemetry.QueryDelta{QueryID: name, TopLevel: true, Calls: calls, TotalMS: float64(calls) * mean})
		for i := range b.Metrics {
			if b.Metrics[i].Name == "pg_statement_calls" {
				b.Metrics[i].Value += float64(calls)
				return
			}
		}
		gauge("pg_statement_calls", float64(calls))(b)
	}
}

func edge(waiter, blocker int, wait float64) change {
	return func(b *telemetry.Batch) {
		b.Blocking = append(b.Blocking, telemetry.BlockEdge{At: b.End.Add(-time.Second), WaiterPID: waiter, WaiterBackendStart: epoch, BlockerPID: blocker, BlockerBackendStart: epoch, WaitSeconds: wait, LockType: "tuple"})
	}
}

func backend(pid int, state string, xact, query float64) change {
	return func(b *telemetry.Batch) {
		b.Sessions = append(b.Sessions, telemetry.SessionSample{PID: pid, BackendStart: epoch, At: b.End.Add(-time.Second), State: state, XactSeconds: xact, QuerySeconds: query, QueryText: "SELECT canary"})
	}
}

func all(cs ...change) change {
	return func(b *telemetry.Batch) {
		for _, c := range cs {
			c(b)
		}
	}
}

func connected(n float64) change {
	return all(gauge("pg_connections_used", n), gauge("pg_connections_usable", 100), gauge("pg_connections_max", 103))
}

func TestDurationHysteresisAndGaps(t *testing.T) {
	s := play(t)
	s.length = 10 * time.Second
	s.times(5, connected(90))
	s.expect("50 seconds are not 60", "")
	s.at = s.at.Add(10 * time.Minute)
	s.times(5, connected(90))
	s.expect("a gap is not breach time", "")
	s.send(connected(90))
	s.expect("after a minute", "opened connection_saturation")
	s.times(20, connected(80))
	s.times(20)
	calm := s.batch(connected(10))
	calm.Backfill = true
	if r := s.step(Input{Now: s.at, Batch: calm}); r.Evaluated || r.Skipped != SkippedBackfill {
		t.Errorf("backfill: %+v", r)
	}
	old := s.batch(connected(10))
	s.send(connected(97))
	if r := s.step(Input{Now: s.at, Batch: old}); r.Skipped != SkippedOutOfOrder {
		t.Errorf("out of order: %+v", r)
	}
	late := s.batch(connected(10))
	late.SentAt = late.End.Add(time.Hour)
	if r := s.step(Input{Now: s.at, Batch: late}); r.Skipped != SkippedLate {
		t.Errorf("late: %+v", r)
	}
	s.expect("between the limits, without samples and from the past nothing ends", "escalated connection_saturation")
	s.times(5, connected(20))
	s.expect("50 calm seconds", "")
	s.send(connected(20))
	s.expect("60 calm seconds", "resolved connection_saturation recovered")
}

func TestSaturationCountsOnlyUsableSlots(t *testing.T) {
	s := play(t)
	s.send(gauge("pg_connections_used", 83), gauge("pg_connections_usable", 97), gauge("pg_connections_max", 100))
	s.expect("83 of 97", "opened connection_saturation")
	s = play(t)
	s.send(gauge("pg_connections_used", 83), gauge("pg_connections_max", 100))
	s.expect("an older collector: 83 of 100", "")
}

func TestRecurrenceWithinADay(t *testing.T) {
	s := play(t)
	blocked := edge(2, 1, 60)
	s.send(blocked)
	s.send()
	s.send(blocked)
	if in := s.incident(Blocking); in.Episode != 2 || !in.Active {
		t.Errorf("%+v", in)
	}
	s.send()
	s.at = s.at.Add(23 * time.Hour)
	s.send(blocked)
	s.send()
	s.at = s.at.Add(25 * time.Hour)
	s.send()
	if len(s.state.Incidents) != 0 {
		t.Errorf("kept: %+v", s.state.Incidents)
	}
	s.send(blocked)
	s.expect("episodes", "opened sustained_blocking, resolved sustained_blocking recovered, recurred sustained_blocking, resolved sustained_blocking recovered, "+
		"recurred sustained_blocking, resolved sustained_blocking recovered, opened sustained_blocking")
}

func TestBlockingByRoot(t *testing.T) {
	s := play(t)
	// 3 → 2 → 1, 4 → 1 and 5 → {1, 2} have one root; 26 → 25 has another.
	r := s.send(edge(3, 2, 40), edge(2, 1, 60), edge(4, 1, 35), edge(5, 1, 31), edge(5, 2, 31), edge(26, 25, 45), backend(1, "idle in transaction", 90, 80))
	if len(r.Transitions) != 2 || r.Transitions[0].Title != "4 sessions blocked by backend 1, idle in transaction" || r.Transitions[0].Evidence["waiters"] != 4 || r.Transitions[0].Observed != 60 {
		t.Fatalf("%+v", r.Transitions)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "canary") {
		t.Error("SQL in the evidence")
	}
	if n := len(r.Transitions[0].Evidence["edges"].([]map[string]any)); n != 5 {
		t.Errorf("%d edges", n)
	}
	s.log = nil
	s.send(edge(3, 2, 50), edge(2, 1, 70))
	s.expect("one ended", "resolved sustained_blocking recovered")
	s.send(func(b *telemetry.Batch) { b.Collectors[0].Status = telemetry.StatusDenied })
	s.expect("nobody looked", "")
	s.send(edge(2, 1, 310))
	s.expect("five minutes", "escalated sustained_blocking")
	s.send(edge(7, 8, 90), edge(8, 7, 90), edge(9, 7, 80))
	s.expect("a circle is one problem", "opened sustained_blocking, resolved sustained_blocking recovered")
	s.send()
	s.log = nil
	// 2 was a root at first and then a waiter itself: only the head is a problem.
	s.send(func(b *telemetry.Batch) {
		edge(3, 2, 40)(b)
		b.Blocking[0].At = b.Start.Add(time.Second)
		edge(3, 2, 80)(b)
		edge(2, 1, 35)(b)
	})
	s.expect("a longer chain", "recurred sustained_blocking")
	if in := s.last.Transitions[0]; in.Title != "2 sessions blocked by backend 1" {
		t.Error(in.Title)
	}
}

func TestOneTransactionIsOneIncident(t *testing.T) {
	idle, xact := "pg_longest_idle_in_transaction", "pg_longest_transaction"
	s := play(t)
	s.send(gauge(idle, 900), gauge(xact, 910), backend(1, "idle in transaction", 910, 900), edge(2, 1, 600))
	s.expect("the root of a chain", "opened sustained_blocking, opened long_idle_transaction")
	if n := s.last.Notices; len(n) != 1 || n[0].Lead.Kind != IdleInTx {
		t.Errorf("two incidents, one message: %+v", n)
	}
	s.send(gauge(idle, 960), gauge(xact, 970), backend(1, "idle in transaction", 970, 960))
	s.expect("it blocks nobody any more", "resolved sustained_blocking recovered")

	s = play(t)
	s.send(gauge(idle, 5), gauge(xact, 1200), backend(1, "idle in transaction", 1200, 5))
	s.expect("short pauses do not make it idle", "opened long_transaction")
	s.send(gauge(idle, 300), gauge(xact, 1500), backend(1, "idle in transaction", 1500, 300))
	s.expect("no false recovery when it is left idle", "opened long_idle_transaction")
	s.send(gauge(idle, 0), gauge(xact, 0))
	s.expect("over", "resolved long_idle_transaction recovered, resolved long_transaction recovered")

	s = play(t)
	s.send(gauge(xact, 20), func(b *telemetry.Batch) {
		b.Sessions = []telemetry.SessionSample{{PID: 9, BackendStart: epoch, State: "active", XactSeconds: 9000, BackendType: "autovacuum worker"}}
	}, edge(2, 1, 1), backend(1, "active", 15, 15))
	s.expect("a long vacuum", "")
}

func TestQueryRegression(t *testing.T) {
	s := play(t)
	calm := all(query("slow", 100, 20), query("busy", 100, 20), query("rare", 1, 20), query("tiny", 100, 0.1))
	s.times(40, calm)
	s.times(3, query("slow", 100, 90), query("busy", 900, 20), query("rare", 1, 900), query("tiny", 100, 0.9), func(b *telemetry.Batch) {
		b.Queries = append(b.Queries, telemetry.QueryDelta{QueryID: "partial", TopLevel: true, Calls: 100, TotalMS: 90000, Partial: true})
	})
	s.expect("only the slower one", "opened query_regression")
	if x := s.last.Transitions[0]; x.Title != "Query slow slower than usual" || x.Key != "slow//true" || x.ObservedText != "4.5 times the usual time per call" {
		t.Errorf("%+v", x)
	}
	s.times(5, calm)
	s.expect("over", "resolved query_regression recovered")
	s.times(5, query("slow", 100, 500), edge(2, 1, 50))
	s.expect("slow because of locks is the lock's incident", "opened sustained_blocking")

	s = play(t)
	s.times(5, query("slow", 100, 20))
	s.times(5, query("slow", 100, 90))
	s.expect("cold start", "")
}

func TestQueryThatStopped(t *testing.T) {
	s := play(t)
	s.length = 10 * time.Minute
	other := query("other", 10, 1)
	s.times(6, query("slow", 100, 20))
	s.send(query("slow", 100, 90))
	s.times(35, other)
	s.send(query("slow", 1, 90))
	s.times(35, other)
	s.at = s.at.Add(8 * time.Hour)
	s.send(other)
	s.times(40, other, func(b *telemetry.Batch) { b.Collectors[1].Status = telemetry.StatusError })
	s.times(40, func(b *telemetry.Batch) {
		for i := range telemetry.MaxQueries {
			query(fmt.Sprint("top", i), 10, 5)(b)
		}
	})
	s.expect("a rare call, silence, an unread or a cut list prove nothing", "opened query_regression")
	s.times(36)
	s.expect("six hours", "resolved query_regression query_not_seen")
	if in := s.incident(QueryRegression); *in.Observed < 4 {
		t.Errorf("the last measured value is lost: %v", *in.Observed)
	}
	if len(s.state.Signals) != 0 {
		t.Errorf("signals left: %+v", s.state.Signals)
	}
}

func TestSlowQuery(t *testing.T) {
	s := play(t)
	s.times(4, query("report", 20, 800), query("nightly", 2, 9000))
	s.expect("four minutes", "")
	s.send(query("report", 20, 800), query("nightly", 2, 9000))
	s.expect("five minutes", "opened slow_query")
	s.send(query("report", 20, 6000))
	s.expect("worse", "escalated slow_query")
	s.times(5, query("report", 20, 100))
	s.expect("faster", "resolved slow_query recovered")

	s = play(t)
	s.times(40, query("q", 50, 100))
	s.times(20, query("q", 50, 900))
	s.expect("slower than usual says it already", "opened query_regression")
}

func TestQueryCallSpike(t *testing.T) {
	s := play(t)
	usual := all(query("n1", 300, 1), query("page", 3000, 1))
	s.times(40, usual)
	s.times(10, query("n1", 3000, 1), query("page", 30000, 1))
	s.expect("ten times the traffic is no loop", "")
	s.times(20, usual)
	s.times(5, query("n1", 6000, 1), query("page", 3000, 1))
	s.expect("a loop", "opened query_call_spike")
	s.times(5, query("page", 3000, 1))
	s.expect("it stopped", "resolved query_call_spike recovered")
	s.times(5, query("n1", 6000, 1), query("page", 3000, 1))
	s.expect("again", "recurred query_call_spike")
	s.times(24*60, query("n1", 6000, 1), query("page", 3000, 1))
	s.expect("a day later it is usual", "resolved query_call_spike became_usual")
	s.times(60, query("n1", 6000, 1), query("page", 3000, 1))
	s.expect("and stays so", "")
}

func TestWALSpike(t *testing.T) {
	s := play(t)
	mb := func(perSecond float64) change { return gauge("pg_wal_bytes", perSecond*60*(1<<20)) }
	s.times(40, mb(0.01))
	s.times(10, mb(0.9))
	s.expect("little WAL", "")
	s = play(t)
	s.times(40, mb(2))
	s.times(4, mb(9))
	s.send(mb(2))
	s.times(4, mb(9))
	s.expect("short bursts", "")
	s.send(mb(9))
	s.expect("five minutes", "opened wal_spike")
	if x := s.last.Transitions[0]; x.ObservedText != "4.5 times the usual rate" || x.Severity != "info" {
		t.Errorf("%+v", x)
	}
	s.times(5, mb(2))
	s.expect("over", "resolved wal_spike recovered")
}

func TestCacheAndTempFiles(t *testing.T) {
	s := play(t)
	blocks := func(hit, read float64) change {
		return all(gauge("pg_blocks_hit", hit), gauge("pg_blocks_read", read))
	}
	s.times(20, blocks(1000, 9000))
	s.times(20, blocks(1e6, 1e5))
	s.expect("few reads, or nine of ten served", "")
	s.times(9, blocks(1e6, 2e5))
	s.expect("nine minutes", "")
	s.send(blocks(1e6, 2e5))
	s.expect("ten", "opened low_cache_hit")
	if x := s.last.Transitions[0]; x.ObservedText != "17% of block reads missed the cache" || x.ExpectedText != "below 10% of block reads missed the cache" {
		t.Errorf("%+v", x)
	}
	s.times(10, blocks(1e6, 1e4))
	s.expect("over", "resolved low_cache_hit recovered")

	temp := func(mb float64) change { return gauge("pg_temp_bytes", mb*60*(1<<20)) }
	s.times(20, temp(8))
	s.times(10, temp(12))
	s.expect("spilling", "opened temp_file_spill")
	if x := s.last.Transitions[0]; x.ObservedText != "12 MB/s" {
		t.Errorf("%+v", x)
	}
}

func TestDeadlocksLagFreeze(t *testing.T) {
	s := play(t)
	bad := all(gauge("pg_replication_lag", 1<<30), gauge("pg_xid_age", 1.7e9))
	s.send(gauge("pg_deadlocks", 2), bad)
	s.expect("at once", "opened deadlocks, opened freeze_risk")
	if in := s.incident(FreezeRisk); in.Severity != "critical" {
		t.Error(in.Severity)
	}
	s.send(gauge("pg_deadlocks", 0), bad)
	s.expect("two minutes behind", "opened replication_lag")
	s.times(10, gauge("pg_deadlocks", 0), gauge("pg_replication_lag", 0), gauge("pg_xid_age", 1e8))
	s.expect("over", "resolved replication_lag recovered, resolved freeze_risk recovered, resolved deadlocks recovered")
}

func TestSourceDownAndSilence(t *testing.T) {
	s := play(t)
	s.send(connected(99))
	s.log = nil
	down := func(b *telemetry.Batch) {
		b.Metrics = nil
		gauge("pg_up", 0)(b)
		b.Coverage = telemetry.Coverage{WallSeconds: 60, FailedPolls: 6}
	}
	s.times(300, down)
	s.expect("one outage", "opened source_unreachable")
	s.send()
	s.expect("back", "resolved source_unreachable recovered")
	if x := s.last.Transitions[0]; x.ObservedText != "connection accepted" {
		t.Error(x.ObservedText)
	}
	silent := func(sec float64, why string) *Result {
		last := s.at
		return s.step(Input{Now: s.at.Add(time.Duration(sec) * time.Second), Silence: &Silence{Seconds: sec, LastBatchAt: &last, Reason: why}})
	}
	silent(170, "")
	s.expect("not yet", "")
	silent(200, "clock_skew")
	silent(400, "")
	s.expect("once", "opened signal_loss")
	if in := s.incident(SignalLoss); in.Title != "Alerts are off: the collector's clock is wrong" || *in.Peak != 400 {
		t.Errorf("%+v", in)
	}
	s.send()
	s.expect("a live batch ends it", "resolved signal_loss recovered")

	s = play(t)
	silent(1000, "")
	s.expect("never observed", "")
}

func TestASkippedBatchChangesNothing(t *testing.T) {
	s := play(t)
	s.send(edge(2, 1, 60), query("q", 100, 1))
	s.send(query("q", 100, 1))
	before, _ := json.Marshal(s.state)
	b := s.batch()
	b.Backfill = true
	r := s.step(Input{Now: s.at.AddDate(1, 0, 0), Batch: b})
	if after, _ := json.Marshal(r.State); string(after) != string(before) {
		t.Errorf("before %s\nafter  %s", before, after)
	}
}

func TestClockAhead(t *testing.T) {
	s := play(t)
	now := s.at.Add(time.Minute)
	b := s.batch()
	b.Start, b.End = b.Start.Add(time.Hour), b.End.Add(time.Hour)
	r := s.step(Input{Now: now, Batch: b})
	if want := now.Add(lateAfter); !r.State.LastEnd.Equal(want) {
		t.Errorf("last end %s, want %s", r.State.LastEnd, want)
	}
}

func TestOverrides(t *testing.T) {
	num, no, sev := func(v float64) *float64 { return &v }, false, "fatal"
	s := play(t)
	s.rules = []Override{{Kind: Saturation, Threshold: num(0.5), Recover: num(0.4)}, {Kind: Saturation, Severity: &sev}, {Kind: "nope"}, {Kind: Saturation, Recover: num(0.9)}}
	r := s.send(connected(60))
	s.expect("the good one applies", "opened connection_saturation")
	if len(r.Problems) != 3 {
		t.Errorf("%+v", r.Problems)
	}
	s.rules = append(s.rules, Override{Kind: Saturation, Enabled: &no})
	s.send() // without any reading
	s.expect("turned off", "resolved connection_saturation rule_disabled")

	rules, problems := Effective([]Override{{Kind: FreezeRisk, Threshold: num(1.7e9)}})
	for _, r := range rules {
		if r.Kind == FreezeRisk && (len(problems) > 0 || r.Threshold != 1.7e9 || *r.Critical != 1.7e9) {
			t.Errorf("a threshold above the default critical value: %+v %v", r, problems)
		}
	}
	for _, d := range Defaults() {
		if why := d.problem(); why != "" || d.Title == "" || d.Description == "" || d.NextStep == "" {
			t.Errorf("%s: %s", d.Kind, why)
		}
	}
}

func TestInputErrors(t *testing.T) {
	b := play(t).batch()
	for _, in := range []Input{{}, {Now: epoch}, {Batch: b}, {Now: epoch, Batch: b, Silence: &Silence{}}, {Now: epoch, Batch: &telemetry.Batch{}}} {
		if _, err := Evaluate(in); err == nil {
			t.Errorf("accepted %+v", in)
		}
	}
}

func BenchmarkEvaluate(b *testing.B) {
	s := play(&testing.T{})
	busy := func(x *telemetry.Batch) {
		for i := range telemetry.MaxQueries {
			query(fmt.Sprintf("%018d", i), 100, float64(i))(x)
		}
		for i := range 100 {
			backend(i+1, "active", 90, 90)(x)
			if i > 0 {
				edge(i+1, (i+1)/2, float64(i))(x)
			}
		}
		connected(90)(x)
	}
	s.times(30, busy)
	batch := s.batch(busy)
	b.ResetTimer()
	for b.Loop() {
		if _, err := Evaluate(Input{Now: s.at, Batch: batch, State: s.state}); err != nil {
			b.Fatal(err)
		}
	}
}
