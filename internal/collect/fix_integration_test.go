package collect_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pggo"
)

// The statements a finding proposes run as they are, for names that need quoting,
// and they solve what the finding reports.
func TestIntegration_fixStatementsRun(t *testing.T) {
	su := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if su == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN (a superuser DSN) to run the fix fixture")
	}
	ro := dsn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := pggo.Connect(ctx, su)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	t.Cleanup(func() { admin.Close() })
	cleanup := func() { _, _ = admin.Exec(context.Background(), `DROP SCHEMA IF EXISTS "pgbot It.fix" CASCADE`) }
	cleanup()
	t.Cleanup(cleanup)
	if _, err := admin.SimpleQuery(ctx, `
		CREATE SCHEMA "pgbot It.fix";
		SET search_path = "pgbot It.fix";
		CREATE TABLE p (x bigint, y bigint, PRIMARY KEY (x, y));
		CREATE TABLE "Child, one" ("a, b" bigint, "say ""hi""" bigint, v int, FOREIGN KEY ("a, b", "say ""hi""") REFERENCES p);
		INSERT INTO "Child, one" (v) SELECT g % 100 FROM generate_series(1, 20000) g;
		CREATE TABLE parts (k int, x bigint, y bigint, FOREIGN KEY (x, y) REFERENCES p) PARTITION BY LIST (k);
		CREATE TABLE parts_1 PARTITION OF parts FOR VALUES IN (1)`); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if _, err := admin.Exec(ctx, `CREATE UNIQUE INDEX CONCURRENTLY "Bad.idx" ON "pgbot It.fix"."Child, one" (v)`); err == nil {
		t.Fatal("expected the unique build to fail on duplicates")
	}

	target, err := conn.Connect(ctx, ro)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer target.Close()
	const schema = `"pgbot It.fix"`
	proposed := func() (sql []string, parent bool) {
		c, err := collect.Run(ctx, target, collect.Options{Interval: 200 * time.Millisecond, ASHHz: 0})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		for _, fk := range c.Indexes.UnindexedFKs {
			parent = parent || fk.Table == "parts" && fk.Partitioned
		}
		for _, f := range findings.Compute(c) {
			if f.Fix == nil {
				continue
			}
			for _, s := range strings.Split(f.Fix.SQL, "\n") {
				if strings.Contains(s, schema) {
					sql = append(sql, s)
				}
			}
			if f.ID == "index_invalid" && f.Fix.Risk != model.RiskMedium {
				t.Errorf("risk of a drop: %q", f.Fix.Risk)
			}
		}
		slices.Sort(sql)
		return sql, parent
	}
	sql, parent := proposed()
	want := []string{
		`CREATE INDEX CONCURRENTLY "Child, one_a, b_say ""hi_idx" ON "pgbot It.fix"."Child, one" ("a, b", "say ""hi""");`,
		`CREATE INDEX CONCURRENTLY parts_1_x_y_idx ON "pgbot It.fix".parts_1 (x, y);`,
		`DROP INDEX CONCURRENTLY "pgbot It.fix"."Bad.idx";`,
	}
	if !slices.Equal(sql, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(sql, "\n"), strings.Join(want, "\n"))
	}
	if !parent {
		t.Error("the partitioned table is not marked as one")
	}
	for _, s := range sql {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if left, _ := proposed(); len(left) != 0 {
		t.Errorf("still proposed after running them: %v", left)
	}
}
