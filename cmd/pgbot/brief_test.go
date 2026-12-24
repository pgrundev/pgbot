package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/evaluate"
	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/reviewprompt"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/store"
	"github.com/pgrundev/pgbot/internal/watch"
)

const customerPlan = `[{"Plan":{"Node Type":"Seq Scan","Relation Name":"orders","Filter":"(customer_id = 42)","Total Cost":412000,"Plan Rows":12,"Actual Rows":12,"Actual Loops":1,"Actual Total Time":41.5,"Actual Startup Time":1,"Rows Removed by Filter":19999988},"Execution Time":42.1}]`

func scenarioPlan(js, query string, at time.Time) *plan.Document {
	d, err := plan.Import([]byte(js), plan.ImportOptions{ObservedAt: at, Source: plan.SourceAutoExplain, VersionNum: 170002, QueryID: query})
	if err != nil {
		panic(err)
	}
	return d
}

func briefScenarios() []scenario {
	answer := func(list []scenario, name string, into any) {
		i := slices.IndexFunc(list, func(s scenario) bool { return s.Name == name })
		r := evaluate.Do(list[i].Request, "test")
		raw, err := json.Marshal(r.Result)
		if err != nil || r.Error != nil || json.Unmarshal(raw, into) != nil {
			panic(name)
		}
	}
	// Incidents as the kind incidents returns them.
	var step struct{ Transitions []reviewprompt.Incident }
	answer(incidentScenarios(), "forgotten_transaction_is_the_cause", &step)
	of := func(kind string) *reviewprompt.Incident {
		return &step.Transitions[slices.IndexFunc(step.Transitions, func(x reviewprompt.Incident) bool { return x.Kind == kind })]
	}
	lost := step.Transitions
	answer(incidentScenarios(), "index_dropped", &step)
	regressed := of(incident.QueryRegression)
	step.Transitions = lost
	update := []outcome.Statement{{QueryID: "1002", Text: "UPDATE orders SET status = $1 WHERE id = $2"}}

	c := healthySnapshot()
	c.Tables.Top[0].SeqScans, c.Tables.Top[0].IndexScans = 90_000, 2_000
	c.NotChecked = []model.Unchecked{{Area: "replication", Missing: "positions are hidden", Next: "GRANT pg_monitor"}}
	all := findings.Compute(c)
	f := &all[slices.IndexFunc(all, func(f model.Finding) bool { return f.ID == "seq_scan_heavy" })]
	captured, err := json.Marshal(scenarioPlan(customerPlan, "2002", scenarioTime.Add(-10*time.Minute)))
	if err != nil {
		panic(err)
	}
	fix := outcome.Fix{ID: "fix_00000000000a", Kind: outcome.CreateIndex, Object: "public.orders.orders_customer_id_idx", Table: "public.orders", QueryIDs: []string{"2002"}, State: outcome.StateConfirmed,
		AppliedAt: &scenarioTime, AppliedSource: outcome.SourceCI}
	var judged outcome.Report
	answer(fixScenarios(), "fix_confirmed", &judged)

	return []scenario{
		evaluation("brief_incident_with_cause", "Two sessions could not work because a transaction was left open. The brief keeps what was measured apart from the cause that was concluded, and names what nobody gave it: a plan.", "brief",
			reviewprompt.Input{Incident: of(incident.Blocking), Related: []reviewprompt.Incident{*of(incident.IdleInTx)}, Snapshot: healthySnapshot(), Statements: update},
			[]string{"subject:incident:sustained_blocking", "cause:long_idle_transaction:high", "statement:1002", "index:orders_pkey", "confirm:1002", "unknown:the plan"}, false),
		evaluation("brief_incident_with_lost_index", "A statement got slower when its index was dropped. The brief names the change, and lists the indexes that are left on that table.", "brief",
			reviewprompt.Input{Incident: regressed, Snapshot: healthySnapshot(), Statements: []outcome.Statement{{QueryID: "2002", Text: "SELECT * FROM orders WHERE customer_id = $1"}}},
			[]string{"subject:incident:query_regression", "cause:schema.index_dropped:high", "statement:2002", "index:orders_pkey", "confirm:2002", "unknown:the plan"}, false),
		evaluation("brief_finding_with_fix", "A table read from end to end, with the captured plan, the indexes there are, and a fix that was confirmed after an hour.", "brief",
			reviewprompt.Input{Finding: f, Snapshot: c, Statements: []outcome.Statement{{QueryID: "2002", Text: "SELECT * FROM orders WHERE customer_id = $1"}}, Plan: captured, Fix: &fix, Outcomes: []outcome.Report{judged}},
			[]string{"subject:finding:seq_scan_heavy", "statement:2002", "plan:executed", "index:orders_pkey", "confirm:2002", "check:1h:confirmed", "check:24h:"}, false),
		evaluation("brief_little_known", "An incident as the state keeps it, and nothing else: every gap is named.", "brief",
			map[string]any{"incident": incident.Incident{Kind: incident.Saturation, Active: true, Severity: "warn", Episode: 1, Title: "Connections near the limit", OpenedAt: scenarioTime, Observed: ptr(0.86), Peak: ptr(0.9), Expected: ptr(0.85), Role: incident.RoleIndependent}},
			[]string{"subject:incident:connection_saturation", "unknown:the cause", "unknown:the recorded evidence", "unknown:the existing indexes", "unknown:the database and its version", "unknown:how the fix can be confirmed in production"}, false),
	}
}

func briefFacts(t *testing.T, result []byte) (out []string) {
	var b reviewprompt.Brief
	if err := json.Unmarshal(result, &b); err != nil {
		t.Fatal(err)
	}
	out = append(out, "subject:"+b.Subject.Type+":"+b.Subject.ID)
	for _, c := range b.Inferred.Causes {
		out = append(out, "cause:"+c.Kind+":"+c.Confidence)
	}
	for _, s := range b.Statements {
		out = append(out, "statement:"+s.QueryID)
	}
	if b.Plan != nil {
		out = append(out, "plan:"+b.Plan.Mode)
	}
	for _, ix := range b.Indexes {
		out = append(out, "index:"+ix.Name)
	}
	if b.Confirmation != nil {
		out = append(out, "confirm:"+strings.Join(b.Confirmation.QueryIDs, ","))
	}
	if b.Fix != nil {
		for _, c := range b.Fix.Checks {
			out = append(out, "check:"+c.Check+":"+c.Verdict)
		}
	}
	for _, u := range b.Unknown {
		what, _, _ := strings.Cut(u, ":")
		out = append(out, "unknown:"+strings.Split(what, " of the incident")[0])
	}
	return out
}

// localFiles are a baseline store and a history as `pgbot monitor run` leaves them, in
// the default place: an open blocking incident, an open regression of statement 1002,
// its text, a plan and a fix. mark is a constant in every text that can hold one.
func localFiles(t *testing.T, mark string) (fingerprint string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("DATABASE_URL", "")
	batches := recordBatches()
	shift := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute).Sub(batches[len(batches)-1].End)
	h, err := history.Open("", history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	w := &watch.Watcher{History: h, Logf: t.Logf}
	for i, b := range batches {
		b.Start, b.End, b.SentAt = b.Start.Add(shift), b.End.Add(shift), b.SentAt.Add(shift)
		b.Snapshot = nil
		for j := range b.Metrics {
			b.Metrics[j].At = b.Metrics[j].At.Add(shift)
		}
		for j := range b.Blocking {
			b.Blocking[j].At = b.Blocking[j].At.Add(shift)
		}
		for j := range b.Sessions {
			b.Sessions[j].At = b.Sessions[j].At.Add(shift)
		}
		if i == 0 {
			b.Queries[1].Text = "UPDATE orders SET status = $1 WHERE id = $2"
			d := scenarioPlan(strings.ReplaceAll(customerPlan, "customer_id = 42", "status = '"+mark+"'"), "1002", b.End)
			rec, err := d.Record()
			if err != nil {
				t.Fatal(err)
			}
			b.Plans = append(b.Plans, rec)
		}
		fingerprint = b.Target.Fingerprint
		if i == len(batches)-1 { // the blocking at the end has a cause
			x := &b.Sessions[0]
			x.State, x.XactSeconds, x.QuerySeconds = "idle in transaction", 400, 390
			for j := range b.Metrics {
				if v, ok := map[string]float64{"pg_longest_idle_in_transaction": 390, "pg_longest_transaction": 400}[b.Metrics[j].Name]; ok {
					b.Metrics[j].Value = v
				}
			}
		}
		for _, sink := range []interface {
			Write(context.Context, sampler.Envelope) error
		}{h, w} {
			if err := sink.Write(context.Background(), sampler.Envelope{Batch: b}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := h.AddFix(fingerprint, outcome.Fix{ID: "fix_1", Kind: outcome.SetConfig, Object: "lock_timeout", QueryIDs: []string{"1002"}, State: outcome.StateProposed}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := healthySnapshot()
	c.CollectedAt, c.Fingerprint = time.Now().UTC().Add(-time.Minute), fingerprint
	c.Tables.Top[0].SeqScans, c.Tables.Top[0].IndexScans = 90_000, 2_000
	c.Indexes.Catalog = append(c.Indexes.Catalog, model.IndexDetail{Schema: "public", Table: "orders", Name: "orders_part", Method: "btree", Keys: []string{"id"}, Predicate: "status = '" + mark + "'", Valid: true,
		Definition: "CREATE INDEX orders_part ON public.orders USING btree (id) WHERE status = '" + mark + "'"})
	c.Queries.Top[1].Query += " /* " + mark + " */"
	if _, err := st.Save(c); err != nil {
		t.Fatal(err)
	}
	return fingerprint
}

// The command and the MCP tool give the brief of the evaluate kind, with what the local
// files have.
func TestPrompt_readsTheHistory(t *testing.T) {
	const mark = "zq_marker"
	localFiles(t, mark)
	out, err := runCmd(t, newPromptCmd(), "", incident.Blocking)
	text := must(t, out, err)
	for _, want := range []string{"PGBot incident sustained_blocking", "PostgreSQL 17.2", "## Recorded evidence", "## Inferred cause", "UPDATE orders SET status = $1", "## Captured plan", "executed: ", "orders_part",
		"Observed of the linked incidents", "high confidence: it is caused by", "## How the fix will be confirmed", "After 7d: with the same time 7 days earlier.", "--incident sustained_blocking"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	tool, err := reviewBriefTool(context.Background(), json.RawMessage(`{"id":"sustained_blocking"}`))
	if err != nil || tool != text {
		t.Errorf("review_brief gives another text (%v)", err)
	}
	finding, err := runCmd(t, newPromptCmd(), "", "seq_scan_heavy")
	if finding = must(t, finding, err); !strings.Contains(finding, "PGBot finding seq_scan_heavy") || !strings.Contains(finding, "## Existing indexes") {
		t.Errorf("the brief of a finding:\n%s", finding)
	}
	for _, s := range []string{text, finding} {
		if strings.Contains(s, mark) {
			t.Errorf("a constant is in the brief:\n%s", s)
		}
	}
	if _, err := runCmd(t, newPromptCmd(), "", "replication_lag/nobody"); err == nil {
		t.Error("an incident that is not there was found")
	}
	out, err = runCmd(t, newPromptCmd(), "", "seq_scan_heavy", "--history", filepath.Join(t.TempDir(), "none.db"))
	if !strings.Contains(must(t, out, err), "there is no history of this database") {
		t.Error("the missing history is not named")
	}
}
