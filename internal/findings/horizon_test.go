package findings

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestVacuumHorizonBlocked(t *testing.T) {
	// Below the threshold — a momentary query, not a block.
	small := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "backend", Holder: "123", XminAge: 500, Detail: "active"},
	}}}
	if has(Compute(small), "vacuum_horizon_blocked") != nil {
		t.Error("a tiny xmin age must not fire")
	}

	// Real horizon block, storage-dimension.
	warn := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "prepared_xact", Holder: "gid_abc", XminAge: 5_000_000, Detail: "prepared 3600s ago"},
	}}}
	f := has(Compute(warn), "vacuum_horizon_blocked")
	if f == nil {
		t.Fatal("a 5M-transaction horizon block must fire")
	}
	if f.Severity != model.SeverityWarn || f.Impact.Dimension != model.DimStorage {
		t.Errorf("expected warn/storage, got %s/%s", f.Severity, f.Impact.Dimension)
	}
	if !strings.Contains(f.Remediation, "PREPARED") {
		t.Errorf("prepared-xact remediation should mention COMMIT/ROLLBACK PREPARED: %q", f.Remediation)
	}

	// Old enough to threaten wraparound → critical/risk (pins to top of report).
	crit := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "replication_slot", Holder: "dead_slot", XminAge: 1_500_000_000, Detail: "inactive"},
	}}}
	f = has(Compute(crit), "vacuum_horizon_blocked")
	if f == nil || f.Severity != model.SeverityCritical || f.Impact.Dimension != model.DimRisk {
		t.Errorf("a near-wraparound horizon must be critical/risk, got %+v", f)
	}
}

func TestPreparedXactAbandoned(t *testing.T) {
	fresh := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "prepared_xact", Holder: "g1", XminAge: 100, AgeSec: 60},
	}}}
	if has(Compute(fresh), "prepared_xact_abandoned") != nil {
		t.Error("a fresh prepared xact must not fire")
	}
	warn := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "prepared_xact", Holder: "g2", XminAge: 5000, AgeSec: 600},
	}}}
	f := has(Compute(warn), "prepared_xact_abandoned")
	if f == nil || f.Severity != model.SeverityWarn {
		t.Fatalf("expected warn, got %+v", f)
	}
	if !strings.Contains(f.Remediation, "COMMIT PREPARED 'g2'") {
		t.Errorf("remediation should name the gid: %q", f.Remediation)
	}
	crit := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "prepared_xact", Holder: "g3", XminAge: 9000, AgeSec: 7200},
	}}}
	if f := has(Compute(crit), "prepared_xact_abandoned"); f == nil || f.Severity != model.SeverityCritical {
		t.Errorf("expected critical, got %+v", f)
	}
	// A non-prepared holder must not trigger this finding.
	backend := &model.Context{Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
		{Source: "backend", Holder: "123", XminAge: 9000, AgeSec: 7200},
	}}}
	if has(Compute(backend), "prepared_xact_abandoned") != nil {
		t.Error("a backend holder must not fire the prepared-xact finding")
	}
}

// The table_bloat remediation must point at vacuum_horizon_blocked when a holder
// is pinning the horizon — the cross-reference that turns a warning into a fix.
func TestTableBloat_crossReferencesHorizon(t *testing.T) {
	c := &model.Context{
		Tables: &model.Tables{Top: []model.TableStat{
			{Schema: "public", Name: "events", DeadRatio: 0.35, LiveTuples: 1_000_000, DeadTuples: 540_000, TotalBytes: 20 << 30},
		}},
		Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{
			{Source: "backend", Holder: "999", XminAge: 3_000_000, Detail: "idle in transaction, xact 7200s"},
		}},
	}
	f := has(Compute(c), "table_bloat")
	if f == nil {
		t.Fatal("table_bloat should fire")
	}
	if !strings.Contains(f.Remediation, "vacuum_horizon_blocked") {
		t.Errorf("table_bloat remediation must cross-reference the horizon block: %q", f.Remediation)
	}
}

// A logical slot normally holds only catalog_xmin: that keeps dead rows in the
// system catalogs, not in user tables. `advise --kind vacuum` says the same.
func TestVacuumHorizonBlocked_catalogOnlySlot(t *testing.T) {
	age := func(v int64) *int64 { return &v }
	ctx := func(slot model.ReplicationSlot, xmin int64, more ...model.HorizonHolder) *model.Context {
		slot.Name = "cdc"
		return &model.Context{
			Horizon: &model.VacuumHorizon{Holders: append([]model.HorizonHolder{
				{Source: "replication_slot", Holder: "cdc", XminAge: xmin, Detail: "active"}}, more...)},
			Replication: &model.Replication{Slots: []model.ReplicationSlot{slot}},
			Tables: &model.Tables{Top: []model.TableStat{
				{Schema: "public", Name: "events", DeadRatio: 0.35, LiveTuples: 1_000_000, DeadTuples: 540_000, TotalBytes: 20 << 30}}},
		}
	}
	catalog := model.ReplicationSlot{Type: "logical", CatalogXminAge: age(5_000_000)}
	fs := Compute(ctx(catalog, 5_000_000))
	f := has(fs, "vacuum_horizon_blocked")
	if f == nil || f.Severity != model.SeverityInfo || !strings.Contains(f.Title, "system catalogs") || !strings.Contains(f.Detail, "not affected") {
		t.Errorf("a catalog-only slot must not be blamed for user tables: %+v", f)
	}
	if b := has(fs, "table_bloat"); b == nil || strings.Contains(b.Remediation, "vacuum_horizon_blocked") {
		t.Errorf("table_bloat blames the slot: %+v", b)
	}

	// The younger session is what blocks user tables.
	backend := model.HorizonHolder{Source: "backend", Holder: "999", XminAge: 2_000_000, Detail: "idle in transaction"}
	fs = Compute(ctx(catalog, 5_000_000, backend))
	f = has(fs, "vacuum_horizon_blocked")
	if f == nil || f.Severity != model.SeverityWarn || !strings.Contains(f.Title, "backend 999") || !strings.Contains(f.Remediation, "pid") {
		t.Errorf("the wrong holder is named: %+v", f)
	}
	if b := has(fs, "table_bloat"); b == nil || !strings.Contains(b.Remediation, "vacuum_horizon_blocked") {
		t.Errorf("table_bloat misses the session: %+v", b)
	}

	// catalog_xmin also stops freezing, so near the wraparound limit it is critical.
	f = has(Compute(ctx(model.ReplicationSlot{Type: "logical", CatalogXminAge: age(1_500_000_000)}, 1_500_000_000, backend)), "vacuum_horizon_blocked")
	if f == nil || f.Severity != model.SeverityCritical || !strings.Contains(f.Title, "cdc") {
		t.Errorf("a slot near wraparound: %+v", f)
	}

	// A slot with an xmin does hold user rows, but only that far back.
	f = has(Compute(ctx(model.ReplicationSlot{Type: "physical", XminAge: age(3_000_000), CatalogXminAge: age(5_000_000)}, 5_000_000)), "vacuum_horizon_blocked")
	if f == nil || f.Severity != model.SeverityWarn || !strings.Contains(f.Title, "3.0M") && !strings.Contains(f.Title, "3M") {
		t.Errorf("a slot with xmin: %+v", f)
	}
}
