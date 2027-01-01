package conn

import (
	"context"
	"os"
	"testing"

	"github.com/pgrundev/pggo"
)

// Self-exclusion drops every one of pgbot's own pool backends by PID, and every
// OTHER PGBot (the macOS app's collector, another pgbot run) by its exact
// application_name — so one PGBot never reports another's monitoring as load.
// Exact names only: an application merely named like pgbot ('pgbot-worker')
// stays visible. (A session that takes the exact name 'pgbot' is hidden — the
// accepted cost, documented on otherPGBots.) The test checks specific PIDs, so
// it is immune to any other activity on the database (e.g. CI's write load).
func TestIntegration_excludeSelf_ownPIDsAndOtherPGBots(t *testing.T) {
	d := os.Getenv("PGBOT_TEST_DSN")
	if d == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	ctx := context.Background()
	target, err := Connect(ctx, d)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer target.Close()

	target.Warm(ctx) // register every one of our own backend PIDs up front
	own := target.self.list()
	if len(own) == 0 {
		t.Fatal("pool warmed but no own PIDs were captured")
	}

	session := func(app string) uint32 {
		cfg, err := pggo.ParseConfig(d)
		if err != nil {
			t.Fatalf("parse dsn: %v", err)
		}
		cfg.RuntimeParams["application_name"] = app
		c, err := pggo.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connect as %q: %v", app, err)
		}
		t.Cleanup(func() { c.Close() })
		var pid uint32
		if err := c.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatalf("pid: %v", err)
		}
		return pid
	}
	otherPGBot := session("PGBot for Mac (collector)")
	cli := session("pgbot")
	lookalike := session("pgbot-worker")

	// Run the exact predicate the collectors use.
	sql := target.ExcludeSelf("SELECT pid FROM pg_stat_activity WHERE pid <> pg_backend_pid()")
	rows, err := target.Pool.Query(ctx, sql)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	visible := map[uint32]bool{}
	for rows.Next() {
		var pid uint32
		if err := rows.Scan(&pid); err != nil {
			t.Fatal(err)
		}
		visible[pid] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if visible[otherPGBot] || visible[cli] {
		t.Errorf("other PGBot sessions must be excluded (app %d visible=%v, cli %d visible=%v)", otherPGBot, visible[otherPGBot], cli, visible[cli])
	}
	if !visible[lookalike] {
		t.Errorf("an application merely named like pgbot (pid %d) must stay visible", lookalike)
	}
	for _, p := range own {
		if visible[p] {
			t.Errorf("pgbot's own backend pid %d must be excluded", p)
		}
	}
}
