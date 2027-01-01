package mask

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// stringFields lists "Type.Field" of every field that can hold text, through all
// nested types.
func stringFields(t reflect.Type, seen map[reflect.Type]bool, out map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.PkgPath() == "time" || seen[t] {
		return
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Tag.Get("json") == "-" {
			continue
		}
		if holdsStrings(f.Type) || f.Type == reflect.TypeOf(json.RawMessage{}) {
			out[t.Name()+"."+f.Name] = true
		}
		stringFields(f.Type, seen, out)
	}
}

// A field added to the inspection must get a rule in fields.go. Until then it is
// emptied before it is sent, and this test fails.
func TestEveryStringHasARule(t *testing.T) {
	fields := map[string]bool{}
	stringFields(reflect.TypeOf(model.Context{}), map[reflect.Type]bool{}, fields)
	for f := range fields {
		if rules[f] == "" {
			t.Errorf("%s has no rule in internal/mask/fields.go: may it leave the machine as it is?", f)
		}
	}
	for f := range rules {
		if !fields[f] {
			t.Errorf("the rule for %s belongs to no field", f)
		}
	}
	if len(fields) < 100 {
		t.Errorf("only %d fields found", len(fields))
	}
}

// The same for the rest of a batch. These parts are cleaned where they are made;
// the words after the field say how.
func TestEveryStringOfABatchIsAccountedFor(t *testing.T) {
	known := map[string]bool{}
	for line := range strings.SplitSeq(`
		Batch: SchemaVersion BatchID CollectorID Epoch Mode | made by PGBot
		Batch: Snapshot | masked by Context
		Target: Fingerprint Database Provider | the monitored database's own name
		CollectorStatus: Name Status Reason | sampler.classify never repeats server text
		Metric: Name Kind Unit Dims | allowlist in telemetry/metrics.go
		LoadSample: WaitClass WaitEvent QueryID | PostgreSQL's words
		SessionSample: State WaitClass WaitEvent QueryID | PostgreSQL's words
		SessionSample: BackendType | the server's or an extension's name for the process
		SessionSample: QueryText | conn.ScrubStatement
		SessionSample: BackendType | sampler.workerKind: PostgreSQL's words
		BlockEdge: LockType | PostgreSQL's words
		QueryDelta: QueryID UserScope | numbers and an opaque scope
		QueryDelta: Text | conn.ScrubStatement
		LogEvent: EventID Category Severity SQLState QueryID Scope Values PlanID | pglog's own words, numbers
		LogEvent: Summary | a fixed sentence and conn.ScrubStatement
		PlanRecord: PlanID Source Mode QueryID Linkage StructureHash | PGBot's words
		PlanRecord: Settings Plan | plan.Import: allowlisted settings, a cleaned Document
		HostSample: Source Scope Mapping Unavailable | PGBot's words
		HostDisk: Device | disk0, disk1, ...
		HostFS: Name | data, wal, other
		Document: SchemaVersion PlanID StructureHash Source Mode QueryID Linkage Settings | PGBot's words, allowlisted settings
		Document: Query | plan.cleanStatement
		DocNode: Type Operation Strategy PartialMode Parent JoinType ScanDirection SortMethod SpaceType | PostgreSQL's words
		DocNode: Schema Relation Alias Index CTE Subplan Function | names of objects
		DocNode: Filter IndexCond RecheckCond HashCond MergeCond JoinFilter OtherCond SortKey PresortedKey GroupKey | plan.CleanExpr`, "\n") {
		list, _, _ := strings.Cut(line, "|")
		typ, fields, _ := strings.Cut(strings.TrimSpace(list), ":")
		for f := range strings.FieldsSeq(fields) {
			known[typ+"."+f] = true
		}
	}
	fields := map[string]bool{}
	seen := map[reflect.Type]bool{}
	stringFields(reflect.TypeOf(telemetry.Batch{}), seen, fields)
	stringFields(reflect.TypeOf(plan.Document{}), seen, fields)
	for f := range fields {
		if !known[f] {
			t.Errorf("%s is new in the batch: clean it where it is made, then list it here", f)
		}
	}
	for f := range known {
		if !fields[f] {
			t.Errorf("%s is listed and does not exist", f)
		}
	}
}

func sample() *model.Context {
	ix := func(name, def, pred string) model.IndexDetail {
		return model.IndexDetail{Schema: "public", Table: "orders", Name: name, Keys: []string{`"Kind 7"`, "lower(note, 'secret-a')"}, Predicate: pred, Definition: def}
	}
	return &model.Context{
		Settings: &model.Settings{
			Overrides: map[string]string{"primary_conninfo": "host=10.1.2.3 user=secret", "archive_command": "secret", "work_mem": "4096", "search_path": "secret",
				"app.tenant": "42", "wal_level": "logical", "cluster_name": "7", "auto_explain.log_min_duration": "300", "log_line_prefix": "secret", "new_text": "secret",
				"shared_preload_libraries": "pg_stat_statements, auto_explain", "session_preload_libraries": "/secret/lib"},
			Params: map[string]string{"synchronous_standby_names": `ANY 1 (secret_standby, "Other secret")`, "statement_timeout": "15s"}},
		Activity: &model.Activity{Connections: []model.ConnGroup{{AppName: "secret-app", User: "secret-a", State: "idle"},
			{AppName: "secret-app", User: "secret-b", State: "active"}, {User: "secret-a", State: "active"}}},
		Replication: &model.Replication{Section: model.Section{Reason: `ERROR: role "secret" may not read 10.1.2.3 (SQLSTATE 42501)`},
			Replicas: []model.ReplicaRow{{ClientAddr: "10.1.2.3", AppName: "secret_standby"}}},
		Horizon: &model.VacuumHorizon{Holders: []model.HorizonHolder{{Source: "standby_feedback", Holder: "10.1.2.3"}, {Source: "standby_feedback", Holder: "secret_standby"},
			{Source: "prepared_xact", Holder: "secret-gid"}, {Source: "backend", Holder: "4711"}}},
		Indexes: &model.Indexes{Catalog: []model.IndexDetail{
			ix("a", `CREATE INDEX a ON public.orders USING btree ("Kind 7") WHERE (status = 'secret-a'::text)`, "(status = 'secret-a'::text)"),
			ix("b", `CREATE INDEX b ON public.orders USING btree ("Kind 7") WHERE (status = 'secret''b'::text)`, "(status = 'secret''b'::text)"),
			ix("c", `CREATE INDEX c ON public.orders USING btree ("Kind 7") WHERE (amount > 1234567.5)`, "(amount > 1234567.5)"),
		}},
		Events: []model.Event{{Kind: "config.changed", Object: "primary_conninfo", Before: "secret", After: "secret2"},
			{Kind: "schema.constraint_changed", Object: "public.orders.c", Before: "CHECK ((status <> 'secret-a'::text))"},
			{Kind: "schema.column_type_changed", Object: "public.orders.x", Before: "numeric(10,2) notnull=true"}},
		Deltas:         &model.Deltas{Changes: []model.Delta{{ID: "replication.standby_gone", Subject: "secret_standby"}, {ID: "table.seq_scans", Subject: "public.orders"}}},
		ConfigWarnings: []string{"unknown key secret"},
	}
}

func TestContext(t *testing.T) {
	c := sample()
	c.Baseline = sample()
	Context(c)
	raw, err := json.Marshal([]*model.Context{c, c.Baseline})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"secret", "10.1.2.3", "1234567", `"42"`, `cluster_name":"7`} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("%q is still there:\n%s", bad, raw)
		}
	}
	g := c.Activity.Connections
	if g[0].User != "[role 1]" || g[1].User != "[role 2]" || g[2].User != "[role 1]" || g[0].AppName != g[1].AppName || g[2].AppName != "" {
		t.Errorf("roles and applications: %+v", g)
	}
	r, h := c.Replication.Replicas[0], c.Horizon.Holders
	if h[0].Holder != r.ClientAddr || h[1].Holder != r.AppName || c.Deltas.Changes[0].Subject != r.AppName || h[2].Holder != "[transaction 1]" || h[3].Holder != "4711" {
		t.Errorf("one standby, several names: %+v %+v %+v", r, h, c.Deltas.Changes)
	}
	if s := c.Settings.Params["synchronous_standby_names"]; !strings.HasPrefix(s, `ANY 1 ("`+r.AppName+`", "[application `) {
		t.Errorf("synchronous_standby_names = %s", s)
	}
	cat := c.Indexes.Catalog
	if cat[0].Predicate == cat[1].Predicate || !strings.Contains(cat[0].Definition, cat[0].Predicate) || cat[0].Keys[0] != `"Kind 7"` || cat[0].Keys[1] != cat[1].Keys[1] {
		t.Errorf("indexes: %+v", cat)
	}
	if b := c.Baseline.Indexes.Catalog[1]; b.Definition != cat[1].Definition {
		t.Errorf("the baseline is numbered differently: %s, %s", b.Definition, cat[1].Definition)
	}
	if e := c.Events; e[0].After != "(set)" || !strings.HasPrefix(e[1].Before, "CHECK ((status <> $") || e[2].Before != "numeric(10,2) notnull=true" {
		t.Errorf("events: %+v", e)
	}
	o := c.Settings.Overrides
	if o["work_mem"] != "4096" || o["wal_level"] != "logical" || o["auto_explain.log_min_duration"] != "300" || o["shared_preload_libraries"] != "pg_stat_statements, auto_explain" ||
		c.Settings.Params["statement_timeout"] != "15s" {
		t.Errorf("settings the analysis needs: %+v", c.Settings)
	}
	if !strings.Contains(c.Replication.Reason, "42501") {
		t.Errorf("reason: %q", c.Replication.Reason)
	}

	Context(c)
	again, _ := json.Marshal([]*model.Context{c, c.Baseline})
	if string(again) != string(raw) {
		t.Errorf("masking twice changed the document:\n%s\n%s", raw, again)
	}
}

func TestSQLFollowsQuotes(t *testing.T) {
	for in, want := range map[string]string{
		`(a = 'it''s'::text) AND b = 'x'`:             `(a = $1::text) AND b = $2`,
		`(a = E'q\'s\\' OR b = E'\\')`:                `(a = $1 OR b = $2)`,
		`(tab1.col2 = ANY (ARRAY[1, 2.5, 1, -3e+4]))`: `(tab1.col2 = ANY (ARRAY[$1, $2, $1, -$3]))`,
		`(flag AND "it's 5" IS NOT NULL)`:             `(flag AND "it's 5" IS NOT NULL)`,
		`FOR VALUES FROM ('2026-01-01') TO (.5)`:      `FOR VALUES FROM ($1) TO ($2)`,
		`(bits = B'101')`:                             `(bits = $1)`,
		`(a = 'cut off`:                               `(a = $1`,
		`(a = $tag$secret$tag$)`:                      `(a = …`,
	} {
		m := &masker{numbers: map[string]string{}, used: map[string]int{}}
		if got := m.sql(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
