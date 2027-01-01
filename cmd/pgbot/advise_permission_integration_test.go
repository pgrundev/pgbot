package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/advice"
)

// The least-privilege role pgbot recommends has pg_monitor and nothing else. It
// cannot plan a query on an application table. That used to be dropped silently
// and reported as "a good sign".
func TestIntegration_adviseSaysWhatItMayNotPlan(t *testing.T) {
	dsn, admin := fixtureDB(t, 160000,
		`CREATE EXTENSION pg_stat_statements`, `CREATE EXTENSION hypopg`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL,
			total_cents int NOT NULL, created_at timestamptz NOT NULL, note text)`,
		`INSERT INTO orders (customer_id, total_cents, created_at, note)
			SELECT 1+g%20000, g%5000, timestamptz '2026-01-01' + g * interval '40 seconds', repeat(md5(g::text), 3)
			FROM generate_series(1,200000) g`,
		`CREATE TABLE open_to_all (id int)`, `INSERT INTO open_to_all SELECT generate_series(1,20000)`, `GRANT SELECT ON open_to_all TO PUBLIC`,
		`SELECT pg_stat_force_next_flush()`, `ANALYZE orders`, `ANALYZE open_to_all`, `SELECT pg_stat_statements_reset()`)
	role := restrictedRole(t, admin)
	if _, err := admin.Exec(context.Background(), "GRANT pg_monitor TO "+role); err != nil {
		t.Fatal(err)
	}
	// The denied query costs the most, so it is planned first; the allowed one
	// after it proves that the failure did not abort the transaction.
	repeat(t, admin, 40, `SELECT id, total_cents, created_at FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT 20`, func(i int) any { return i + 1 })
	repeat(t, admin, 2, `SELECT count(*) FROM open_to_all`, nil)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "pw")

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newAdviseCmd()
		cmd.SetOut(&out)
		cmd.SetArgs(append(args, u.String()))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	text := strings.Join(strings.Fields(run("--no-color")), " ") // undo line wrapping
	if strings.Contains(text, "good sign") || strings.Contains(text, "✓") {
		t.Errorf("false all-clear:\n%s", text)
	}
	for _, want := range []string{"1 of 2", "permission denied", "42501", "table orders", "SELECT on", "read their rows", "--kind index"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "pg_read_all_data") {
		t.Errorf("a blanket read grant must not be the suggestion:\n%s", text)
	}

	type notPlanned struct {
		NotPlanned struct {
			Queries          int     `json:"queries"`
			PermissionDenied int     `json:"permission_denied"`
			TimePct          float64 `json:"select_time_pct"`
		} `json:"not_planned"`
		Planned int `json:"planned"`
	}
	mcpArgs, _ := json.Marshal(map[string]string{"connection_string": u.String()})
	mcpOut, err := suggestIndexesTool(context.Background(), mcpArgs)
	if err != nil {
		t.Fatal(err)
	}
	for name, js := range map[string]string{"--json": run("--json"), "MCP": mcpOut} {
		var got notPlanned
		if err := json.Unmarshal([]byte(js), &got); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, js)
		}
		if got.NotPlanned.Queries != 1 || got.NotPlanned.PermissionDenied != 1 || got.NotPlanned.TimePct < 50 || got.Planned != 1 {
			t.Errorf("%s: %+v\n%s", name, got, js)
		}
	}

	// The no-grant path still finds the index, says what it rests on, and why the
	// planner did not check it.
	r := adviseFixture(t, u.String(), "index", "")
	a := ptrAdvice(r, "index.missing", "public.orders(customer_id")
	if a == nil {
		t.Fatalf("no workload advice:\n%s", listed(r))
	}
	if a.Basis != advice.BasisWorkload || !strings.Contains(strings.Join(a.Limitations, "\n"), "permission denied") {
		t.Errorf("basis %s, limitations %q", a.Basis, a.Limitations)
	}
	blind := false
	for _, n := range r.NotChecked {
		blind = blind || strings.Contains(n.Missing, "permission denied for table orders")
	}
	if !blind {
		t.Errorf("the gap is not among the blind spots: %+v", r.NotChecked)
	}
}
