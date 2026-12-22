package conn

import (
	"strings"
	"testing"
)

// A quote inside an identifier, a string or a dollar-quoted text must not shift
// what is taken for a literal: the secret would then be what is left over.
func TestScrubQueryText_quotesInsideOtherQuotes(t *testing.T) {
	for _, q := range []string{
		`SELECT "a'b", 'secret'`,
		`SELECT "it's" FROM t WHERE x = 'secret' AND y = 'z'`,
		`SELECT '$$', $$it's secret$$`,
		`SELECT $a$ it's $b$ secret $a$, 'x'`,
		`SELECT '$x$', 'secret' || '$y$ secret'`,
		`SELECT "$$", 'secret', $$secret$$`,
		`SELECT E'\'', 'secret', "x"`,
		`SELECT 'a\'b secret', 'q'`, // standard_conforming_strings = off
		`SELECT 'a' /* it's */, 'secret'`,
		`SELECT 1 -- it's` + "\n" + `, 'secret'`,
		`SELECT $t$ cut short: secret`,
		`SELECT "a'b", 'cut short: secret`,
	} {
		got := ScrubQueryText(q)
		if strings.Contains(got, "secret") {
			t.Errorf("%s\n leaves %s", q, got)
		}
		if again := ScrubQueryText(got); strings.Contains(again, "secret") {
			t.Errorf("twice: %s", again)
		}
	}
	for q, want := range map[string]string{
		`SELECT 1e10, 1_500_000, 0xDEADBEEF, 0b101, 1.5e-3, t1.c2 FROM t1`: `SELECT ?, ?, ?, ?, ?, t1.c2 FROM t1`,
		`SELECT "it's" FROM t WHERE a LIKE 'x' ESCAPE '\' AND b = $1`:      `SELECT "it's" FROM t WHERE a LIKE '?' ESCAPE '?' AND b = $1`,
		`SELECT "a''b", x$$y FROM t`:                                       `SELECT "a''b", x$$y FROM t`,
	} {
		if got := ScrubQueryText(q); got != want {
			t.Errorf("%s\n got  %s\n want %s", q, got, want)
		}
	}
}
