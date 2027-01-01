package conn

import (
	"strings"
	"testing"
)

func TestScrubStatement(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT role, owner FROM users WHERE id = 5":                             "SELECT role, owner FROM users WHERE id = ?",
		"update t set role = $1 where id = $2":                                   "update t set role = $1 where id = $2",
		"SET ROLE secret":                                                        "SET ROLE ?",
		"set local role secret":                                                  "set local role ?",
		"SET SESSION AUTHORIZATION secret":                                       "SET SESSION AUTHORIZATION ?",
		"SET application_name = secret":                                          "SET application_name = ?",
		`SET SESSION application_name TO "Secret app"`:                           "SET SESSION application_name = ?",
		"SET LOCAL app.tenant = secret":                                          "SET LOCAL app.tenant = ?",
		"SET TRANSACTION ISOLATION LEVEL SERIALIZABLE":                           "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE",
		"GRANT SELECT ON t TO secret":                                            "GRANT ?",
		"/* secret */ revoke secret from secret2":                                "/* ? */ revoke ?",
		"CREATE USER secret PASSWORD 'x'":                                        "CREATE USER ?",
		"ALTER ROLE secret SET search_path = secret":                             "ALTER ROLE ?",
		"DROP OWNED BY secret":                                                   "DROP OWNED ?",
		"CREATE POLICY p ON t TO secret USING (true)":                            "CREATE POLICY ?",
		"ALTER TABLE t OWNER TO secret":                                          "ALTER TABLE t OWNER TO ?",
		`CREATE SCHEMA s AUTHORIZATION "Secret"`:                                 "CREATE SCHEMA s AUTHORIZATION ?",
		"CREATE DATABASE d OWNER = secret":                                       "CREATE DATABASE d OWNER = ?",
		"ALTER DATABASE d SET application_name TO secret":                        "ALTER DATABASE d SET application_name = ?",
		"CREATE FUNCTION f() RETURNS int SET search_path = secret AS $$secret$$": "CREATE FUNCTION f() RETURNS int SET search_path = ?",
		"BEGIN; SET LOCAL ROLE secret; SELECT 1":                                 "BEGIN; SET LOCAL ROLE ?; SELECT ?",
	} {
		got := ScrubStatement(in)
		if got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
		if again := ScrubStatement(got); again != got || strings.Contains(strings.ToLower(got), "secret") {
			t.Errorf("not stable or not clean: %s -> %s", got, again)
		}
	}
}
