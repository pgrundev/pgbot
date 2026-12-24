package conn

import "testing"

func TestScrubProse(t *testing.T) {
	for in, want := range map[string]string{
		"WHERE status = 'secret'::text and 5 rows":  "WHERE status = '?'::text and 5 rows",
		"it's the users' table, 12.5 ms":            "it's the users' table, 12.5 ms",
		"x = E'abc' or y = ('it''s')":               "x = E'?' or y = ('?')",
		"cut in the middle = 'secr":                 "cut in the middle = '?",
		"SET work_mem = '64MB', autovacuum = 'on'":  "SET work_mem = '64MB', autovacuum = 'on'",
		"body $tag$ secret $tag$ end":               "body " + redactedBody,
		"mail dana@example.com":                     "mail ?",
		"id = '1234'":                               "id = '?'",
		`pg_get_indexdef('"public"."i"'::regclass)`: `pg_get_indexdef('"public"."i"'::regclass)`,
	} {
		if got := ScrubProse(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
		if got := ScrubProse(ScrubProse(in)); got != want {
			t.Errorf("%q: twice gives %q", in, got)
		}
	}
}
