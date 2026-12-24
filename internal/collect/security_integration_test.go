package collect_test

import (
	"context"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/health"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pggo"
)

// The four security findings against real grants, in a database of its own: first
// without the roles anon and authenticated, then with them, then for a role that may
// not read pg_policy.
func TestIntegration_security(t *testing.T) {
	su := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if su == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN (a superuser DSN) to run the security fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	const db, login, group = "pgbot_it_security", "pgbot_it_sec_ro", "pgbot_it_sec_group"
	admin, err := pggo.Connect(ctx, su)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	t.Cleanup(func() { admin.Close() })
	var taken int64
	if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_roles WHERE rolname IN ('anon', 'authenticated')").Scan(&taken); err != nil {
		t.Fatal(err)
	}
	if taken > 0 {
		t.Skip("the server has a role anon or authenticated; this test creates and drops them")
	}
	exec := func(c *pggo.Conn, sql string) {
		t.Helper()
		if _, err := c.SimpleQuery(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cleanup := func() {
		for _, s := range []string{"DROP DATABASE IF EXISTS " + db + " WITH (FORCE)", "DROP ROLE IF EXISTS anon", "DROP ROLE IF EXISTS authenticated", "DROP ROLE IF EXISTS " + login, "DROP ROLE IF EXISTS " + group} {
			if _, err := admin.Exec(context.Background(), s); err != nil {
				t.Logf("cleanup: %s: %v", s, err)
			}
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	exec(admin, "CREATE DATABASE "+db)
	exec(admin, "CREATE ROLE "+login+" LOGIN PASSWORD 'pw' IN ROLE pg_monitor")

	u, err := url.Parse(su)
	if err != nil {
		t.Skip("the DSN is not a URL")
	}
	u.Path = "/" + db
	own, err := pggo.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { own.Close() })
	u.User = url.UserPassword(login, "pw")

	exec(own, `
		CREATE SCHEMA app; CREATE SCHEMA hidden;
		CREATE TABLE app.anon_reads (id int, v int);
		CREATE TABLE app.anon_inserts_column (id int, v int);
		CREATE TABLE app.by_public (id int);
		CREATE TABLE app.by_group (id int);
		CREATE TABLE app.no_grant (id int);
		CREATE TABLE app.only_references (id int PRIMARY KEY);
		CREATE TABLE app.of_extension (id int);
		CREATE TABLE app.protected (id int);
		CREATE TABLE app.locked (id int);
		CREATE TABLE app.locked_forced (id int);
		CREATE TABLE app.parent (id int) PARTITION BY RANGE (id);
		CREATE TABLE app.part PARTITION OF app.parent FOR VALUES FROM (0) TO (10);
		CREATE TABLE hidden.no_usage (id int);
		ALTER TABLE app.protected ENABLE ROW LEVEL SECURITY;
		CREATE POLICY p ON app.protected USING (true);
		ALTER TABLE app.locked ENABLE ROW LEVEL SECURITY;
		ALTER TABLE app.locked_forced ENABLE ROW LEVEL SECURITY;
		ALTER TABLE app.locked_forced FORCE ROW LEVEL SECURITY;
		ALTER TABLE app.parent ENABLE ROW LEVEL SECURITY;
		CREATE POLICY p ON app.parent USING (true);
		CREATE VIEW app.plain AS SELECT * FROM app.protected;
		CREATE VIEW app.not_granted AS SELECT * FROM app.protected;
		CREATE MATERIALIZED VIEW app.stored AS SELECT * FROM app.protected;
		CREATE FUNCTION app.loose(int, text) RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
		CREATE FUNCTION app.private() RETURNS int LANGUAGE sql SECURITY DEFINER SET work_mem = '1MB' AS 'SELECT 1';
		REVOKE EXECUTE ON FUNCTION app.private() FROM PUBLIC;
		CREATE FUNCTION app.fixed() RETURNS int LANGUAGE sql SECURITY DEFINER SET search_path = app, pg_temp AS 'SELECT 1';
		CREATE FUNCTION app.empty_path() RETURNS int LANGUAGE sql SECURITY DEFINER SET search_path = '' AS 'SELECT 1';
		CREATE FUNCTION app.of_invoker() RETURNS int LANGUAGE sql AS 'SELECT 1';
		CREATE FUNCTION app.ext_definer() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
		CREATE PROCEDURE app.proc() LANGUAGE sql SECURITY DEFINER AS 'SELECT 1';
		ALTER EXTENSION plpgsql ADD TABLE app.of_extension;
		ALTER EXTENSION plpgsql ADD FUNCTION app.ext_definer()`)

	run := func(schemaOnly bool) *model.Context {
		t.Helper()
		target, err := conn.Connect(ctx, u.String())
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer target.Close()
		c, err := collect.Run(ctx, target, collect.Options{Interval: 200 * time.Millisecond, SchemaOnly: schemaOnly})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if schemaOnly {
			c.Profile = "schema"
		}
		c.Findings = findings.Compute(c)
		return c
	}
	of := func(c *model.Context, id string) *model.Finding {
		for i := range c.Findings {
			if c.Findings[i].ID == id {
				return &c.Findings[i]
			}
		}
		return nil
	}
	three := []string{"table_exposed_without_rls", "rls_without_policy", "view_bypasses_rls"}
	security := func(c *model.Context) model.CategoryScore {
		cats := health.Compute(c).Categories
		return cats[slices.IndexFunc(cats, func(s model.CategoryScore) bool { return s.Category == model.CategorySecurity })]
	}
	definers := []string{"app.loose(integer, text)", "app.proc()", "app.private()"}

	// Without the roles.
	c := run(false)
	if c.Security == nil || c.Security.Exactness != model.ExactnessScraped || len(c.Security.APIRoles) != 0 {
		t.Fatalf("%+v", c.Security)
	}
	for _, id := range three {
		if c.Security.Checked(id) || of(c, id) != nil {
			t.Errorf("%s must be not applicable: %+v", id, c.Security.Checks)
		}
	}
	if f := of(c, "security_definer_search_path"); f == nil || !slices.Equal(f.Objects, definers) || !strings.Contains(f.Evidence[0], "every role") || strings.Contains(f.Evidence[2], "every role") {
		t.Errorf("definer functions: %+v", f)
	}

	// With them.
	exec(admin, "CREATE ROLE anon NOLOGIN; CREATE ROLE "+group+" NOLOGIN; CREATE ROLE authenticated NOLOGIN IN ROLE "+group)
	exec(own, `
		GRANT USAGE ON SCHEMA app TO anon, authenticated;
		GRANT SELECT ON app.anon_reads, app.protected, app.locked, app.of_extension, app.parent, app.part TO anon;
		GRANT INSERT (v) ON app.anon_inserts_column TO anon;
		GRANT SELECT ON app.by_public TO PUBLIC;
		GRANT UPDATE, DELETE ON app.by_group TO `+group+`;
		GRANT REFERENCES ON app.only_references TO anon;
		GRANT ALL ON hidden.no_usage TO anon;
		GRANT SELECT ON app.plain, app.stored TO anon`)
	c = run(false)
	f := of(c, "table_exposed_without_rls")
	if f == nil || f.Severity != model.SeverityCritical || !slices.Equal(f.Objects, []string{"app.anon_inserts_column", "app.anon_reads", "app.by_group", "app.by_public", "app.part"}) {
		t.Fatalf("exposed tables: %+v", f)
	}
	for i, want := range []string{"anon: INSERT", "anon: SELECT", "authenticated: UPDATE, DELETE", "anon: SELECT; authenticated: SELECT", "anon: SELECT"} {
		if !strings.HasSuffix(f.Evidence[i], "— "+want) {
			t.Errorf("%q, want %q", f.Evidence[i], want)
		}
	}
	if f := of(c, "rls_without_policy"); f == nil || !slices.Equal(f.Objects, []string{"app.locked", "app.locked_forced"}) || !strings.Contains(f.Evidence[1], "forced") {
		t.Errorf("no policy: %+v", f)
	}
	f = of(c, "view_bypasses_rls")
	if c.Server.VersionNum >= 150000 {
		if f == nil || !slices.Equal(f.Objects, []string{"app.plain", "app.stored"}) {
			t.Errorf("views: %+v", f)
		}
		exec(own, "ALTER VIEW app.plain SET (security_invoker = on)")
		if f := of(run(true), "view_bypasses_rls"); f == nil || !slices.Equal(f.Objects, []string{"app.stored"}) {
			t.Errorf("security_invoker = on clears a view: %+v", f)
		}
	} else if f != nil || c.Security.Checked("view_bypasses_rls") {
		t.Errorf("not applicable before 15: %+v", f)
	}
	// Only the catalog is needed, so the schema check says the same.
	if lint := run(true); !reflect.DeepEqual(lint.Security.Exposed, c.Security.Exposed) || security(lint).Score == nil {
		t.Errorf("schema profile: %+v", lint.Security)
	}

	// Taking the privilege away and protecting the table both clear it.
	exec(own, "REVOKE INSERT (v) ON app.anon_inserts_column FROM anon; ALTER TABLE app.part ENABLE ROW LEVEL SECURITY")
	if f := of(run(true), "table_exposed_without_rls"); f == nil || f.Severity != model.SeverityWarn || len(f.Objects) != 3 {
		t.Errorf("after the change: %+v", f)
	}

	// A refused read is unknown, not clean.
	exec(own, "REVOKE SELECT ON pg_policy FROM PUBLIC")
	c = run(false)
	if c.Security.Exactness != model.ExactnessUnavailable || !strings.Contains(c.Security.Reason, "permission denied") {
		t.Fatalf("%+v", c.Security)
	}
	if s := security(c); s.Score != nil || s.State != model.HealthUnknown {
		t.Errorf("the category must be unknown: %+v", s)
	}
}
