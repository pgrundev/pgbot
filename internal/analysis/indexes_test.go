package analysis

import (
	"slices"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/model"
)

func TestReadShape(t *testing.T) {
	cases := []struct{ q, want string }{
		{`SELECT * FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT $2`, "customer_id, created_at"},
		{`select o.id from public.orders as o where o.status = $1 and o.created_at >= $2::timestamptz`, "status, created_at"},
		{`SELECT * FROM "Order Items" WHERE "Sku" = $1`, `"Sku"`},
		{`SELECT * FROM t WHERE $1 = a AND b IN ($2, $3) AND c = ANY($4::int[])`, "a, b, c"},
		{`SELECT * FROM t WHERE a = $1 AND (b = $2 OR c = $3)`, "a"},
		{`SELECT * FROM t WHERE a BETWEEN $1 AND $2 AND b = $3`, "b, a"},
		{`UPDATE t SET v = $1 WHERE k = $2`, "k"},
		{`DELETE FROM t WHERE k IS NULL`, "k"},
		{`SELECT a, count(*) AS n FROM t WHERE k = $1 ORDER BY n LIMIT 5`, "k"},
		{`SELECT * FROM t WHERE k = $1 ORDER BY a DESC, b LIMIT 5`, "k, a DESC, b"},
		// A sort without a LIMIT reads everything anyway.
		{`SELECT * FROM t WHERE k = $1 ORDER BY a`, "k"},
		{`SELECT * FROM t WHERE ts > now() - $1::interval AND k = $2`, "k, ts"},
		// Not understood, so nothing is proposed.
		{`SELECT * FROM t WHERE a = $1 OR b = $2`, ""},
		{`SELECT * FROM t WHERE lower(email) = $1`, ""},
		{`SELECT * FROM (SELECT * FROM t) s WHERE a = $1`, ""},
		{`SELECT * FROM t WHERE a = $1 UNION SELECT * FROM u WHERE b = $2`, ""},
		{`WITH x AS (SELECT 1) SELECT * FROM t WHERE a = $1`, ""},
		{`SELECT * FROM t WHERE a = b`, ""},
		{`SELECT * FROM t WHERE a = 'unterminated`, ""},
		{`SELECT * FROM t WHERE a > $1`, ""},
	}
	for _, c := range cases {
		sh, got := readShape(c.q), ""
		if len(sh.tables) == 1 && sh.reason == "" {
			keys, _ := candidateKeys(&sh.tables[0])
			got = strings.Join(keys, ", ")
		}
		if got != c.want {
			t.Errorf("%s\n got %q want %q (%s)", c.q, got, c.want, sh.reason)
		}
	}
	sh := readShape(`SELECT * FROM a JOIN b ON b.a_id = a.id WHERE a.name = $1`)
	if len(sh.tables) != 2 || !slices.Equal(sh.tables[1].join, []string{"a_id"}) || !slices.Equal(sh.tables[0].eq, []string{"name"}) {
		t.Errorf("join: %+v", sh)
	}
}

func FuzzReadShape(f *testing.F) {
	f.Add(`SELECT * FROM a JOIN b ON (b.x = a.y) WHERE ((a = $1) AND b BETWEEN $2 AND $3) ORDER BY 1`)
	f.Add(`UPDATE "x""y" SET a=(b) WHERE c.d.e IN ($1,$2)`)
	f.Fuzz(func(_ *testing.T, q string) {
		for i, sh := 0, readShape(q); i < len(sh.tables); i++ {
			candidateKeys(&sh.tables[i])
		}
	})
}

func heavyQuery(sql string, calls int64, pages int64, rows int64) model.QueryStat {
	return model.QueryStat{QueryID: 9, Query: sql, Calls: calls, TotalMS: float64(calls) * 40, Rows: calls * rows,
		SharedHit: p(calls * pages), SharedRead: p(int64(0))}
}

func TestMissingIndex(t *testing.T) {
	const sql = `SELECT * FROM orders WHERE customer_id = $1`
	run := func(edit func(*model.Context)) []string {
		c := snap()
		c.Tables.Top = []model.TableStat{table("orders", 600_000, 0)}
		c.Queries.Top = []model.QueryStat{heavyQuery(sql, 500, 10_000, 12)}
		c.Queries.TotalExecMS = 20_000
		c.Indexes.Catalog = []model.IndexDetail{{Schema: "public", Table: "orders", Name: "orders_pkey", Method: "btree",
			Keys: []string{"id"}, Primary: true, Unique: true, Constraint: "orders_pkey", Valid: true, Bytes: 1}}
		if edit != nil {
			edit(c)
		}
		as, _ := Indexes(Evidence{Snapshot: c})
		var out []string
		for _, a := range as {
			if a.Rule == "index.missing" {
				out = append(out, a.SQL)
			}
		}
		return out
	}
	want := "CREATE INDEX CONCURRENTLY orders_customer_id_idx ON public.orders (customer_id);"
	if got := run(nil); !slices.Equal(got, []string{want}) {
		t.Errorf("got %q", got)
	}
	quiet := map[string]func(*model.Context){
		"small table":              func(c *model.Context) { c.Tables.Top[0] = table("orders", 900, 0) },
		"one-off query":            func(c *model.Context) { c.Queries.Top[0] = heavyQuery(sql, 2, 10_000, 12) },
		"returns half the table":   func(c *model.Context) { c.Queries.Top[0] = heavyQuery(sql, 500, 10_000, 300_000) },
		"touches few blocks":       func(c *model.Context) { c.Queries.Top[0] = heavyQuery(sql, 500, 4, 12) },
		"no block counts recorded": func(c *model.Context) { c.Queries.Top[0].SharedHit = nil },
		"index on the column exists": func(c *model.Context) {
			c.Indexes.Catalog[0].Keys = []string{"customer_id"}
		},
		"two tables of that name": func(c *model.Context) {
			o := table("orders", 600_000, 0)
			o.Schema = "archive"
			c.Tables.Top = append(c.Tables.Top, o)
		},
		"a scan counter alone": func(c *model.Context) { c.Queries.Top, c.Tables.Top[0].SeqScans = nil, 1e6 },
	}
	for name, edit := range quiet {
		if got := run(edit); len(got) != 0 {
			t.Errorf("%s: unwanted %q", name, got)
		}
	}
	// A partial index does not answer the general query.
	if got := run(func(c *model.Context) {
		c.Indexes.Catalog = append(c.Indexes.Catalog, model.IndexDetail{Schema: "public", Table: "orders", Name: "x",
			Method: "btree", Keys: []string{"customer_id"}, Predicate: "status = 'open'", Valid: true})
	}); len(got) != 1 {
		t.Errorf("partial index: %q", got)
	}
}

func TestOverlappingIndexes(t *testing.T) {
	ix := func(name string, keys []string, edit func(*model.IndexDetail)) model.IndexDetail {
		d := model.IndexDetail{Schema: "public", Table: "t", Name: name, Method: "btree", Keys: keys, Valid: true, Scans: 10,
			Bytes: 5 << 20, Definition: "CREATE INDEX " + name + " ON public.t USING btree (" + strings.Join(keys, ", ") + ")"}
		if edit != nil {
			edit(&d)
		}
		return d
	}
	a, ab := []string{"a"}, []string{"a", "b"}
	cases := []struct {
		name string
		cat  []model.IndexDetail
		want string // rule:index
	}{
		{"prefix", []model.IndexDetail{ix("i1", a, nil), ix("i2", ab, nil)}, "index.overlapping:public.i1"},
		{"duplicate keeps the used one", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Scans = 0 }), ix("i2", a, nil)}, "index.duplicate:public.i1"},
		{"duplicate of a constraint", []model.IndexDetail{ix("i1", a, nil), ix("t_a_key", a, func(d *model.IndexDetail) { d.Unique, d.Constraint, d.Scans = true, "t_a_key", 0 })}, "index.duplicate:public.i1"},
		{"constraint is never dropped", []model.IndexDetail{ix("t_a_key", a, func(d *model.IndexDetail) { d.Unique, d.Constraint = true, "t_a_key" }), ix("i2", ab, nil)}, ""},
		{"unique is never dropped", []model.IndexDetail{ix("u", a, func(d *model.IndexDetail) { d.Unique = true }), ix("i2", ab, nil)}, ""},
		{"different predicate", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Predicate = "b > 0" }), ix("i2", ab, nil)}, ""},
		{"different operator class", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Opclasses = []string{"text_pattern_ops"} }), ix("i2", ab, nil)}, ""},
		{"different collation", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Collations = []string{"C"} }), ix("i2", ab, nil)}, ""},
		{"payload not in the wider one", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Include = []string{"c"} }), ix("i2", ab, nil)}, ""},
		{"payload inside the wider one", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Include = []string{"b"} }), ix("i2", ab, nil)}, "index.overlapping:public.i1"},
		{"mixed sort order", []model.IndexDetail{ix("i1", ab, func(d *model.IndexDetail) { d.Options = []string{"", "DESC"} }), ix("i2", []string{"a", "b", "c"}, nil)}, ""},
		{"covering index is invalid", []model.IndexDetail{ix("i1", a, nil), ix("i2", ab, func(d *model.IndexDetail) { d.Valid = false })}, "index.invalid:public.i2"},
		{"other method", []model.IndexDetail{ix("i1", a, func(d *model.IndexDetail) { d.Method = "gin" }), ix("i2", ab, nil)}, ""},
	}
	for _, tc := range cases {
		c := snap()
		c.Indexes.Catalog = tc.cat
		as, _ := Indexes(Evidence{Snapshot: c})
		got := ""
		for _, a := range as {
			got += a.Rule + ":" + a.Object
			if !strings.HasPrefix(a.Rollback, "CREATE INDEX CONCURRENTLY ") && a.SQL != "" {
				t.Errorf("%s: a drop needs its way back, got %q", tc.name, a.Rollback)
			}
		}
		if got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestUnusedIndexWaitsForEnoughHistory(t *testing.T) {
	c := snap()
	c.Indexes.Catalog = []model.IndexDetail{{Schema: "public", Table: "t", Name: "idle", Method: "btree", Keys: []string{"a"},
		Valid: true, Bytes: 9 << 20, Definition: "CREATE INDEX idle ON public.t USING btree (a)"}}
	as, _ := Indexes(Evidence{Snapshot: c})
	if a := byRule(as, "index.unused"); a == nil || a.Confidence > 0.6 {
		t.Errorf("30 idle days: %+v", as)
	}
	c.Window.WindowAgeSeconds = p(int64(3600))
	as, notes := Indexes(Evidence{Snapshot: c})
	if len(as) != 0 || len(notes) == 0 || !strings.Contains(notes[0], "last statistics reset") {
		t.Errorf("an hour after a reset nothing is unused: %+v %v", as, notes)
	}
}

// One index that leads with the foreign key's columns does both jobs, so only it
// is proposed. Turned down, it no longer stands in for the constraint.
func TestForeignKey_servedByWiderProposal(t *testing.T) {
	run := func(fkCols string, dismiss bool) (missing, fk []advice.Advice) {
		c := snap()
		c.Tables.Top = []model.TableStat{table("orders", 600_000, 0)}
		c.Queries.Top = []model.QueryStat{heavyQuery(`SELECT id FROM orders WHERE customer_id = $1 ORDER BY created_at DESC LIMIT $2`, 500, 10_000, 12)}
		c.Queries.TotalExecMS = 20_000
		c.Indexes.UnindexedFKs = []model.UnindexedFK{{Schema: "public", Table: "orders", Constraint: "orders_fk", Columns: fkCols}}
		ev := Evidence{Snapshot: c}
		if dismiss {
			ev.Dismissed = map[string]bool{advice.StableID("index.missing", "public.orders(customer_id,created_at)", ""): true}
		}
		as, _ := Indexes(ev)
		for _, a := range as {
			switch a.Rule {
			case "index.missing":
				missing = append(missing, a)
			case "index.foreign_key":
				fk = append(fk, a)
			}
		}
		return missing, fk
	}
	missing, fk := run("customer_id", false)
	if len(missing) != 1 || len(fk) != 0 {
		t.Fatalf("want only the wider index, got %v and %v", missing, fk)
	}
	if e := missing[0].Evidence[len(missing[0].Evidence)-1]; !strings.Contains(e.Text, "orders_fk") {
		t.Errorf("the constraint is not named as a benefit: %+v", missing[0].Evidence)
	}
	if missing, fk = run("customer_id", true); len(missing) != 1 || len(fk) != 1 {
		t.Errorf("after dismissing the wider index the foreign key stands alone again: %v %v", missing, fk)
	}
	if _, fk = run("created_at", false); len(fk) != 1 {
		t.Errorf("an index that does not lead with the constraint's column does not serve it: %v", fk)
	}
}

// The planner and the statistics path describe one index differently. It must be
// one recommendation, or a dismissal would not hold.
func TestIndexIdentity_ignoresDirection(t *testing.T) {
	id := func(object string) string {
		return finish(advice.Advice{Advisor: advice.AdvisorIndex, Rule: "index.missing", Object: object}).ID
	}
	if id("public.orders(customer_id,created_at DESC)") != id("public.orders(customer_id,created_at)") {
		t.Error("two ids for one index")
	}
	if id("public.orders(customer_id)") == id("public.orders(created_at)") {
		t.Error("one id for two indexes")
	}
}
