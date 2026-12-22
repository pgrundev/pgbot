package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/health"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/monitor"
	"github.com/pgrundev/pgbot/internal/render"
	"github.com/pgrundev/pgbot/internal/report"
)

// One snapshot, three ways in: the analyzers inside inspect, MCP's advise tool
// and `analyze --stdin` give the same findings and the same advice.
func TestIntegration_analyzeParity(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dsn, db := fixtureDB(t, 150000, `CREATE EXTENSION pg_stat_statements`,
		`CREATE TABLE orders (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, customer_id int NOT NULL, note text) WITH (autovacuum_enabled = false)`,
		`INSERT INTO orders (customer_id, note) SELECT g%20000, repeat(md5(g::text),3) FROM generate_series(1,200000) g`,
		`CREATE INDEX orders_note ON orders(md5(note))`, `CREATE INDEX orders_note2 ON orders(md5(note))`,
		`SELECT pg_stat_force_next_flush()`, `ANALYZE orders`, `SELECT pg_stat_statements_reset()`)
	repeat(t, db, 40, `SELECT id FROM orders WHERE customer_id = $1`, func(i int) any { return i })

	c := gatherFixture(t, dsn)
	var snap bytes.Buffer
	if err := render.JSON(&snap, c); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]any{"analyze_schema_version": analysis.SchemaVersion, "snapshot": json.RawMessage(snap.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runCmd(t, newAnalyzeCmd(), string(input), "--stdin")
	var offline analysis.Report
	if err := json.Unmarshal([]byte(must(t, out, err)), &offline); err != nil {
		t.Fatal(err)
	}
	direct := analysis.Analyze(analysis.Evidence{Snapshot: c}, "all")
	if a, b := norm(t, direct.Findings), norm(t, offline.Findings); !reflect.DeepEqual(a, b) {
		t.Errorf("findings differ:\n%v\n%v", a, b)
	}
	if a, b := norm(t, direct.Advice), norm(t, offline.Advice); !reflect.DeepEqual(a, b) || len(offline.Advice) == 0 {
		t.Errorf("advice differs or is empty:\n%v\n%v", a, b)
	}
	// One score: in the document, in the answer to it, and on every surface.
	if c.HealthScore == nil || c.HealthScore.Score == nil || !reflect.DeepEqual(norm(t, c.HealthScore), norm(t, offline.HealthScore)) {
		t.Errorf("scores differ:\n%+v\n%+v", c.HealthScore, offline.HealthScore)
	}
	shown := health.Text(c.HealthScore)
	var text bytes.Buffer
	if err := render.Terminal(&text, c, render.Options{Width: 120}); err != nil || !strings.Contains(text.String(), "Database health: "+shown) {
		t.Errorf("the terminal does not show %s (%v)", shown, err)
	}
	if !strings.Contains(report.Render(c, "test"), ">"+shown+"<") {
		t.Errorf("the HTML report does not show %s", shown)
	}
	if got := monitor.Snapshot(c, nil).ScoreText(); got != shown {
		t.Errorf("monitor has %s, inspect %s", got, shown)
	}
	// What inspect folded in is a subset, with the same ids and wording.
	for _, r := range c.Advice {
		found := false
		for _, a := range offline.Advice {
			found = found || a.ID == r.ID && a.Title == r.Title && a.Severity == r.Severity
		}
		if !found {
			t.Errorf("inspect shows %s (%s), analyze does not", r.ID, r.Title)
		}
	}

	// MCP collects again, so counters move: compare what was recommended.
	args, _ := json.Marshal(map[string]string{"connection_string": dsn, "kind": "vacuum"})
	js, err := adviseTool(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var viaMCP analysis.Report
	if err := json.Unmarshal([]byte(js), &viaMCP); err != nil {
		t.Fatal(err)
	}
	ids := func(r analysis.Report) (out []string) {
		for _, a := range r.Advice {
			if a.Advisor == "vacuum" {
				out = append(out, a.ID)
			}
		}
		return out
	}
	if a, b := ids(viaMCP), ids(offline); !reflect.DeepEqual(a, b) || len(a) == 0 {
		t.Errorf("MCP and analyze disagree: %v %v", a, b)
	}
	if len(viaMCP.Findings) == 0 && len(offline.Findings) > 0 {
		t.Error("MCP lost the findings")
	}
}

// A role that may see little must not make the database look healthy.
func TestIntegration_blindRoleIsNotHealthy(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dsn, db := fixtureDB(t, 150000, `CREATE EXTENSION pg_stat_statements`, `CREATE TABLE t (id bigint PRIMARY KEY)`)
	role := fmt.Sprintf("pgbot_blind_%d", time.Now().UnixNano())
	ctx := context.Background()
	if _, err := db.Exec(ctx, `CREATE ROLE `+role+` LOGIN PASSWORD 'blind'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(ctx, `DROP ROLE `+role) })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "blind")
	h := gatherFixture(t, u.String()).HealthScore
	if h.State == model.HealthHealthy || h.State == model.HealthGood || h.Completeness == model.HealthComplete || len(h.Gaps) == 0 {
		t.Errorf("%+v", h)
	}
}

func norm(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnalyze_refusesWhatItCannotRead(t *testing.T) {
	for name, in := range map[string]string{
		"empty": ``, "not json": `hello`, "no version": `{"snapshot":{}}`,
		"future input":    `{"analyze_schema_version":"2.0.0","snapshot":{"schema_version":"1.7.0"}}`,
		"future snapshot": `{"analyze_schema_version":"1.0.0","snapshot":{"schema_version":"2.0.0"}}`,
		"no snapshot":     `{"analyze_schema_version":"1.0.0"}`,
	} {
		out, err := runCmd(t, newAnalyzeCmd(), in, "--stdin")
		if err == nil || out != "" {
			t.Errorf("%s: accepted (%v) %s", name, err, out)
		}
	}
}

// A client that skipped redaction gets nothing back that it should not have sent.
func TestAnalyze_scrubsAgain(t *testing.T) {
	in := `{"analyze_schema_version":"1.0.0","kind":"all","snapshot":{"schema_version":"` + model.SchemaVersion + `","collected_at":"2026-01-01T00:00:00Z",
		"wait_profile":{"available":true,"samples":400,"by_query":[{"query_id":7,"count":300,"share":0.9,"lock_share":0.9,"sample_text":"SELECT 'dana@example.com'"}]}}}`
	out, err := runCmd(t, newAnalyzeCmd(), in, "--stdin")
	if must(t, out, err); strings.Contains(out, "example.com") || !strings.Contains(out, "wait_lock_contention") {
		t.Errorf("%s", out)
	}
}
