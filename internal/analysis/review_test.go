package analysis

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func rules(as []advice.Advice) (out []string) {
	for _, a := range as {
		out = append(out, a.Rule)
	}
	return out
}

// (a DESC NULLS LAST) reads neither way as (a), which puts NULLs on the other end.
func TestIndexes_nullsOrderIsNotADuplicate(t *testing.T) {
	c := snap()
	mk := func(name, opt string, keys ...string) model.IndexDetail {
		return model.IndexDetail{Schema: "public", Table: "t", Name: name, Method: "btree", Keys: keys, Options: []string{opt}, Valid: true, Scans: 9, Bytes: 1 << 24}
	}
	c.Indexes.Catalog = []model.IndexDetail{mk("i1", "DESC NULLS LAST", "a"), mk("i2", "", "a", "b")}
	if as, _ := Indexes(Evidence{Snapshot: c}); len(as) != 0 {
		t.Errorf("advised %v", rules(as))
	}
	c.Indexes.Catalog[0] = mk("i1", "DESC", "a") // the exact mirror image: the same index
	if as, _ := Indexes(Evidence{Snapshot: c}); !slices.Contains(rules(as), "index.overlapping") {
		t.Error("a mirrored single key is covered")
	}
}

// PostgreSQL does not record when an index was built, so "not used in 30 days"
// may be said of one built this morning.
func TestIndexes_unusedDoesNotClaimAnAge(t *testing.T) {
	c := snap()
	c.Indexes.Catalog = []model.IndexDetail{{Schema: "public", Table: "t", Name: "i", Method: "btree", Keys: []string{"a"}, Valid: true, Bytes: 1 << 24}}
	as, _ := Indexes(Evidence{Snapshot: c})
	if len(as) != 1 || strings.Contains(as[0].Title, "not been used in") || !strings.Contains(strings.Join(as[0].Limitations, " "), "built") {
		t.Errorf("%+v", as)
	}
}

// A logical slot normally holds catalog_xmin only: rows of user tables can go.
func TestVacuum_catalogOnlySlotBlocksNoUserTable(t *testing.T) {
	c := snap()
	c.Tables.Top = []model.TableStat{table("orders", 1_000_000, 900_000)}
	c.Horizon = &model.VacuumHorizon{Holders: []model.HorizonHolder{{Source: "replication_slot", Holder: "cdc", XminAge: 5_000_000}}}
	c.Replication = &model.Replication{Slots: []model.ReplicationSlot{{Name: "cdc", CatalogXminAge: p(int64(5_000_000))}}}
	as, _ := Vacuum(c)
	if got := rules(as); slices.Contains(got, "vacuum.horizon_blocked") || !slices.Contains(got, "vacuum.overdue") {
		t.Errorf("got %v", got)
	}
	c.Replication.Slots[0].XminAge = p(int64(5_000_000))
	if as, _ := Vacuum(c); !slices.Contains(rules(as), "vacuum.horizon_blocked") {
		t.Error("a slot with xmin does block")
	}
}

// 100 calls in 90 days is a rate that rounds to zero.
func TestQueries_rareBaselineGivesAFiniteRatio(t *testing.T) {
	pair := &WindowPair{Baseline: &QueryWindow{From: t0.Add(-90 * 24 * time.Hour), To: t0, Queries: []telemetry.QueryDelta{q("1", 100, 100)}},
		Current: &QueryWindow{From: t0, To: t0.Add(time.Hour), Queries: []telemetry.QueryDelta{q("1", 5000, 5000)}}}
	as, _ := Queries(snap(), CompareQueries(pair, nil))
	if len(as) != 1 || strings.Contains(as[0].Title, "Inf") {
		t.Errorf("%+v", as)
	}
}

// A query that enters the stored top list has no exact movement, but its mean
// must not shrink with the part that is taken off.
func TestWindows_queryEnteringTheListIsNotSlower(t *testing.T) {
	at := func(h int, id int64, calls int64, total float64) *model.Context {
		c := snap()
		c.CollectedAt = t0.Add(time.Duration(h) * time.Hour)
		c.Queries.PgssCount = 500
		c.Queries.Top = []model.QueryStat{{QueryID: id, Query: "SELECT x", Calls: calls, TotalMS: total, Rows: calls}}
		return c
	}
	cmpr := CompareQueries(WindowsFromSnapshots(at(0, 7, 10, 1000), at(1, 1, 1100, 1100), at(2, 1, 2200, 2200)), nil)
	if k := change(t, cmpr, "1").Kind; k == ChangeSlower {
		t.Errorf("one ms per call throughout, yet %s: %+v", k, change(t, cmpr, "1").Baseline)
	}
}

// Two steps without a table, or two unlinked statements, are two subjects.
func TestPlans_idsAreDistinct(t *testing.T) {
	var docs []*plan.Document
	for _, key := range []string{"a", "b"} {
		d, err := plan.Import([]byte(`[{"Plan":{"Node Type":"Limit","Actual Loops":1,"Plans":[{"Node Type":"Sort","Sort Key":["`+key+`"],"Sort Space Type":"Disk","Sort Space Used":9999,"Actual Loops":1,"Plans":[
			{"Node Type":"Sort","Sort Key":["c"],"Sort Space Type":"Disk","Sort Space Used":9999,"Actual Loops":1}]}]}}]`), plan.ImportOptions{QueryID: map[string]string{"a": "1"}[key]})
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, d)
	}
	seen := map[string]bool{}
	for _, a := range Plans(docs) {
		if seen[a.ID] {
			t.Errorf("id %s is used twice (%s)", a.ID, a.Title)
		}
		seen[a.ID] = true
	}
}

// The counters of a join cover all its tables: they do not show which was read whole.
func TestIndexes_joinSaysWhoseBlocksAreCounted(t *testing.T) {
	c := snap()
	c.Tables.Top = []model.TableStat{table("orders", 1_000_000, 0), table("customers", 100_000, 0)}
	c.Queries.Top = []model.QueryStat{{QueryID: 1, Calls: 100, TotalMS: 1000, Rows: 100, SharedHit: p(int64(2_000_000)), SharedRead: p(int64(0)),
		Query: "SELECT * FROM orders o JOIN customers c ON c.id = o.customer_id WHERE c.region = $1 AND o.status = $2"}}
	c.Queries.TotalExecMS = 1000
	as, _ := Indexes(Evidence{Snapshot: c})
	if len(as) == 0 {
		t.Fatal("no candidate, so nothing is tested")
	}
	for _, a := range as {
		if !strings.Contains(strings.Join(a.Limitations, " "), "all tables of the join") {
			t.Errorf("%s: %v", a.Title, a.Limitations)
		}
	}
}
