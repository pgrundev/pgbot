package conn

import (
	"strings"
	"testing"
)

// pg_stat_activity keeps track_activity_query_size bytes (1024 by default),
// so text often ends inside a literal. The scrubber must fail closed.
func TestScrubQueryText_truncatedAndEscapedLiteralsNeverLeak(t *testing.T) {
	head := "UPDATE customers SET note = 'x' WHERE id = 1 AND note2 = '"
	long := (head + strings.Repeat("a", 1024-len(head)-30) + " CANARY-TRUNC-LONG patient record of jane")[:1024]
	for _, in := range []string{
		"SELECT * FROM users WHERE note = 'CANARY-TRUNC-CUT diagnosis: diabe",
		long,
		"SELECT * FROM t WHERE note = E'it\\'s CANARY-ESC-NINE here'",
		"DO $fn$ BEGIN RAISE 'x'; CANARY-DOLLAR never closed",
	} {
		out := ScrubQueryText(in)
		for _, leak := range []string{"CANARY", "diabe", "patient"} {
			if strings.Contains(out, leak) {
				t.Errorf("leaked %q: %q -> %q", leak, in[:min(len(in), 60)], out)
			}
		}
	}
	if got := ScrubQueryText("SELECT a FROM t WHERE b = $1 AND c = 'x'"); got != "SELECT a FROM t WHERE b = $1 AND c = '?'" {
		t.Errorf("complete statement changed shape: %q", got)
	}
}

// Server errors quote row values in their own syntax, not as SQL literals.
func TestScrubErrorText_rowValuesNeverLeak(t *testing.T) {
	for _, in := range []string{
		`Key (name)=(Jane CANARY-KEY Doe) already exists.`,
		`Key (customer_id, note)=(42, CANARY-FK text) is not present in table "customers".`,
		`Failing row contains (7, CANARY-ROW secret note, null).`,
		`invalid input syntax for type integer: "CANARY-SYNTAX"`,
		`invalid input value for enum mood: "CANARY-ENUM"`,
	} {
		if out := ScrubErrorText(in); strings.Contains(out, "CANARY") {
			t.Errorf("leaked: %q -> %q", in, out)
		}
	}
	if got := ScrubErrorText(`duplicate key value violates unique constraint "orders_pkey"`); got != `duplicate key value violates unique constraint "orders_pkey"` {
		t.Errorf("constraint name must survive: %q", got)
	}
	if got := ScrubErrorText(`Key (name)=(x) already exists.`); got != `Key (name)=(?) already exists.` {
		t.Errorf("column names must survive: %q", got)
	}
}
