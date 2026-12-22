package conn

import (
	"strings"
	"testing"
)

// Every form was produced by a PostgreSQL 17 server.
func TestScrubErrorText_rowValuesNeverLeak(t *testing.T) {
	for in, want := range map[string]string{
		`Key (name)=(Jane CANARY Doe) already exists.`:                                                            `Key (name)=(?) already exists.`,
		`Key (name)=(CANARY) already exists. CANARY) already exists.`:                                             `Key (name)=(?) already exists.`,
		`Key (lower(name))=(canary) already exists.`:                                                              `Key (lower(name))=(?) already exists.`,
		`Key (name)=(CANARY) is duplicated.`:                                                                      `Key (name)=(?) is duplicated.`,
		`Key (customer, note)=(x, CANARY) is not present in table "customers".`:                                   `Key (customer, note)=(?) is not present in table "customers".`,
		`Key (r)=([CANARY,b)) conflicts with existing key (r)=([CANARY,c)).`:                                      `Key (r)=(?) conflicts with existing key (r)=(?).`,
		`Key (name)=(CANARY cut sho`:                                                                              `Key (name)=(?)`,
		"Failing row contains (a, CANARY note, null).\nINSERT INTO t VALUES ($1, $2)":                             "Failing row contains (?).\nINSERT INTO t VALUES ($1, $2)",
		`Failing row contains (CANARY). CANARY).`:                                                                 `Failing row contains (?).`,
		`Failing row contains (CANARY cut sho`:                                                                    `Failing row contains (?).`,
		`Partition key of the failing row contains (k) = (CANARY).`:                                               `Partition key of the failing row contains (k) = (?).`,
		`invalid input syntax for type integer: "CANARY"`:                                                         `invalid input syntax for type integer: "?"`,
		`invalid input syntax for type integer: "CANARY" at character 8`:                                          `invalid input syntax for type integer: "?" at character ?`,
		"invalid input syntax for type integer: \"CANARY \"quoted\nCANARY\"":                                      `invalid input syntax for type integer: "?"`,
		`invalid input syntax for type integer: "CANARY cut sho`:                                                  `invalid input syntax for type integer: "?"`,
		`invalid input value for enum mood: "CANARY"`:                                                             `invalid input value for enum mood: "?"`,
		`malformed array literal: "{CANARY"`:                                                                      `malformed array literal: "?"`,
		`date/time field value out of range: "CANARY"`:                                                            `date/time field value out of range: "?"`,
		`value "CANARY" is out of range for type integer`:                                                         `value "?" is out of range for type integer`,
		`invalid value "CANARY" for "YYYY"`:                                                                       `invalid value "?" for "YYYY"`,
		`time zone "CANARY" not recognized`:                                                                       `time zone "?" not recognized`,
		"Token \"CANARY\" is invalid.\nJSON data, line 1: {\"a\": CANARY...\nSELECT 1":                            "Token \"?\" is invalid.\nJSON data, line ?: ?\nSELECT ?",
		`Expected ":", but found "CANARY".`:                                                                       `Expected ":", but found "?".`,
		`COPY cust, line 1, column n: "CANARY"`:                                                                   `COPY cust, line ?, column n: "?"`,
		"COPY cust, line 12: \"CANARY\tCANARY\"\nCOPY cust FROM STDIN;":                                           "COPY cust, line ?: \"?\"\nCOPY cust FROM STDIN;",
		"SQL statement \"SELECT \"a\" FROM t WHERE b = 'CANARY'\"\nPL/pgSQL function g() line 1 at SQL statement": "SQL statement \"SELECT \"a\" FROM t WHERE b = '?'\"\nPL/pgSQL function g() line ? at SQL statement",
		`SQL statement "INSERT INTO cust VALUES ('CANARY cut`:                                                     `SQL statement "INSERT INTO cust VALUES ('?…"`,
		`PL/pgSQL assignment "x := 'CANARY'"`:                                                                     `PL/pgSQL assignment "x := '?'"`,
		`SQL statement "INSERT INTO cust VALUES ('CANARY', $1)"`:                                                  `SQL statement "INSERT INTO cust VALUES ('?', $1)"`,
	} {
		got := ScrubErrorText(in)
		if got != want || strings.Contains(strings.ToUpper(got), "CANARY") {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
		if again := ScrubErrorText(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
	for _, in := range []string{
		`duplicate key value violates unique constraint "orders_pkey"`,
		`relation "orders" does not exist`,
		`column "total" of relation "orders" does not exist`,
		`null value in column "name" of relation "cust" violates not-null constraint`,
		`permission denied for table orders`,
	} {
		if got := ScrubErrorText(in); got != in {
			t.Errorf("a name must survive: %q -> %q", in, got)
		}
	}
}
