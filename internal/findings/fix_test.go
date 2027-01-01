package findings

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestFix_foreignKey(t *testing.T) {
	fk := func(schema, table string, cols ...string) model.UnindexedFK {
		return model.UnindexedFK{Schema: schema, Table: table, Columns: strings.Join(cols, ", "), ColumnNames: cols, ChildBytes: 1 << 30}
	}
	old := fk("public", "old", "a, b") // a snapshot without exact names: one column or two?
	old.ColumnNames = nil
	parent := fk("public", "events", "user_id")
	parent.Partitioned = true
	c := &model.Context{
		Replication: &model.Replication{IsReplica: true},
		Indexes: &model.Indexes{UnindexedFKs: []model.UnindexedFK{
			fk("public", "orders", "customer_id", "status"),
			fk("public", "orders", "customer_id", "status"), // a second constraint on the same columns
			fk("Sales", "Order Items", "a, b", `say "hi"`),
			fk("public", "broken", "a\nb"),
			old, parent,
		}},
	}
	f := has(Compute(c), "fk_unindexed")
	if f == nil || f.Fix == nil {
		t.Fatalf("no fix: %+v", f)
	}
	want := `CREATE INDEX CONCURRENTLY orders_customer_id_status_idx ON public.orders (customer_id, status);
CREATE INDEX CONCURRENTLY "Order Items_a, b_say ""hi_idx" ON "Sales"."Order Items" ("a, b", "say ""hi""");`
	if f.Fix.SQL != want {
		t.Errorf("sql:\n%s\nwant:\n%s", f.Fix.SQL, want)
	}
	if f.Fix.Risk != model.RiskLow {
		t.Errorf("risk %q", f.Fix.Risk)
	}
	notes := strings.Join(f.Fix.Notes, "\n")
	for _, s := range []string{"standby", "transaction block", "disk space", "INVALID", "partitioned"} {
		if !strings.Contains(notes, s) {
			t.Errorf("no note about %q:\n%s", s, notes)
		}
	}

	c.Indexes.UnindexedFKs = []model.UnindexedFK{old, parent}
	if f := has(Compute(c), "fk_unindexed"); f.Fix != nil {
		t.Errorf("a statement that cannot be stated exactly: %+v", f.Fix)
	}
}

func TestFix_invalidIndex(t *testing.T) {
	ctx := func(change func(c *model.Context, ix *model.IndexDetail)) *model.Fix {
		c := invalidCtx(model.SchemaObject{Kind: "index", Identity: "public.orders.Orders idx", Invalid: true, IndexLive: true})
		c.Progress = &model.Progress{Section: model.Section{Exactness: model.ExactnessScraped}}
		c.Indexes = &model.Indexes{Catalog: []model.IndexDetail{{Schema: "public", Table: "orders", Name: "Orders idx",
			Definition: `CREATE INDEX "Orders idx" ON public.orders USING btree (a)`}}}
		if change != nil {
			change(c, &c.Indexes.Catalog[0])
		}
		return has(Compute(c), "index_invalid").Fix
	}
	fix := ctx(nil)
	if fix == nil || fix.SQL != `DROP INDEX CONCURRENTLY public."Orders idx";` || fix.Risk != model.RiskMedium {
		t.Fatalf("fix %+v", fix)
	}
	if !strings.Contains(fix.Notes[0], "is running") {
		t.Errorf("the guard comes first: %q", fix.Notes)
	}
	for name, change := range map[string]func(*model.Context, *model.IndexDetail){
		"a build is running": func(c *model.Context, _ *model.IndexDetail) {
			c.Progress.Operations = []model.ProgressOp{{Operation: "create_index"}}
		},
		"builds are not visible":      func(c *model.Context, _ *model.IndexDetail) { c.Progress.Exactness = model.ExactnessUnavailable },
		"not in the catalog":          func(c *model.Context, _ *model.IndexDetail) { c.Indexes.Catalog = nil },
		"part of a partitioned index": func(_ *model.Context, ix *model.IndexDetail) { ix.Constraint = "partitioned index p_idx" },
		"a partitioned index, waiting for its parts": func(_ *model.Context, ix *model.IndexDetail) {
			ix.Definition = `CREATE INDEX "Orders idx" ON ONLY public.orders USING btree (a)`
		},
		"two indexes with this name": func(c *model.Context, _ *model.IndexDetail) {
			c.Indexes.Catalog = append(c.Indexes.Catalog, model.IndexDetail{Schema: "public.orders", Table: "Orders idx"}, c.Indexes.Catalog[0])
		},
	} {
		if fix := ctx(change); fix != nil {
			t.Errorf("%s: %+v", name, fix)
		}
	}
}

// A prefix match does not prove that the wider index can stand in, so there is
// no statement to copy. The index advisor compares the definitions.
func TestFix_redundantIndexHasNone(t *testing.T) {
	c := &model.Context{Indexes: &model.Indexes{Redundant: []model.RedundantIndex{{Schema: "public", Table: "t", Name: "a", CoveredBy: "b", Bytes: 1 << 30}}}}
	if f := has(Compute(c), "redundant_indexes"); f == nil || f.Fix != nil {
		t.Errorf("%+v", f)
	}
}
