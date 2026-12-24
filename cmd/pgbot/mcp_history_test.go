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

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/timeline"
)

// askTool calls a tool as the server does and reads its document.
func askTool(t *testing.T, name string, args map[string]any, into any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	for _, tool := range pgbotTools() {
		if tool.Name != name {
			continue
		}
		out, err := tool.Handler(context.Background(), raw)
		if err != nil {
			t.Fatalf("%s %v: %v", name, args, err)
		}
		if len(out) > maxHistoryBytes {
			t.Errorf("%s %v: %d bytes", name, args, len(out))
		}
		if err := json.Unmarshal([]byte(out), into); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		return out
	}
	t.Fatalf("no tool %q", name)
	return ""
}

func TestHistoryTools_overARealFile(t *testing.T) {
	fp := localFiles(t, "zq_marker")

	var in struct {
		Available bool
		Open      int
		Incidents []history.Incident
		LeftOut   []string  `json:"left_out"`
		LastBatch time.Time `json:"last_batch_at"`
	}
	out := askTool(t, "incidents", nil, &in)
	if !in.Available || in.Open < 2 || len(in.Incidents) <= in.Open || in.LeftOut == nil || time.Since(in.LastBatch) > time.Hour {
		t.Fatalf("%d open of %d\n%s", in.Open, len(in.Incidents), out)
	}
	blocked := 0
	for i, x := range in.Incidents {
		if (x.ResolvedAt == nil) != (i < in.Open) {
			t.Errorf("incident %d is not in order", i)
		}
		if x.Kind == incident.Blocking && x.ResolvedAt == nil {
			blocked++
			var links []incident.Link
			if json.Unmarshal(x.Links, &links) != nil || x.Role != incident.RoleSymptom || links[0].Kind != incident.IdleInTx || x.Message == "" || x.NextStep == "" || len(x.Evidence) == 0 {
				t.Errorf("%+v", x)
			}
		}
	}
	if blocked != 1 {
		t.Errorf("%d open blocking incidents", blocked)
	}
	all := len(in.Incidents)
	if askTool(t, "incidents", map[string]any{"open_only": true, "target": fp, "last": "30d"}, &in); len(in.Incidents) != in.Open || in.Open >= all {
		t.Errorf("open only: %d, open %d", len(in.Incidents), in.Open)
	}

	// The numbers are those of `pgbot history`.
	now := time.Now().UTC().Truncate(time.Minute)
	from, to := now.Add(-3*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)
	var got, want map[string]any
	out = askTool(t, "history", map[string]any{"from": from, "to": to}, &got)
	cli, err := history.OpenExisting("")
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close() //nolint:errcheck // read only
	r, err := cli.Report(history.Options{From: now.Add(-3 * time.Hour), To: now, Limit: maxHistoryRows})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(r)
	_ = json.Unmarshal(raw, &want)
	for tool, doc := range map[string]string{"load": "load", "waits": "waits", "queries": "queries", "blocking": "blocking", "metrics": "overview", "coverage": "coverage", "gaps": "gaps", "range": "range"} {
		a, _ := json.Marshal(got[tool])
		b, _ := json.Marshal(want[doc])
		if string(a) != string(b) && !(string(a) == "[]" && string(b) == "null") {
			t.Errorf("%s:\n%s\npgbot history says\n%s", tool, a, b)
		}
	}
	for _, other := range []string{"incidents", "logs", "plans", "host", "overview"} {
		if _, there := got[other]; there {
			t.Errorf("%s is no section of the tool", other)
		}
	}
	if !strings.Contains(out, "UPDATE orders SET status = $1") {
		t.Errorf("no statement text:\n%s", out)
	}
	var one map[string]any
	askTool(t, "history", map[string]any{"section": "blocking", "last": "2m"}, &one)
	if one["blocking"] == nil || one["waits"] != nil || one["load"] != nil {
		t.Errorf("one section: %v", one)
	}
	// Before collection began nothing is known, and it says so.
	var before struct {
		Notes []string
		Load  struct {
			AAS *float64 `json:"average_active_sessions"`
		}
	}
	askTool(t, "history", map[string]any{"from": now.Add(-50 * time.Hour).Format(time.RFC3339), "to": now.Add(-49 * time.Hour).Format(time.RFC3339)}, &before)
	if before.Load.AAS != nil || !strings.Contains(strings.Join(before.Notes, "\n"), "nothing was observed") {
		t.Errorf("%+v", before)
	}

	var fixes struct {
		Fixes []struct {
			outcome.Fix
			ToCome []checkToCome `json:"checks_to_come"`
		}
	}
	askTool(t, "fix_outcome", nil, &fixes)
	if len(fixes.Fixes) != 1 || len(fixes.Fixes[0].ToCome) != 3 || fixes.Fixes[0].ToCome[0].DueAt != nil || fixes.Fixes[0].State != outcome.StateProposed {
		t.Errorf("%+v", fixes)
	}
	for _, name := range []string{"incidents", "history", "fix_outcome"} {
		var v any
		if out := askTool(t, name, map[string]any{"last": "7d"}, &v); strings.Contains(out, "zq_marker") {
			t.Errorf("%s holds a constant", name)
		}
	}
	for name, args := range map[string]string{"incidents": `{"last":7}`, "history": `{"section":"logs"}`, "fix_outcome": `{"fix_id":"fix_2"}`} {
		for _, tool := range historyTools() {
			if tool.Name == name {
				if out, err := tool.Handler(context.Background(), json.RawMessage(args)); err == nil {
					t.Errorf("%s accepted %s: %s", name, args, out)
				}
			}
		}
	}
}

// Nobody collected is not the same as nothing happened.
func TestHistoryTools_sayWhenNothingWasCollected(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	expect := func(why string, args map[string]any) {
		t.Helper()
		for _, name := range []string{"incidents", "history", "fix_outcome"} {
			var v map[string]any
			out := askTool(t, name, args, &v)
			if v["available"] != false || !strings.Contains(fmt.Sprint(v["reason"]), why) || len(v) != 2 {
				t.Errorf("%s: %s", name, out)
			}
		}
	}
	expect("`pgbot monitor run` has not run here", nil)
	if _, err := os.Stat(filepath.Join(dir, "pgbot", "history.db")); err == nil {
		t.Error("reading created a history")
	}
	h, err := history.Open("", history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Close()
	expect("has not stored anything yet", nil)
	localFiles(t, "x")
	expect("has nothing of the target", map[string]any{"target": "nobody"})
}

func TestHistoryTools_areBounded(t *testing.T) {
	long := "SELECT " + strings.Repeat("a, ", 2000) + "'zq_marker'"
	report := func() *history.Report {
		r := &history.Report{Queries: &history.Queries{RemainderMS: 5}, Coverage: history.Coverage{CoveredSeconds: 1}}
		root := &history.BlockNode{Session: history.Session{PID: 1}, LastSeenSQL: long}
		for i := range 400 {
			r.Waits = append(r.Waits, history.WaitRow{Class: "IO", Event: fmt.Sprint(i)})
			r.Overview = append(r.Overview, history.MetricSummary{Name: fmt.Sprint(i)})
			r.Gaps = append(r.Gaps, history.Gap{Reason: "x"})
			w := &history.BlockNode{Session: history.Session{PID: 1000 + i}, LastSeenSQL: long, Waiters: []*history.BlockNode{{Session: history.Session{PID: 9000 + i}}}}
			root.Waiters = append(root.Waiters, w)
		}
		r.Blocking = []history.BlockChain{{Root: root, Waiters: 800}}
		for range maxHistoryRows {
			r.Queries.Top = append(r.Queries.Top, timeline.Query{Text: long})
		}
		return r
	}
	out, err := bounded(func(rows int) (any, error) {
		r := report()
		r.Queries.Top = r.Queries.Top[:rows]
		return answerHistory(r, "", rows), nil
	})
	if err != nil || len(out) > maxHistoryBytes || strings.Contains(out, "zq_marker") {
		t.Fatalf("%v, %d bytes", err, len(out))
	}
	for _, want := range []string{" of 400 wait events", " of 400 metric series", " of 400 gaps", " of the 800 sessions behind backend 1", "statements after the first ", "statement texts longer than"} {
		if !strings.Contains(out, want) {
			t.Errorf("left_out does not say %q", want)
		}
	}
	if _, cut := shortLists(json.RawMessage(`{"edges":[1,2,3],"x":{"y":[1]}}`), 2); cut != 1 {
		t.Errorf("%d entries cut", cut)
	}
}
