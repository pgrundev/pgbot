package pglog

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/telemetry"
)

func scan(t *testing.T, f Format, o Options, data string, chunk int) ([]Record, Counts) {
	t.Helper()
	s, err := NewScanner(f, o, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	var out []Record
	for len(data) > 0 {
		n := min(chunk, len(data))
		out = append(out, s.Feed([]byte(data[:n]))...)
		data = data[n:]
	}
	return append(out, s.Flush(true)...), s.Counts
}

const stderrLog = `2026-03-01 10:00:00.000 UTC [10] user=app,db=app_a,app=web ERROR:  duplicate key value violates unique constraint "users_email_key"
2026-03-01 10:00:00.000 UTC [10] user=app,db=app_a,app=web DETAIL:  Key (email)=(canary@example.com) already exists.
2026-03-01 10:00:00.000 UTC [10] user=app,db=app_a,app=web STATEMENT:  INSERT INTO users
	VALUES ('canary-a',
	2026-03-01 LOG:  still the literal')
2026-03-01 10:00:01.000 UTC [11] user=app,db=app_b,app=web LOG:  duration: 900.5 ms  statement: SELECT 'canary-b' FROM neighbour
2026-03-01 10:00:02.000 UTC [12] user=,db=,app= LOG:  checkpoint complete: wrote 4142 buffers (25.3%); 0 WAL file(s) added, 0 removed, 2 recycled; write=0.034 s, sync=0.120 s, total=0.163 s; sync files=33
2026-03-01 10:00:03.000 UTC [13] user=app,db=app_a,app=web LOG:  duration: 441.380 ms  plan:
	{
	  "Query Text": "select * from users where email = 'canary-a'",
	  "Plan": {
	    "Node Type": "Seq Scan",
	    "Relation Name": "users",
	    "Startup Cost": 0.00, "Total Cost": 10.00, "Plan Rows": 1, "Plan Width": 4,
	    "Filter": "(email = 'canary-a'::text)"
	  }
	}
`

func TestScannerAnyChunkBoundary(t *testing.T) {
	want, wc := scan(t, FormatStderr, Options{}, stderrLog, len(stderrLog))
	if len(want) != 4 || !strings.Contains(want[0].Statement, "still the literal") {
		t.Fatalf("records: %+v", want)
	}
	if want[0].Database != "app_a" || want[0].App != "web" || want[0].PID != 10 || want[2].Database != "" {
		t.Errorf("prefix fields: %+v", want)
	}
	for _, n := range []int{1, 2, 7, 64} {
		got, gc := scan(t, FormatStderr, Options{LinePrefix: "%m [%p] user=%u,db=%d,app=%a "}, stderrLog, n)
		if fmt.Sprint(got) != fmt.Sprint(want) || gc != wc {
			t.Errorf("chunks of %d with the exact prefix differ:\n%+v\n%+v", n, got, want)
		}
	}
}

func TestIngestScopesAndSanitizes(t *testing.T) {
	recs, _ := scan(t, FormatStderr, Options{}, stderrLog, 100)
	run := func(g *Ingest) (evs []telemetry.LogEvent, plans []telemetry.PlanRecord) {
		for _, r := range recs {
			ev, p, ok := g.Add(r)
			if ok {
				evs = append(evs, ev)
			}
			if p != nil {
				plans = append(plans, *p)
			}
		}
		return evs, plans
	}
	g := &Ingest{Database: "app_a"}
	evs, plans := run(g)
	if len(evs) != 2 || len(plans) != 1 || g.Left.OtherDatabase != 1 || g.Left.Cluster != 1 {
		t.Fatalf("events %+v, plans %d, left %+v", evs, len(plans), g.Left)
	}
	if evs[1].Category != CategoryPlan || evs[1].PlanID != plans[0].PlanID || plans[0].Linkage != "none" || *plans[0].DurationMS != 441.38 {
		t.Errorf("plan event %+v, plan %+v", evs[1], plans[0])
	}
	if s := fmt.Sprintf("%+v %+v %s", evs, plans, plans[0].Plan); strings.Contains(s, "canary") || strings.Contains(s, "neighbour") {
		t.Errorf("a literal survived: %s", s)
	}
	all, _ := run(&Ingest{Database: "app_a", Cluster: true})
	if len(all) != 3 || all[1].Scope != ScopeCluster || all[1].Category != CategoryCheckpoint || all[1].Values["buffers"] != 4142 {
		t.Errorf("with cluster events: %+v", all)
	}
	again, _ := run(&Ingest{Database: "app_a"})
	if again[0].EventID != evs[0].EventID || evs[0].EventID == evs[1].EventID {
		t.Error("event ids must be stable and distinct")
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct{ sev, state, msg, category, summary string }{
		{"ERROR", "23505", `duplicate key value violates unique constraint "k"`, CategoryError, "unique violation on k: SELECT '?'"},
		{"ERROR", "42601", `syntax error at or near "secret"`, CategoryError, "syntax error"},
		{"FATAL", "28P01", `password authentication failed for user "secret"`, CategoryAuth, "connection refused: wrong password"},
		{"ERROR", "40P01", "deadlock detected", CategoryDeadlock, "deadlock detected: SELECT '?'"},
		{"ERROR", "57014", "canceling statement due to statement timeout", CategoryCancel, "statement canceled (statement timeout): SELECT '?'"},
		{"FATAL", "57P01", "terminating connection due to administrator command", CategoryDisconnect, "session ended by an administrator: SELECT '?'"},
		{"ERROR", "P0001", "secret raised by a function", CategoryError, "PL/pgSQL error"},
		{"LOG", "", "process 9 still waiting for ShareLock on transaction 5 after 1000.054 ms", CategoryLockWait, "still waiting for ShareLock after 1000 ms, held by process 68: SELECT '?'"},
		{"LOG", "", `temporary file: path "base/x", size 8699904`, CategoryTempFile, "temporary file of 8.3 MB: SELECT '?'"},
		{"LOG", "", `automatic vacuum of table "app.public.t": index scans: 0`, CategoryAutovacuum, "automatic vacuum of public.t"},
		{"LOG", "", "checkpoint complete: wrote 4142 buffers (25.3%); 0 WAL file(s) added; write=0.034 s, sync=0.120 s, total=0.163 s", CategoryCheckpoint, "checkpoint complete: 4142 buffers written in 0.2 s"},
		// PostgreSQL 19 names the reasons first.
		{"LOG", "", "checkpoint complete: fast force wait: wrote 158 buffers (1.0%), wrote 1 SLRU buffers; write=0.004 s, sync=0.037 s, total=0.057 s", CategoryCheckpoint, "checkpoint complete: 158 buffers written in 0.1 s"},
		{"LOG", "", "restartpoint complete: end-of-recovery fast: wrote 7 buffers (0.0%)", CategoryCheckpoint, "restartpoint complete: 7 buffers written"},
		{"LOG", "", "disconnection: session time: 1:00:02.981 user=secret database=app", CategoryDisconnect, "session ended after 3603 s"},
		{"LOG", "", "unexpected EOF on client connection with an open transaction", CategoryDisconnect, "client connection lost with an open transaction"},
		{"LOG", "", "server process (PID 12) was terminated by signal 9: Killed", CategoryRecovery, "a server process was terminated by signal 9"},
		{"LOG", "", "database system was not properly shut down; automatic recovery in progress", CategoryRecovery, "automatic crash recovery"},
		{"LOG", "", "extension says secret", CategoryUnknown, "unrecognized LOG record"},
		{"LOG", "", "duration: 12.5 ms  bind s1/portal: select 'secret'", CategorySlowStatement, "statement took 12 ms: select '?'"},
	} {
		g := &Ingest{Database: "app"}
		ev, _, ok := g.Add(Record{Time: time.Unix(1, 0), Severity: c.sev, SQLState: c.state, Message: c.msg, Database: "app",
			Statement: "SELECT 'secret'", Detail: "Process holding the lock: 68. Wait queue: 9."})
		if strings.HasPrefix(c.msg, "duration") {
			c.summary, ev.Summary = strings.Replace(c.summary, "12 ms", "", 1), strings.NewReplacer("12 ms", "", "13 ms", "").Replace(ev.Summary)
		}
		if !ok || ev.Category != c.category || ev.Summary != c.summary {
			t.Errorf("%s: %s %q, want %s %q", c.msg, ev.Category, ev.Summary, c.category, c.summary)
		}
	}
	// Text of a syntax error cannot be scrubbed: the stray quote inverts it.
	g := &Ingest{Database: "app"}
	ev, _, _ := g.Add(Record{Time: time.Unix(1, 0), Severity: "ERROR", SQLState: "42601", Database: "app", Statement: "select 'it's secret'"})
	if strings.Contains(ev.Summary, "secret") {
		t.Errorf("leaked: %q", ev.Summary)
	}
}

func TestScannerBadInput(t *testing.T) {
	line := func(sec int, msg string) string {
		return fmt.Sprintf(`{"timestamp":"2026-03-01 10:00:%02d.000 UTC","error_severity":"LOG","message":"%s","dbname":"a"}`+"\n", sec, msg)
	}
	data := line(1, "ok") + "{torn\n" + strings.Replace(line(2, "x"), "UTC", "XYZT", 1) + line(3, "bad \xff byte") +
		line(4, strings.Repeat("x", MaxRecordBytes)) + line(5, "after")
	recs, c := scan(t, FormatJSON, Options{}, data, 4096)
	if len(recs) != 3 || recs[2].Message != "after" || c != (Counts{Records: 3, Malformed: 1, Oversized: 1, BadTime: 1, BadEncoding: 1}) {
		t.Errorf("%d records, %+v", len(recs), c)
	}
	// An endless quoted CSV field gives up and finds the next record.
	row := `2026-03-01 10:00:01.000 UTC,"app","a",1,"h",s.1,1,"x",2026-03-01 09:00:00 UTC,1/1,0,LOG,00000,"m",,,,,,,,,"web","client backend",,7` + "\n"
	recs, c = scan(t, FormatCSV, Options{}, row+`2026-03-01 10:00:01.000 UTC,"`+strings.Repeat("y\n", MaxRecordBytes)+row, 4096)
	if len(recs) != 1 && len(recs) != 2 || c.Oversized != 1 || recs[0].QueryID != "7" || recs[0].Session != "s.1" {
		t.Errorf("csv: %d records, %+v", len(recs), c)
	}
}

func TestTimeZones(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	for _, c := range []struct {
		in   string
		zone *time.Location
		want string
	}{
		{"2026-07-01 12:00:00.5 CEST", berlin, "2026-07-01T10:00:00.5Z"},
		{"2026-01-01 12:00:00 CET", berlin, "2026-01-01T11:00:00Z"},
		{"2026-07-01 12:00:00 CEST", nil, ""},
		{"2026-07-01 12:00:00 +0530", nil, "2026-07-01T06:30:00Z"},
		{"2026-07-01 12:00:00 -03", nil, "2026-07-01T15:00:00Z"},
		{"1700000000.250", nil, "2023-11-14T22:13:20.25Z"},
		{"yesterday noon", nil, ""},
	} {
		s := &Scanner{zone: c.zone}
		got, ok := s.time(c.in)
		if ok != (c.want != "") || ok && got.Format(time.RFC3339Nano) != c.want {
			t.Errorf("%q: %v %v, want %q", c.in, got, ok, c.want)
		}
	}
}

func TestTailRotationTruncationResume(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "postgresql.log")
	n := 0
	write := func(flag int, count int) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		for range count {
			n++
			fmt.Fprintf(f, "2026-03-01 10:00:00.%03d UTC [1] LOG:  record %d\n\tsecond line\n", n%1000, n)
		}
		f.Close()
	}
	var tail *Tail
	var got []string
	read := func() {
		t.Helper()
		for range 3 { // the last one is complete once the file stays quiet
			rs, _, err := tail.Read(ctx, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs {
				got = append(got, strings.TrimSuffix(strings.TrimPrefix(r.Message, "record "), "\nsecond line"))
			}
		}
	}
	expect := func(step, want string) {
		t.Helper()
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s: read %q, want %q", step, s, want)
		}
		got = nil
	}
	write(os.O_APPEND, 2)
	tail, _ = NewTail(Local{path}, Options{}, "", false)
	read()
	expect("a first start skips the past", "")
	write(os.O_APPEND, 2)
	read()
	expect("growth", "3 4")

	// Records before and after a rename, read by a restarted process.
	write(os.O_APPEND, 1)
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	write(os.O_APPEND, 1)
	tail, _ = NewTail(Local{path}, Options{}, tail.Cursor(), false)
	read()
	expect("rotation across a restart", "5 6")

	write(os.O_TRUNC, 1)
	read()
	expect("truncation in place", "7")
	if _, lost := tail.Counts(); lost != 1 {
		t.Errorf("lost = %d", lost)
	}

	// A record that is still open is read again after a restart, once.
	write(os.O_APPEND, 1)
	if rs, _, _ := tail.Read(ctx, 1<<20); len(rs) != 0 {
		t.Errorf("an open record was returned: %+v", rs)
	}
	tail, _ = NewTail(Local{path}, Options{}, tail.Cursor(), false)
	read()
	expect("restart with an open record", "8")
}
