package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

// The author of a migration must read in the CI output which object is at fault.
func TestIntegration_lintNamesTheNewObjects(t *testing.T) {
	dsn, db := fixtureDB(t, 140000,
		`CREATE TABLE customers (id bigint PRIMARY KEY)`, `CREATE TABLE orders (id bigint PRIMARY KEY, customer_id bigint)`)
	bin, dir := buildPGBot(t), t.TempDir()
	sql := func(q string) {
		t.Helper()
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	lint := func(wantExit int, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"lint"}, args...)...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "DATABASE_URL="+dsn)
		out, _ := cmd.Output()
		if got := cmd.ProcessState.ExitCode(); got != wantExit {
			t.Errorf("%v: exit %d, want %d\n%s", args, got, wantExit, out)
		}
		return string(out)
	}
	base := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(lint(0, "--format", "json", "--fail-on", "none")), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	check := func(format, out string, want, not []string) {
		t.Helper()
		t.Logf("%s\n%s", format, out)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s does not say %q", format, w)
			}
		}
		for _, n := range not {
			if strings.Contains(out, n) {
				t.Errorf("%s says %q", format, n)
			}
		}
	}

	clean := base("clean.json")
	sql(`ALTER TABLE orders ADD FOREIGN KEY (customer_id) REFERENCES customers`)
	withOrders := base("orders.json")
	exit := exitCode([]model.Finding{{ID: "fk_unindexed", Severity: model.SeverityWarn}}, "warn")
	lint(0, "--fail-on-new", withOrders)
	sql(`CREATE TABLE refunds (id bigint PRIMARY KEY, order_id bigint REFERENCES orders)`)

	const one, two = "1 new foreign key(s) without a supporting index", "2 foreign key(s) without a supporting index"
	for _, format := range []string{"text", "sarif", "junit"} {
		check(format, lint(exit, "--format", format, "--fail-on-new", withOrders), []string{one, "new: public.refunds"}, []string{two, "public.orders", `"cluster"`})
		check(format, lint(exit, "--format", format, "--fail-on-new", clean), []string{two, "new: public.orders (customer_id), public.refunds (order_id)"}, []string{`"cluster"`})
		check(format, lint(exit, "--format", format), []string{two, "public.orders (customer_id), public.refunds (order_id)"}, []string{"new: ", `"cluster"`})
	}
	check("json", lint(exit, "--format", "json", "--fail-on-new", withOrders), []string{two, `"new_objects"`}, []string{one})

	// A second key without an index on a table that already had one.
	sql(`ALTER TABLE orders ADD COLUMN region_id bigint REFERENCES customers`)
	sql(`CREATE INDEX ON refunds (order_id)`)
	check("text", lint(exit, "--fail-on-new", withOrders), []string{one, "new: public.orders (region_id)"}, []string{two})
	// One fixed and one added: the count is the same.
	sql(`CREATE INDEX ON orders (customer_id)`)
	check("text", lint(exit, "--fail-on-new", withOrders), []string{"new: public.orders (region_id)"}, nil)
	// A second narrow identity column, and the size of a redundant index.
	sql(`CREATE TABLE n (a serial, b int)`)
	sql(`INSERT INTO n (b) SELECT generate_series(1, 20000)`)
	sql(`CREATE INDEX n_a ON n (a)`)
	sql(`CREATE INDEX n_ab ON n (a, b)`)
	narrow := base("narrow.json")
	sql(`ALTER TABLE n ADD COLUMN c serial`)
	sql(`CREATE TABLE m (a int, b int)`)
	sql(`CREATE INDEX m_a ON m (a)`)
	sql(`CREATE INDEX m_ab ON m (a, b)`)
	out := lint(exit, "--fail-on-new", narrow, "--format", "junit", "--fail-on", "info")
	check("junit", out, []string{"new: public.n (c)", "new: public.m_a", "Reclaims ≈8.0 KiB."}, []string{"public.n (a)", "public.n_a"})
}
