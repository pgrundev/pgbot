package advisor

import (
	"slices"
	"testing"
)

func TestConstantCalls(t *testing.T) {
	for q, want := range map[string]bool{ // is f named?
		`SELECT * FROM t WHERE id = f()`:                true,
		`SELECT * FROM t WHERE id = f(5)`:               true,
		`SELECT * FROM t WHERE id = s.F ( 'x' )`:        true,
		`SELECT * FROM t WHERE id = s."f"(5)`:           true,
		`SELECT * FROM t WHERE id = f/* ( */(5)`:        true,
		"SELECT * FROM t WHERE id = f -- x\n(5)":        true,
		`SELECT * FROM t WHERE id = f(now())`:           true,
		`SELECT * FROM t WHERE id = f(null)`:            true,
		`SELECT * FROM t WHERE id = f(CURRENT_DATE)`:    true,
		`SELECT * FROM t WHERE id = f(coalesce(1, $1))`: true,
		`SELECT * FROM t WHERE id = f(n => 5)`:          true,
		`SELECT * FROM t WHERE id = f($1 + f(5))`:       true,
		`SELECT '"' || f(5) || '"'`:                     true,
		`SELECT * FROM t WHERE id = f($1)`:              false,
		`SELECT * FROM t WHERE id = f($1::int, 5)`:      false,
		`SELECT * FROM t WHERE f(t.id, 5) = 1`:          false,
		`SELECT f FROM f WHERE f.f = 5`:                 false,
	} {
		names, ok := constantCalls(q)
		if !ok || slices.Contains(names, "f") != want {
			t.Errorf("%s: %v %v, want %v", q, names, ok, want)
		}
	}
	for _, q := range []string{`SELECT U&"\0066"(5)`, `SELECT "a""b"(5)`} {
		if _, ok := constantCalls(q); ok {
			t.Errorf("%s: read a name it cannot spell", q)
		}
	}
}
