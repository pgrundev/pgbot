package conn

import (
	"strings"
	"testing"
)

func TestScrubQueryText_setValues(t *testing.T) {
	for in, want := range map[string]string{
		`SET my.token TO "CANARY"`:                                                  `SET my.token TO ?`,
		`SET my.token = CANARY`:                                                     `SET my.token = ?`,
		`set session my.token=CANARY; SELECT a FROM t`:                              `set session my.token= ?; SELECT a FROM t`,
		`BEGIN; SET LOCAL "my"."token" TO "CAN;ARY", CANARY; COMMIT`:                `BEGIN; SET LOCAL "my"."token" TO ?; COMMIT`,
		`/* app */ SET /* x */ my . token -- why` + "\n" + ` TO CANARY`:             `/* ? */ SET /* ? */ my . token -- ?` + "\n" + ` TO ?`,
		`SET my.token TO "CANARY cut short`:                                         `SET my.token TO ?`,
		`SET my.token TO "CAN""ARY"`:                                                `SET my.token TO ?`,
		`SET my.token TO 'x', CANARY`:                                               `SET my.token TO ?`,
		`SET my.token TO U&"CANARY"`:                                                `SET my.token TO ?`,
		`SET TIME ZONE CANARY`:                                                      `SET TIME ZONE ?`,
		`ALTER ROLE app IN DATABASE d SET my.token TO "CANARY"`:                     `ALTER ROLE app IN DATABASE d SET my.token TO ?`,
		`ALTER DATABASE d SET my.token = CANARY`:                                    `ALTER DATABASE d SET my.token = ?`,
		`ALTER SYSTEM SET my.token = CANARY`:                                        `ALTER SYSTEM SET my.token = ?`,
		`CREATE OR REPLACE FUNCTION f() RETURNS int SET my.token = CANARY AS $$x$$`: `CREATE OR REPLACE FUNCTION f() RETURNS int SET my.token = ?`,
		// Nothing to hide, or no setting at all: unchanged.
		`SET my.token TO 'CANARY'`:                     `SET my.token TO '?'`,
		`SET my.token TO $1`:                           `SET my.token TO $1`,
		`SET my.token TO DEFAULT`:                      `SET my.token TO DEFAULT`,
		`SET ROLE app`:                                 `SET ROLE app`,
		`SET TRANSACTION ISOLATION LEVEL SERIALIZABLE`: `SET TRANSACTION ISOLATION LEVEL SERIALIZABLE`,
		`UPDATE t SET a = b, "c" = d WHERE e = $1`:     `UPDATE t SET a = b, "c" = d WHERE e = $1`,
		`INSERT INTO t VALUES ($1) ON CONFLICT DO UPDATE SET a = excluded.a`: `INSERT INTO t VALUES ($1) ON CONFLICT DO UPDATE SET a = excluded.a`,
		`ALTER TABLE t SET SCHEMA s`:                                         `ALTER TABLE t SET SCHEMA s`,
		`ALTER FUNCTION f(int) SET my.token FROM CURRENT`:                    `ALTER FUNCTION f(int) SET my.token FROM CURRENT`,
		`ALTER DATABASE d SET TABLESPACE ts`:                                 `ALTER DATABASE d SET TABLESPACE ts`,
	} {
		got := ScrubQueryText(in)
		if got != want {
			t.Errorf("%s\n got  %s\n want %s", in, got, want)
		}
		if again := ScrubQueryText(got); again != got {
			t.Errorf("twice: %s, then %s", got, again)
		}
	}
}

// The server log quotes statements, and values of settings in its own words.
func TestScrubErrorText_setValues(t *testing.T) {
	for _, in := range []string{
		`statement: SET my.token TO "CANARY"`,
		`duration: 0.123 ms  statement: SET my.token = CANARY`,
		`execute <unnamed>: SET my.token = CANARY`,
		`duration: 0.123 ms  parse s1: SET my.token = CANARY`,
		`SQL statement "SET my.token TO "CANARY""`,
		`AUDIT: SESSION,1,1,MISC,SET,,,SET my.token TO CANARY,<not logged>`,
		`AUDIT: SESSION,1,1,MISC,SET,,,"SET my.token TO ""CANARY""",<not logged>`,
		`invalid value for parameter "TimeZone": "CANARY"`,
		`parameter "my.token" changed to "CANARY"`,
		`parameter "my.token" cannot be changed to "CANARY"`,
	} {
		if got := ScrubErrorText(in); strings.Contains(got, "CANARY") {
			t.Errorf("%s\n leaves %s", in, got)
		} else if !strings.Contains(got, "my.token") && !strings.Contains(got, "TimeZone") {
			t.Errorf("the name is gone: %s", got)
		}
	}
}
