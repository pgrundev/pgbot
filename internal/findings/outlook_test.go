package findings

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestSequenceExhaustion_byDate(t *testing.T) {
	run := func(used, days float64) *model.Finding {
		return has(Compute(&model.Context{
			Sequences: &model.Sequences{Items: []model.SequenceUsage{{Schema: "public", Name: "s", PctUsed: used, LastValue: 5, Ceiling: 10, Increment: 1}}},
			Outlook:   &model.Outlook{Sequences: []model.SequenceOutlook{{Sequence: "public.s", DaysLeft: days, ValuesPerDay: 1e6, BasisDays: 3}}},
		}), "sequence_exhaustion")
	}
	for _, c := range []struct {
		used, days float64
		want       string
	}{{0.30, 400, ""}, {0.30, 179, "warn"}, {0.30, 10, "warn"}, {0.55, 29, "critical"}, {0.55, 31, "warn"}, {0.82, 9000, "warn"}, {0.95, 9000, "critical"}} {
		f := run(c.used, c.days)
		got := ""
		if f != nil {
			got = f.Severity
		}
		if got != c.want {
			t.Errorf("%.0f%% used, %.0f days left: %q, want %q", 100*c.used, c.days, got, c.want)
		}
	}
	if f := run(0.55, 29); !strings.Contains(f.Title, "about 29 days") || !strings.Contains(f.Evidence[0], "runs out in about 29 days at 1.0M a day") {
		t.Errorf("%s / %s", f.Title, f.Evidence)
	}
}

func TestSlotPastItsLimitIsCritical(t *testing.T) {
	slot := func(status string, active bool) *model.Finding {
		return has(Compute(&model.Context{Replication: &model.Replication{Slots: []model.ReplicationSlot{{Name: "s", WALStatus: status, Active: active, RetainedBytes: 1 << 20}}}}), "replication_slot_inactive")
	}
	if f := slot("unreserved", false); f == nil || f.Severity != model.SeverityCritical {
		t.Errorf("%+v", f)
	}
	if slot("reserved", false) != nil || slot("unreserved", true) != nil {
		t.Error("a brief gap and a connected slot stay quiet")
	}
}

func TestConnectionShapes(t *testing.T) {
	f := has(Compute(&model.Context{Outlook: &model.Outlook{Connections: &model.ConnectionGrowth{From: 20, To: 60, Hours: 30}}}), "connections_growing")
	if f == nil || f.Severity != model.SeverityInfo || f.Confidence >= 0.5 || !strings.Contains(f.Title, "from about 20 to 60") {
		t.Errorf("%+v", f)
	}
	idle := func(groups ...model.ConnGroup) *model.Finding {
		return has(Compute(&model.Context{Limits: &model.Limits{ConnectionsMax: 100, ConnectionsUsable: 97},
			Activity: &model.Activity{Connections: groups}}), "idle_connections_high")
	}
	// The groups of one application count together, whatever their role.
	if f := idle(model.ConnGroup{AppName: "web", User: "a", State: "idle", Count: 20}, model.ConnGroup{AppName: "web", User: "b", State: "idle", Count: 15}); f == nil ||
		!strings.Contains(f.Title, "35 idle connections hold 36%") || f.Evidence[0] != "web: 35 idle" {
		t.Errorf("%+v", f)
	}
	if idle(model.ConnGroup{AppName: "web", State: "active", Count: 60}, model.ConnGroup{AppName: "x", State: "idle", Count: 19}, model.ConnGroup{AppName: "y", State: "idle", Count: 19}) != nil {
		t.Error("active sessions and small pools are fine")
	}
}

// Every finding belongs to one part of the health score or says that it has none.
func TestCategory_everyFindingClassified(t *testing.T) {
	valid := map[string]bool{model.CategoryQueries: true, model.CategoryConnections: true, model.CategoryLocks: true, model.CategoryTables: true,
		model.CategoryIndexes: true, model.CategoryReplication: true, NoCategory: true}
	for id := range knownIDs {
		cat := metaCategory[id]
		if m, ok := catalog[id]; ok {
			cat = m.Category
		}
		if !valid[cat] {
			t.Errorf("%q has category %q: give it a model.Category* or NoCategory in its catalog entry", id, cat)
		}
	}
	if Category("blocking_chains") != model.CategoryLocks || Category("fsync_off") != "" || Category("unheard_of") != "" {
		t.Error("Category")
	}
	for _, f := range Compute(&model.Context{Locks: &model.Locks{BlockedCount: 1}}) {
		if f.Category != Category(f.ID) {
			t.Errorf("%s carries category %q", f.ID, f.Category)
		}
	}
}
