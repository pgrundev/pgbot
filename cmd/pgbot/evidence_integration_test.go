package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pggo"
)

func gatherFixture(t *testing.T, dsn string) *model.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, _, err := gather(ctx, dsn, inspectFlags{interval: 500 * time.Millisecond, noStore: true, timeout: 50 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A real three-session chain: A holds the row, B waits for A, C waits for B's
// table lock. Only A is a root, and the finding names it.
func TestIntegration_blockingRoots(t *testing.T) {
	dsn, a := fixtureDB(t, 0, `CREATE TABLE acct(id int primary key, v int)`, `INSERT INTO acct VALUES (1,0),(2,0)`)
	ctx := context.Background()
	exec := func(c *pggo.Conn, sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	connect := func() *pggo.Conn {
		t.Helper()
		c, err := pggo.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	b, c := connect(), connect()
	var rootPID int
	if err := a.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&rootPID); err != nil {
		t.Fatal(err)
	}
	exec(a, "BEGIN")
	exec(a, "UPDATE acct SET v = 1 WHERE id = 1")
	exec(b, "BEGIN")
	exec(b, "UPDATE acct SET v = 1 WHERE id = 2")
	done := make(chan error, 2)
	go func() { _, err := b.Exec(ctx, "UPDATE acct SET v = 2 WHERE id = 1"); done <- err }()
	go func() { _, err := c.Exec(ctx, "UPDATE acct SET v = 3 WHERE id = 2"); done <- err }()
	time.Sleep(700 * time.Millisecond)

	got := gatherFixture(t, dsn)
	exec(a, "COMMIT")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	exec(b, "COMMIT")
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if got.Locks.BlockedCount != 2 || len(got.Locks.Roots) != 1 {
		t.Fatalf("want 2 blocked and 1 root, got %+v", got.Locks)
	}
	if r := got.Locks.Roots[0]; r.PID != rootPID || r.Blocks != 1 || r.State != "idle in transaction" || r.OtherDB {
		t.Errorf("root = %+v, want pid %d", r, rootPID)
	}
	for _, f := range got.Findings {
		if f.ID == "blocking_chains" && !strings.Contains(strings.Join(f.Evidence, "\n"), "held by pid") {
			t.Errorf("the finding must name the root blocker: %v", f.Evidence)
		}
	}
}

// A role with nothing but CONNECT must see gaps reported as gaps, not as zeros.
func TestIntegration_restrictedRoleSaysWhatIsMissing(t *testing.T) {
	dsn, admin := fixtureDB(t, 0, `CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE t AS SELECT generate_series(1,1000) id`, `SELECT count(*) FROM t`)
	role := restrictedRole(t, admin)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "pw")
	c := gatherFixture(t, u.String())
	if c.Queries.PgssHidden == 0 {
		t.Errorf("hidden pg_stat_statements entries must be counted, got %+v", c.Queries)
	}
	if c.Limits.ConnectionsUnclassified == 0 || c.Limits.ConnectionsUsed < c.Limits.ConnectionsUnclassified {
		t.Errorf("the admin session is invisible by type but still uses a slot: %+v", c.Limits)
	}
}

// restrictedRole creates a login role with no grants, owned by this test.
func restrictedRole(t *testing.T, admin *pggo.Conn) string {
	t.Helper()
	role := fmt.Sprintf("pgbot_restricted_%d", time.Now().UnixNano())
	if _, err := admin.Exec(context.Background(), "CREATE ROLE "+role+" LOGIN PASSWORD 'pw'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP ROLE "+role); err != nil {
			t.Errorf("remove owned role: %v", err)
		}
	})
	return role
}
