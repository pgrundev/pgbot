package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// collectedMinute writes one minute of history with one statement in it.
func collectedMinute(t *testing.T, h *history.Store, target telemetry.Target, at time.Time, ms float64) {
	t.Helper()
	if err := h.Write(context.Background(), sampler.Envelope{Batch: &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion,
		BatchID: fmt.Sprint("b", at.Unix()), CollectorID: "c", Epoch: "e", Target: target, Mode: "eco", Start: at, End: at.Add(time.Minute),
		Coverage: telemetry.Coverage{WallSeconds: 60, CoveredSeconds: 60, Polls: 6},
		Queries:  []telemetry.QueryDelta{{QueryID: "4711", TopLevel: true, Text: "SELECT ? FROM orders", Calls: 100, TotalMS: ms, Rows: 100}},
		Metrics:  []telemetry.Metric{{Name: "pg_statement_calls", Kind: "delta", Unit: "calls", At: at, IntervalSeconds: 60, Value: 100}},
	}}); err != nil {
		t.Fatal(err)
	}
}

func gatherWith(t *testing.T, dsn string, f inspectFlags) *model.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f.interval, f.timeout = 500*time.Millisecond, 50*time.Second
	c, _, err := gather(ctx, dsn, f)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A collected regression reaches advise and inspect, with its source, the plans
// around it and a command that works; --no-store reads none of it.
func TestIntegration_monitorHistoryFeedsTheQueryAdvisor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dsn, _ := fixtureDB(t, 140000, `CREATE EXTENSION pg_stat_statements`)
	target := telemetry.Target{Fingerprint: gatherFixture(t, dsn).Fingerprint, Database: "fixture"}

	h, err := history.Open("", history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	begin := time.Now().UTC().Truncate(time.Minute).Add(-80 * time.Minute)
	for i := range 80 {
		ms := 100.0
		if i >= 65 {
			ms = 2000
		}
		collectedMinute(t, h, target, begin.Add(time.Duration(i)*time.Minute), ms)
	}
	var records []telemetry.PlanRecord
	for i, node := range []string{"Index Scan", "Seq Scan"} {
		d, err := plan.Import([]byte(`[{"Plan":{"Node Type":"`+node+`","Relation Name":"orders","Total Cost":10,"Plan Rows":1}}]`),
			plan.ImportOptions{ObservedAt: begin.Add(time.Duration(60+10*i) * time.Minute), QueryID: "4711"})
		if err != nil {
			t.Fatal(err)
		}
		r, err := d.Record()
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	if _, _, err := h.ImportLogs(target, nil, records); err != nil {
		t.Fatal(err)
	}
	h.Close()

	advise := func(noStore bool) *analysis.Report {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		r, err := adviseKind(ctx, dsn, adviseFlags{timeout: time.Minute, deep: deepFlags{kind: "query", since: 15 * time.Minute, noStore: noStore}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := advise(false)
	if r.Comparison.Source != analysis.SourceHistory || len(r.Advice) == 0 || r.Advice[0].QueryID != "4711" || r.Advice[0].Rule != "query.slower_per_call" {
		t.Fatalf("%+v\n%s", r.Comparison, listed(r))
	}
	if b := r.Comparison.Baseline; b.From.Before(begin) || !b.To.Equal(begin.Add(65*time.Minute)) {
		t.Errorf("baseline %+v, the change was at %s", b, begin.Add(65*time.Minute))
	}
	cmd := r.Advice[0].Command
	if want := "pgbot plan diff " + records[0].PlanID + " " + records[1].PlanID; cmd != want {
		t.Fatalf("command %q, want %q", cmd, want)
	}
	out, err := runCmd(t, newPlanCmd(), "", strings.Fields(cmd)[2:]...)
	if must(t, out, err); !strings.Contains(out, "structure changed") {
		t.Errorf("the printed command says: %s", out)
	}

	c := gatherWith(t, dsn, inspectFlags{})
	if q := c.QueryComparison; q == nil || q.Source != analysis.SourceHistory {
		t.Errorf("inspect compared %+v", c.QueryComparison)
	}
	found := false
	for _, a := range c.Advice {
		found = found || a.QueryID == "4711"
	}
	if !found {
		t.Errorf("inspect misses the regression: %+v", c.Advice)
	}

	// Without the store there is no history either, and nothing is created.
	if r := advise(true); r.Comparison.Source != "" || len(r.Advice) != 0 {
		t.Errorf("--no-store used history: %+v", r.Comparison)
	}
	if c := gatherWith(t, dsn, inspectFlags{noStore: true}); c.QueryComparison != nil {
		t.Errorf("inspect --no-store used history: %+v", c.QueryComparison)
	}
	empty := t.TempDir()
	t.Setenv("XDG_STATE_HOME", empty)
	advise(true)
	gatherWith(t, dsn, inspectFlags{noStore: true})
	if es, _ := os.ReadDir(empty); len(es) != 0 {
		t.Errorf("--no-store left files: %v", es)
	}
	advise(false)
	if _, err := os.Stat(filepath.Join(empty, "pgbot", "history.db")); !os.IsNotExist(err) {
		t.Error("advise created a history file")
	}
}

// The history is preferred, but not when it slept through a period that stored
// runs can speak for.
func TestReadHistoryWindows_choosesTheSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	now := time.Now().UTC().Truncate(time.Minute)
	stored := &analysis.WindowPair{Source: analysis.SourceInspects,
		Baseline: &analysis.QueryWindow{From: now.Add(-2 * time.Hour), To: now.Add(-time.Hour)},
		Current:  &analysis.QueryWindow{From: now.Add(-time.Hour), To: now}}
	c := &model.Context{Fingerprint: "f1", CollectedAt: now}
	if got := readHistoryWindows(path, c, 15*time.Minute, stored); got.windows != stored || got.note != "" {
		t.Errorf("without a history: %+v", got)
	}
	h, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i += 3 { // two minutes of three were missed
		collectedMinute(t, h, telemetry.Target{Fingerprint: "f1"}, now.Add(time.Duration(i-60)*time.Minute), 1)
	}
	h.Close()
	if got := readHistoryWindows(path, c, 15*time.Minute, stored); got.windows != stored || !strings.Contains(got.note, "less than half") {
		t.Errorf("mostly blind history: %+v", got)
	}
	got := readHistoryWindows(path, c, 15*time.Minute, &analysis.WindowPair{Unavailable: "no earlier run"})
	if got.windows.Source != analysis.SourceHistory {
		t.Fatalf("the only evidence there is was dropped: %+v", got)
	}
	cmpr := analysis.CompareQueries(got.windows, nil)
	if cov := *cmpr.Current.Coverage; cov > 0.4 || len(cmpr.Weak) < 2 {
		t.Errorf("coverage %v, weak %v", cov, cmpr.Weak)
	}
}

// Another program's tests can compare the advice on their store with ours over the
// same batches: PGBOT_RECORD_HISTORY is a history file, PGBOT_RECORD_SNAPSHOT an
// inspection of its database, PGBOT_RECORD_ANALYSIS the document to write.
func TestRecordAnalysis(t *testing.T) {
	file, snapshot, out := os.Getenv("PGBOT_RECORD_HISTORY"), os.Getenv("PGBOT_RECORD_SNAPSHOT"), os.Getenv("PGBOT_RECORD_ANALYSIS")
	if file == "" || snapshot == "" || out == "" {
		t.Skip("PGBOT_RECORD_HISTORY, PGBOT_RECORD_SNAPSHOT and PGBOT_RECORD_ANALYSIS name no files")
	}
	raw, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	c := new(model.Context)
	if err := json.Unmarshal(raw, c); err != nil {
		t.Fatal(err)
	}
	got := readHistoryWindows(file, c, 0, nil)
	if got.note != "" {
		t.Log(got.note)
	}
	doc, err := json.Marshal(analysis.AnalyzeInput(&analysis.Input{Snapshot: c}, analysis.Evidence{Windows: got.windows, Plans: got.plans}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, doc, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestShellArg(t *testing.T) {
	for in, want := range map[string]string{"/tmp/a-b.db": "/tmp/a-b.db", "/tmp/my dir/x": "'/tmp/my dir/x'", "it's": `'it'\''s'`} {
		if got := shellArg(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}
