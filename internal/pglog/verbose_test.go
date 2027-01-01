package pglog

import "testing"

// log_error_verbosity = verbose writes the SQLSTATE in front of the message in
// plain text logs. Without reading it every record is of unknown kind.
func TestStderrVerbose(t *testing.T) {
	const log = "2026-03-01 10:00:00.000 UTC [7] ERROR:  23505: duplicate key value violates unique constraint \"k\"\n" +
		"2026-03-01 10:00:00.000 UTC [7] LOCATION:  _bt_check_unique, nbtinsert.c:666\n" +
		"2026-03-01 10:00:01.000 UTC [7] LOG:  00000: duration: 12.5 ms  statement: select 1\n" +
		"2026-03-01 10:00:02.000 UTC [7] ERROR:  ORDER: raised by an application\n"
	for _, o := range []Options{{}, {LinePrefix: "%m [%p] "}} {
		recs, _ := scan(t, FormatStderr, o, log, len(log))
		if len(recs) != 3 {
			t.Fatalf("%d records", len(recs))
		}
		for i, want := range [][2]string{
			{"23505", `duplicate key value violates unique constraint "k"`},
			{"", "duration: 12.5 ms  statement: select 1"},
			{"", "ORDER: raised by an application"},
		} {
			if recs[i].SQLState != want[0] || recs[i].Message != want[1] {
				t.Errorf("prefix %q: got %q %q, want %q", o.LinePrefix, recs[i].SQLState, recs[i].Message, want)
			}
		}
	}
}
