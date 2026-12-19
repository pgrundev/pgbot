package collect_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pggo"
)

// PGBot's own statements (marked "/* pgbot:" after the first keyword, by this
// engine or by the macOS collector) never reach the top-queries list the
// slowdown and temp-writer findings are built from; an application's do.
func TestIntegration_topQueriesSkipPGBotStatements(t *testing.T) {
	d := dsn(t)
	su := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if su == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN: the test resets pg_stat_statements so its statements rank")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c, err := pggo.Connect(ctx, su)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer c.Close()
	if _, err := c.Exec(ctx, "SELECT pg_stat_statements_reset()"); err != nil {
		t.Skipf("can't reset pg_stat_statements: %v", err)
	}
	// PGBot's statements get by far the most execution time, so only the filter keeps them out.
	for i := 0; i < 40; i++ {
		for _, q := range []string{
			"SELECT /* pgbot:collector */ count(*) FROM pg_proc WHERE proname <> 'x_own_check'",
			conn.Tag("SELECT count(*) FROM pg_attribute WHERE attname <> 'x_own_check'"),
			"SELECT count(*) FROM pg_type WHERE typname <> 'x_app_check'",
		} {
			if _, err := c.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	target, err := conn.Connect(ctx, d)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer target.Close()
	if !target.Caps.HasStatStatements {
		t.Skip("pg_stat_statements is not installed")
	}
	got, err := collect.Run(ctx, target, collect.Options{Interval: 200 * time.Millisecond, ASHHz: 0})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got.Queries == nil {
		t.Fatal("queries section missing")
	}
	sawApp := false
	for _, q := range got.Queries.Top {
		// Literals are normalized away ($1): tell the statements apart by the catalog each reads.
		if strings.Contains(q.Query, "/* pgbot:") || strings.Contains(q.Query, "pg_proc") || strings.Contains(q.Query, "pg_attribute") {
			t.Errorf("PGBot's own statement ranked as the application's: %q", q.Query)
		}
		sawApp = sawApp || strings.Contains(q.Query, "FROM pg_type")
	}
	if !sawApp {
		t.Errorf("the application's statement is missing from %d top queries", len(got.Queries.Top))
	}
}
