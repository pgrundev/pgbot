package analysis

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
)

// A collector that sent names and constants: analyze must repeat none, still
// tell different things apart, and say where to look.
func TestAnalyze_masksAnOldDocument(t *testing.T) {
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	send, lag, rate := int64(20<<30), 5000.0, 1e6
	ix := func(name, value string) model.IndexDetail {
		pred := "(status = '" + value + "'::text)"
		return model.IndexDetail{Schema: "public", Table: "orders", Name: name, Method: "btree", Keys: []string{"customer_id"}, Valid: true,
			Predicate: pred, Bytes: 1 << 20, Definition: "CREATE INDEX " + name + " ON public.orders USING btree (customer_id) WHERE " + pred}
	}
	doc := func(at time.Time, replicas ...model.ReplicaRow) *model.Context {
		return &model.Context{SchemaVersion: model.SchemaVersion, CollectedAt: at, Fingerprint: "f", Server: model.ServerInfo{Database: "shop", VersionNum: 170000},
			Limits:      &model.Limits{ConnectionsUsed: 99, ConnectionsMax: 100},
			WAL:         &model.WAL{BytesPerSec: &rate},
			Activity:    &model.Activity{Connections: []model.ConnGroup{{AppName: "secret-app", User: "secret-role", State: "idle", Count: 60}, {AppName: "secret-app", User: "secret-role-2", State: "idle", Count: 30}}},
			Replication: &model.Replication{Section: model.Section{Exactness: model.ExactnessScraped}, Replicas: replicas},
			Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{{Source: "prepared_xact", Holder: "secret-gid", XminAge: 5_000_000, AgeSec: 9000},
				{Source: "standby_feedback", Holder: "10.9.8.7", XminAge: 4_000_000}}},
			Indexes: &model.Indexes{Catalog: []model.IndexDetail{ix("a_new", "secret-1"), ix("b_paid", "secret-2"), ix("c_new", "secret-1")}}}
	}
	behind := model.ReplicaRow{ClientAddr: "10.9.8.7", State: "streaming", SendLagB: &send, ReplayLagSec: &lag}
	gone := model.ReplicaRow{ClientAddr: "10.9.8.8", AppName: "secret-standby", State: "streaming"}
	raw, err := json.Marshal(map[string]any{"analyze_schema_version": SchemaVersion, "kind": "all", "snapshot": doc(at, behind),
		"previous_snapshot": doc(at.Add(-time.Hour), behind, gone)})
	if err != nil {
		t.Fatal(err)
	}
	in, ev, err := ReadInput(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	rep := AnalyzeInput(in, ev)
	out, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, bad := range []string{"secret", "10.9.8."} {
		if i := strings.Index(text, bad); i >= 0 {
			t.Errorf("%q in the output: %s", bad, text[max(0, i-150):min(len(text), i+100)])
		}
	}
	for id, wants := range map[string][]string{
		"connection_saturation":   {"[role 1]", "[role 2]", "FROM pg_stat_activity"},
		"replica_behind":          {"[address 1]", "FROM pg_stat_replication"},
		"replica_lag_time":        {"FROM pg_stat_replication"},
		"replica_disconnected":    {"FROM pg_stat_replication"},
		"prepared_xact_abandoned": {"[transaction 1]", "FROM pg_prepared_xacts"},
		"vacuum_horizon_blocked":  {"[transaction 1]"},
	} {
		found := false
		for _, f := range rep.Findings {
			if f.ID != id {
				continue
			}
			found = true
			b := strings.Join(append([]string{f.Title, f.Detail, f.Remediation}, f.Evidence...), "\n")
			for _, w := range wants {
				if !strings.Contains(b, w) {
					t.Errorf("%s lacks %q:\n%s", id, w, b)
				}
			}
			if strings.Contains(b, "PREPARED '[") {
				t.Errorf("%s offers a statement with a placeholder:\n%s", id, b)
			}
		}
		if !found {
			t.Errorf("no %s", id)
		}
	}
	var dup []string
	for _, a := range rep.Advice {
		if a.Rule == "index.duplicate" {
			dup = append(dup, a.Object)
			if !strings.Contains(a.Rollback, "pg_get_indexdef") || strings.Contains(a.Rollback, "$1") {
				t.Errorf("rollback: %s", a.Rollback)
			}
		}
	}
	if len(dup) != 1 || dup[0] != "public.c_new" {
		t.Errorf("duplicates: %v, want only the twin with the same constant", dup)
	}
}
