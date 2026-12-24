package incident

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

// waiting is a session that waits for a lock and runs a statement.
func waiting(pid int, query string, xact float64) change {
	return func(b *telemetry.Batch) {
		b.Sessions = append(b.Sessions, telemetry.SessionSample{PID: pid, BackendStart: epoch, At: b.End.Add(-1e9), State: "active", WaitClass: "Lock", XactSeconds: xact, QuerySeconds: xact, QueryID: query})
	}
}

func load(query, class string, seconds float64) change {
	return func(b *telemetry.Batch) {
		b.Load = append(b.Load, telemetry.LoadSample{WaitClass: class, QueryID: query, Seconds: seconds, Samples: int(seconds)})
	}
}

// forgotten is one idle transaction and n clients that wait for its row.
func forgotten(n int, age float64) change {
	cs := []change{backend(1, "idle in transaction", age, age-1), gauge("pg_longest_idle_in_transaction", age-1), gauge("pg_longest_transaction", age), connected(float64(n + 40))}
	for i := range n {
		cs = append(cs, edge(100+i, 1, age-5), waiting(100+i, "7", age-4))
	}
	return all(cs...)
}

// told lists the notices of a step that alert somebody or name a new cause.
func (s *source) told() string {
	var out []string
	for _, n := range s.last.Notices {
		line := n.Action + " " + n.Lead.Kind
		for _, m := range n.Symptoms {
			line += " +" + m.Kind
		}
		if n.CauseFound {
			line += " (cause found)"
		}
		out = append(out, line)
	}
	return strings.Join(out, "; ")
}

func (s *source) tells(what, want string) {
	s.t.Helper()
	if got := s.told(); got != want {
		s.t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// One forgotten transaction and 50 clients: one message, from the first minute to
// the last, and in the end the transaction is its cause.
func TestForgottenTransactionIsOneMessage(t *testing.T) {
	s := play(t)
	messages, alerts := map[string]bool{}, 0
	count := func() {
		for _, n := range s.last.Notices {
			messages[n.Message] = true
			if n.Action == NoticeNew {
				alerts++
			}
		}
	}
	s.send(forgotten(50, 50))
	s.tells("the first minute", "new sustained_blocking +connection_saturation")
	n := s.last.Notices[0]
	if n.Lead.Title != "50 sessions blocked by backend 1, idle in transaction" || n.NextStep != s.last.State.rule(IdleInTx) || !n.Symptoms[0].Active || n.Symptoms[0].Role != RoleSymptom {
		t.Errorf("%+v", n)
	}
	count()
	for age := 110.0; age < 300; age += 60 {
		s.send(forgotten(50, age))
		count()
	}
	s.send(forgotten(50, 350))
	count()
	s.tells("the transaction is the cause", "escalated long_idle_transaction +sustained_blocking +connection_saturation +long_transaction (cause found)")
	for _, x := range s.last.Transitions {
		want := RoleSymptom
		if x.Kind == IdleInTx {
			want = RoleCause
		}
		if x.Role != want || x.NextStep != s.last.State.rule(IdleInTx) || x.Message != n.Message {
			t.Errorf("%s: role %s, message %s, next step %s", x.Kind, x.Role, x.Message, x.NextStep)
		}
		if want == RoleSymptom && (len(x.Links) == 0 || len(x.Links[0].For)+len(x.Links[len(x.Links)-1].For) == 0) {
			t.Errorf("%s: no reason given: %+v", x.Kind, x.Links)
		}
	}
	free := all(connected(40), gauge("pg_longest_idle_in_transaction", 0), gauge("pg_longest_transaction", 0))
	s.send(free)
	s.tells("all over", "resolved long_idle_transaction +sustained_blocking +connection_saturation +long_transaction")
	count()
	if len(messages) != 1 || alerts != 1 {
		t.Errorf("%d messages, %d alerts", len(messages), alerts)
	}
	s.send(forgotten(50, 50))
	s.tells("again within a day", "new sustained_blocking +connection_saturation")
	if s.last.Notices[0].Message == n.Message {
		t.Error("a new episode needs a new message")
	}
}

func (*State) rule(kind string) string {
	for _, r := range Defaults() {
		if r.Kind == kind {
			return r.NextStep
		}
	}
	return ""
}

// As a server showed it: the clients are blocked for less than the limit of an
// incident when the connections are full, and gone when they are counted again.
func TestConnectionsAndWaitersOfOneMoment(t *testing.T) {
	s := play(t)
	early := func(n int, wait float64) change { // seen at the start of the batch only
		return func(b *telemetry.Batch) {
			for i := range n {
				edge(100+i, 1, wait)(b)
				b.Blocking[len(b.Blocking)-1].At = b.Start.Add(1e9)
			}
			backend(1, "idle in transaction", wait+5, wait+4)(b)
		}
	}
	s.send(forgotten(50, 20))
	s.tells("they wait for 15 seconds", "new connection_saturation")
	if x := s.last.Transitions[0]; x.NextStep != s.last.State.rule(IdleInTx) || x.Evidence["blocked_by_one_root"] != 50.0 {
		t.Errorf("wrong advice: %s %v", x.NextStep, x.Evidence)
	}
	s.send(forgotten(50, 80))
	s.tells("now long enough", "updated sustained_blocking +connection_saturation (cause found)")
	if s.last.Notices[0].Correction {
		t.Error("the advice was right from the start")
	}
	numbers := func() map[string]float64 { in := s.incident(Saturation); return in.cause().Numbers }
	before := fmt.Sprint(numbers())
	s.send(early(50, 130), connected(2))
	if got := fmt.Sprint(numbers()); got != before {
		t.Errorf("50 waiters of another moment compared with 2 connections: %s", got)
	}
	// The collector left out the later looks: the first one still counts.
	s = play(t)
	s.send(early(50, 60), connected(90), func(b *telemetry.Batch) { b.Coverage.DroppedItems = 3000 })
	s.tells("cut by its size", "new sustained_blocking +connection_saturation")
	s = play(t)
	s.send(early(50, 60), connected(90))
	s.tells("they were gone when the connections were counted", "new connection_saturation; new sustained_blocking")
}

// A collector before 0.13 stopped in the middle of a look: there the first waiter in
// the queue has waiters and no blocker of its own.
func TestHalfALookShowsNoRoot(t *testing.T) {
	s := play(t)
	s.send(func(b *telemetry.Batch) {
		backend(1, "idle in transaction", 90, 89)(b)
		look := func(back int, most int) {
			for i := 49; i >= 0; i-- { // the last in the queue comes first
				for _, blocker := range append(seq(100, 100+i), 1) {
					if most--; most < 0 {
						return
					}
					edge(100+i, blocker, 80)(b)
					b.Blocking[len(b.Blocking)-1].At = b.End.Add(time.Duration(-back) * time.Second)
				}
			}
		}
		for _, back := range []int{50, 40, 30, 20} {
			look(back, 1<<20)
		}
		look(10, collectorEdges-len(b.Blocking))
		b.Coverage.DroppedItems = 2450
	})
	s.tells("one root", "new sustained_blocking")
	if in := s.last.Notices[0].Lead; !strings.HasPrefix(in.Title, "50 sessions blocked by backend 1") {
		t.Error(in.Title)
	}
}

func seq(from, to int) (out []int) {
	for ; from < to; from++ {
		out = append(out, from)
	}
	return out
}

func TestUnrelatedProblemsStayTwo(t *testing.T) {
	s := play(t)
	// Many connections, and one short queue somewhere else.
	s.send(connected(90), edge(2, 1, 60))
	s.tells("few are blocked", "new connection_saturation; new sustained_blocking")

	s = play(t)
	// A transaction left idle that blocks nobody, while another session does.
	s.send(gauge("pg_longest_idle_in_transaction", 900), gauge("pg_longest_transaction", 901), backend(9, "idle in transaction", 901, 900), backend(1, "active", 70, 60), edge(2, 1, 60))
	s.tells("another session", "new long_idle_transaction; new sustained_blocking")

	s = play(t)
	// The same process id, but not the same session.
	s.send(gauge("pg_longest_idle_in_transaction", 900), gauge("pg_longest_transaction", 901), edge(2, 1, 60), func(b *telemetry.Batch) {
		b.Sessions = append(b.Sessions, telemetry.SessionSample{PID: 1, BackendStart: epoch.Add(-1e12), State: "idle in transaction", XactSeconds: 901, QuerySeconds: 900})
	})
	s.tells("a reused process id", "new long_idle_transaction; new sustained_blocking")

	s = play(t)
	// They waited long before the transaction began: something else holds them.
	s.send(gauge("pg_longest_idle_in_transaction", 400), gauge("pg_longest_transaction", 401), backend(1, "idle in transaction", 401, 400), edge(2, 1, 900))
	s.tells("the wait is older", "new long_idle_transaction; new sustained_blocking")
}

func TestTwoRootsAreNotAddedUp(t *testing.T) {
	s := play(t)
	cs := []change{connected(90)}
	for i := range 25 {
		cs = append(cs, edge(100+i, 1, 60), edge(200+i, 2, 60))
	}
	s.send(cs...)
	if got := s.told(); strings.Count(got, "new ") != 3 || strings.Contains(got, "+") {
		t.Errorf("25 and 25 of 90 behind different roots: %s", got)
	}
}

// The connections were told first, with advice that is wrong once the cause is known.
func TestWrongAdviceIsCorrectedOnce(t *testing.T) {
	s := play(t)
	s.send(connected(90))
	s.tells("alone", "new connection_saturation")
	s.send(forgotten(50, 50))
	s.tells("explained", "updated sustained_blocking +connection_saturation (cause found)")
	if n := s.last.Notices[0]; !n.Correction || n.NextStep != s.last.State.rule(IdleInTx) {
		t.Errorf("%+v", n)
	}
	s.send(forgotten(50, 330))
	if n := s.last.Notices[0]; !n.CauseFound || n.Correction {
		t.Errorf("the advice is the same as before: %+v", n)
	}
}

func TestSymptomGoesItsOwnWay(t *testing.T) {
	s := play(t)
	s.send(forgotten(50, 50))
	first := s.last.Notices[0].Message
	s.send(connected(94), gauge("pg_longest_idle_in_transaction", 0), gauge("pg_longest_transaction", 0))
	s.tells("the lock is gone, the connections are not", "updated sustained_blocking +connection_saturation")
	if n := s.last.Notices[0]; n.NextStep == s.last.State.rule(IdleInTx) || n.Lead.Active {
		t.Errorf("the next step is that of the ended cause: %+v", n)
	}
	unseen := func(b *telemetry.Batch) {
		connected(94)(b)
		b.Collectors[0].Status = telemetry.StatusDenied
	}
	s.times(20, unseen)
	s.tells("nobody looks at the sessions", "")
	s.times(3, connected(94))
	s.tells("not yet", "")
	s.send(connected(94))
	if got := s.told(); !strings.Contains(got, "new connection_saturation") {
		t.Errorf("five minutes without the cause: %q", got)
	}
	for _, n := range s.last.Notices {
		if n.Action == NoticeNew && (n.Message == first || n.Lead.Role != RoleIndependent) {
			t.Errorf("%+v", n)
		}
	}
	s.send(connected(10))
	s.tells("over", "resolved connection_saturation")
}

func TestStatementBehindALock(t *testing.T) {
	calm := all(query("7", 100, 20), query("8", 100, 20), load("7", "none", 2), load("8", "none", 2))
	s := play(t)
	s.times(40, calm)
	held := func(age float64) change {
		return all(edge(2, 1, age), edge(3, 1, age), backend(1, "active", age, age), waiting(2, "7", age), waiting(3, "7", age), gauge("pg_longest_transaction", age))
	}
	// 7 waits for the lock, 8 got slow by itself.
	bad := all(query("7", 100, 90), query("8", 100, 90), load("7", "Lock", 110), load("7", "none", 5), load("8", "IO", 60))
	s.log = nil
	s.send(held(40), bad)
	s.tells("the lock first", "new sustained_blocking")
	s.send(held(100), bad)
	s.tells("one is explained, the other is not", "new query_regression; updated sustained_blocking +query_regression")
	for _, x := range s.last.Transitions {
		if x.Kind == QueryRegression && (x.Key == "7//true") != (x.Role == RoleSymptom) {
			t.Errorf("%s is %s", x.Key, x.Role)
		}
	}
	// Without load by statement it is not known what a statement waited for.
	s = play(t)
	s.times(40, calm)
	s.times(5, held(200), query("7", 100, 90), query("8", 100, 90))
	for _, in := range s.state.Incidents {
		if in.Kind == QueryRegression {
			t.Errorf("judged without evidence: %+v", in)
		}
	}
}

func TestStatementThatReadsMost(t *testing.T) {
	reads := func(name string, calls int64, mean float64, read, temp int64) change {
		return all(query(name, calls, mean), func(b *telemetry.Batch) {
			q := &b.Queries[len(b.Queries)-1]
			q.SharedRead, q.TempBlocks = read, temp
		})
	}
	blocks := func(read float64) change {
		return all(gauge("pg_blocks_hit", 1e6), gauge("pg_blocks_read", read))
	}
	run := func(share int64, state change) *source {
		s := play(t)
		s.times(40, reads("9", 100, 20, 1000, 0), blocks(20000))
		s.times(15, reads("9", 100, 200, share, 0), blocks(3e5), state)
		return s
	}
	none := func(*telemetry.Batch) {}
	link := func(s *source) *Link { in := s.incident(LowCacheHit); return in.cause() }
	if l := link(run(270000, none)); l == nil || l.Kind != QueryRegression || l.Confidence != High || math.Abs(l.Numbers["usual_blocks_per_call"]-10) > 1e-9 {
		t.Errorf("nine of ten reads: %+v", l)
	}
	if l := link(run(170000, none)); l == nil || l.Confidence != Medium || len(l.Against) == 0 {
		t.Errorf("more than half: %+v", l)
	}
	if l := link(run(100000, none)); l != nil {
		t.Errorf("a third: %+v", l)
	}

	spill := gauge("pg_temp_bytes", 20*60*(1<<20))
	s := play(t)
	s.times(40, reads("9", 100, 20, 0, 0))
	s.times(12, reads("9", 100, 200, 0, 200000), reads("10", 10, 1, 0, 1000), spill)
	if in := s.incident(TempSpill); in.cause() == nil {
		t.Error("the statement that spills is not named")
	}
	s = play(t)
	s.times(40, reads("9", 100, 20, 0, 0))
	s.times(12, reads("9", 100, 200, 0, 200000), spill, func(b *telemetry.Batch) { b.Collectors[1].Status = telemetry.StatusError })
	if in := s.incident(TempSpill); in.cause() != nil {
		t.Errorf("the list of statements was not complete: %+v", in.Links)
	}
}

func TestStateOfAnOlderEngine(t *testing.T) {
	s := play(t)
	s.send(connected(90))
	for i := range s.state.Incidents {
		in := &s.state.Incidents[i]
		in.Message, in.Told, in.Lead, in.Role = "", "", "", ""
	}
	s.send(connected(90))
	s.tells("it was told before", "")
	s.send(connected(97))
	s.tells("worse", "escalated connection_saturation")
	s.send(connected(10))
	s.tells("over", "resolved connection_saturation")
}

// Whatever happens, a step has at most one notice for a message, every open
// incident has a message, and causes do not run in circles.
func TestLinksHoldTogether(t *testing.T) {
	s := play(t)
	alerted := map[string]int{}
	for i := range 400 {
		cs := []change{connected(float64(20 + i*37%80))}
		age := float64(i*61%900) + 1
		for w := range i * 13 % 60 {
			cs = append(cs, edge(100+w, 1+i%3, age), waiting(100+w, fmt.Sprint(w%4), age))
		}
		cs = append(cs, backend(1+i%2, []string{"active", "idle in transaction"}[i/2%2], age, age), gauge("pg_longest_transaction", age), gauge("pg_longest_idle_in_transaction", age*float64(i/2%2)),
			query("1", 100, float64(20+i%7*100)), load("1", "Lock", float64(i%5)), load("1", "none", 2))
		s.send(cs...)
		seen := map[string]bool{}
		for _, n := range s.last.Notices {
			if seen[n.Message] {
				t.Fatalf("step %d: two notices for %s", i, n.Message)
			}
			seen[n.Message] = true
			if n.Action == NoticeNew {
				alerted[n.Message]++
			}
		}
		for _, in := range s.state.Incidents {
			if in.Active && in.Message == "" {
				t.Fatalf("step %d: %s has no message", i, in.Kind)
			}
			at := &in
			for hops := 0; at != nil && at.cause() != nil; hops++ {
				if hops > len(s.state.Incidents) {
					raw, _ := json.Marshal(s.state.Incidents)
					t.Fatalf("step %d: a circle: %s", i, raw)
				}
				next := at.cause().id()
				at = nil
				for _, x := range s.state.Incidents {
					if x.id() == next {
						at = &x
					}
				}
			}
		}
	}
	for m, n := range alerted {
		if n > 1 {
			t.Errorf("%s was announced %d times", m, n)
		}
	}
}

// The connections were told, and then the blocking and the transaction behind it open in
// one step, as after a gap: the transaction joins the message through the blocking.
func TestACauseTwoLinksAwayJoinsTheMessage(t *testing.T) {
	s := play(t)
	s.send(forgotten(50, 20))
	s.tells("the connections alone", "new connection_saturation")
	message := s.last.Notices[0].Message
	s.send(forgotten(50, 400))
	s.tells("the rest at once", "escalated long_idle_transaction +sustained_blocking +connection_saturation +long_transaction (cause found)")
	for _, n := range s.last.Notices {
		if n.Message != message {
			t.Errorf("a second message %s beside %s", n.Message, message)
		}
	}
}

// On a busy server the last look at the locks can run into its time limit. The waiters
// of the looks before it were seen all the same; that nobody waits was not.
func TestALookAtTheLocksThatFailed(t *testing.T) {
	failed := func(b *telemetry.Batch) {
		b.Collectors = []telemetry.CollectorStatus{{Name: "activity", Status: telemetry.StatusError, Reason: "lock graph: statement timeout"}}
	}
	s := play(t)
	s.send(forgotten(50, 50), failed)
	s.tells("seen before the failure", "new sustained_blocking +connection_saturation")
	s.send(forgotten(50, 330), failed)
	s.tells("the cause as well", "escalated long_idle_transaction +sustained_blocking +connection_saturation +long_transaction (cause found)")
	s.send(connected(90), failed)
	if in := s.incident(Blocking); !in.Active || in.cause() == nil || in.cause().UnexplainedSeconds != 0 {
		t.Errorf("nobody was seen waiting, and nobody looked: %+v", in)
	}
}
