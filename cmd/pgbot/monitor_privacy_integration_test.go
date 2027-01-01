package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/outcome"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// The promise of docs/monitor-run.md, tried on a database that holds a marker in
// every place a private value can be: no string of a sent, printed, spooled or
// stored batch contains one. internal/mask has the same rule for fields that
// this database leaves empty.
func TestIntegration_nothingPrivateLeavesTheCollector(t *testing.T) {
	const mark, number = "zq_marker", "73918465"
	dsn, admin := fixtureDB(t, 140000)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	try := func(c *pggo.Conn, sql string) error {
		_, err := c.SimpleQuery(ctx, sql)
		return err
	}
	do := func(sql string) {
		t.Helper()
		if err := try(admin, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	db := ""
	if err := admin.QueryRow(ctx, `SELECT quote_ident(current_database())`).Scan(&db); err != nil {
		t.Fatal(err)
	}
	role := mark + "_role"
	do(`DROP ROLE IF EXISTS ` + role)
	do(`CREATE ROLE ` + role + ` LOGIN PASSWORD '` + mark + `_password'`)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		for _, s := range []string{`DROP OWNED BY ` + role, `DROP ROLE ` + role, `ALTER SYSTEM RESET primary_conninfo`, `ALTER SYSTEM RESET archive_command`, `SELECT pg_reload_conf()`} {
			if _, err := admin.Exec(ctx, s); err != nil {
				t.Errorf("%s: %v", s, err)
			}
		}
	})
	do(`CREATE EXTENSION pg_stat_statements`)
	do(`GRANT ALL ON SCHEMA public TO ` + role)
	do(`CREATE TYPE kind AS ENUM ('zq_marker_enum')`)
	do(`CREATE DOMAIN code AS text DEFAULT 'zq_marker_domain' CHECK (value <> 'zq_marker_domain2')`)
	do(`CREATE TABLE orders (id int PRIMARY KEY, customer_id int, status text DEFAULT 'zq_marker_default', amount bigint DEFAULT 73918465, k kind, c code,
		CONSTRAINT status_ok CHECK (status <> 'zq_marker_check' AND amount <> 739184650))`)
	do(`INSERT INTO orders SELECT g, g % 100, 'zq_marker_row' || g % 5, g FROM generate_series(1, 20000) g`)
	do(`CREATE INDEX part_a ON orders (customer_id) WHERE status = 'zq_marker_predicate'`)
	do(`CREATE INDEX part_b ON orders (customer_id) WHERE status = 'zq_marker_predicate2'`)
	do(`CREATE INDEX part_c ON orders (customer_id) WHERE amount > 73918465`)
	do(`CREATE INDEX expr ON orders ((status || 'zq_marker_expr'))`)
	do(`CREATE TABLE events (region text) PARTITION BY LIST (region)`)
	do(`CREATE TABLE events_a PARTITION OF events FOR VALUES IN ('zq_marker_bound')`)
	do(`CREATE VIEW v AS SELECT 'zq_marker_view'::text AS x`)
	do(`CREATE FUNCTION f() RETURNS text LANGUAGE sql AS $$SELECT 'zq_marker_function'::text$$`)
	do(`COMMENT ON TABLE orders IS 'zq_marker_comment'`)
	do(`CREATE POLICY p ON orders TO ` + role + ` USING (status = 'zq_marker_policy')`)
	do(`ALTER DATABASE ` + db + ` SET app.tenant = 'zq_marker_guc'`)
	do(`ALTER DATABASE ` + db + ` SET app.number = '73918465'`)
	do(`ALTER DATABASE ` + db + ` SET search_path = public, zq_marker_path`)
	do(`ALTER SYSTEM SET primary_conninfo = 'host=zq-marker-host user=zq_marker_user password=zq_marker_secret'`)
	do(`ALTER SYSTEM SET archive_command = 'copy %p zq_marker_archive'`)
	do(`SELECT pg_reload_conf()`)
	do(`ANALYZE`)

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	as := func(params string) *pggo.Conn {
		t.Helper()
		x := *u
		x.User = url.UserPassword(role, mark+"_password")
		x.RawQuery = "application_name=zq_marker_app" + params
		c, err := pggo.Connect(ctx, x.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	// The local store knows an earlier state, so there are events and deltas too.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(".pgbot.toml", []byte("[[ignore]]\nfinding = \"checksums_disabled\"\nreason = \"zq_marker_reason\"\n[[ignore]]\nfinding = \"zq_marker_finding\"\nreason = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := conn.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	flags := inspectFlags{interval: 100 * time.Millisecond, timeout: 30 * time.Second, profile: "full", failOn: "none", storePath: filepath.Join(dir, "s.db")}
	before, _, _, err := collectAndAnalyze(ctx, target, flags)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(before); !bytes.Contains(raw, []byte("zq_marker_predicate")) {
		t.Error("the terminal's own inspection lost its details")
	}
	// A proposed fix that the collector will see applied, and one it has to judge.
	hist, err := history.Open(filepath.Join(dir, "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []outcome.Fix{
		{ID: "fix_a", Kind: outcome.CreateIndex, Object: "public.orders.part_d", QueryIDs: []string{"1"}, State: outcome.StateProposed},
		{ID: "fix_b", Kind: outcome.SetConfig, Object: "app.tenant", QueryIDs: []string{"1"}, State: outcome.StateApplied, AppliedAt: ptr(time.Now().UTC().Add(-65 * time.Minute)), AppliedSource: outcome.SourceUser},
	} {
		if err := hist.AddFix(before.Fingerprint, f); err != nil {
			t.Fatal(err)
		}
	}
	if err := hist.Close(); err != nil {
		t.Fatal(err)
	}
	do(`DROP INDEX part_c`)
	do(`CREATE INDEX part_d ON orders (id) WHERE status = 'zq_marker_later'`)
	do(`ALTER TABLE orders DROP CONSTRAINT status_ok, ADD CONSTRAINT status_ok CHECK (status <> 'zq_marker_check3')`)
	do(`ALTER DATABASE ` + db + ` SET app.tenant = 'zq_marker_guc2'`)

	holder, waiter, idle := as(""), as(""), as("")
	do(`GRANT ALL ON ALL TABLES IN SCHEMA public TO ` + role)
	for _, s := range []string{`SET ROLE ` + role, `SET application_name = zq_marker_app`, `/* zq_marker_c */ SELECT count(*) FROM orders WHERE status = 'zq_marker_q' OR amount = 73918465`} {
		if err := try(idle, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := try(holder, `BEGIN; SET LOCAL ROLE `+role+`; UPDATE orders SET status = 'zq_marker_update' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	go func() { _ = try(waiter, `/* zq_marker_w */ UPDATE orders SET status = 'zq_marker_wait' WHERE id = 1`) }()
	if err := try(admin, `BEGIN; UPDATE orders SET customer_id = 0 WHERE id = 2; PREPARE TRANSACTION 'zq_marker_gid'`); err != nil {
		t.Logf("no prepared transaction here: %v", err)
		_ = try(admin, `ROLLBACK`)
	} else {
		defer func() { _, _ = admin.Exec(context.Background(), `ROLLBACK PREPARED 'zq_marker_gid'`) }()
	}
	x := *u
	x.RawQuery = "application_name=zq_marker_standby&replication=database"
	if standby, err := pggo.Connect(ctx, x.String()); err != nil {
		t.Logf("no standby here: %v", err)
	} else {
		defer standby.Close() //nolint:errcheck // test cleanup
	}
	clientAddr := ""
	if err := admin.QueryRow(ctx, `SELECT coalesce(host(inet_client_addr()), '')`).Scan(&clientAddr); err != nil {
		t.Fatal(err)
	}

	// A server log with the same markers, and a plan.
	stamp := time.Now().UTC().Format("2006-01-02 15:04:05.000 UTC")
	name := strings.Trim(db, `"`)
	var log bytes.Buffer
	for _, r := range []map[string]any{
		{"error_severity": "ERROR", "state_code": "23505", "message": `duplicate key value violates unique constraint "orders_x"`, "detail": "Key (status)=(zq_marker_key) already exists.",
			"statement": "INSERT INTO orders (status) VALUES ('zq_marker_ins')"},
		{"error_severity": "ERROR", "state_code": "42501", "message": "permission denied for role zq_marker_role", "statement": "GRANT zq_marker_role TO zq_marker_user"},
		{"error_severity": "FATAL", "state_code": "28P01", "message": `password authentication failed for user "zq_marker_role"`},
		{"error_severity": "LOG", "state_code": "00000", "message": "duration: 900.5 ms  statement: SET LOCAL ROLE zq_marker_role; SELECT * FROM orders WHERE status = 'zq_marker_slow'"},
		{"error_severity": "LOG", "state_code": "00000", "message": "duration: 800.5 ms  plan:\n" +
			`{"Query Text": "SET ROLE zq_marker_role; SELECT * FROM orders WHERE status = 'zq_marker_plan'", "Plan": {"Node Type": "Seq Scan", "Relation Name": "orders", "Alias": "orders", "Startup Cost": 0.0, "Total Cost": 10.0, "Plan Rows": 1, "Plan Width": 8, "Filter": "(status = 'zq_marker_filter'::text)"}, "Settings": {"search_path": "zq_marker_path"}}`},
	} {
		r["timestamp"], r["user"], r["dbname"], r["pid"], r["remote_host"], r["application_name"], r["backend_type"] = stamp, role, name, 4242, "zq_marker_remote", "zq_marker_app", "client backend"
		line, _ := json.Marshal(r)
		log.Write(append(line, '\n'))
	}
	logFile := filepath.Join(dir, "postgresql.json")
	if err := os.WriteFile(logFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// The receiver refuses everything, so the spool keeps what it was sent.
	var bodies bytes.Buffer
	inspected := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			body, _ = gzip.NewReader(r.Body)
		}
		_, _ = io.Copy(&bodies, body)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	t.Setenv("PGBOT_PUSH_TOKEN", "test-only")
	stdout := os.Stdout
	printed, err := os.Create(filepath.Join(dir, "ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = printed
	defer func() { os.Stdout = stdout }()

	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	f := collectorFlags{mode: "live", every: []string{"activity=1s", "statements=2s", "logs=1s"}, quiet: true, ndjson: true, spoolMB: 64,
		detailRetention: 24 * time.Hour, retention: 48 * time.Hour, maxDiskMB: 64, history: filepath.Join(dir, "h.db"), storePath: flags.storePath, push: pushTo(srv.URL)}
	f.push.Dir = filepath.Join(dir, "spool")
	f.logs.file = logFile
	go func() { done <- runCollector(run, dsn, f) }()
	go func() { // the inspection starts after five seconds and saves its run
		defer close(inspected)
		time.Sleep(4 * time.Second)
		appendTo(t, logFile, log.Bytes())
		time.Sleep(3 * time.Second)
		for range 3 { // statements between two polls
			_, _ = admin.Exec(ctx, `SELECT count(*) FROM orders WHERE status = 'zq_marker_again'`)
			_ = try(idle, `SET ROLE zq_marker_role`)
			_ = try(idle, `SET application_name = zq_marker_app`)
			time.Sleep(2 * time.Second)
		}
	}()
	<-inspected
	time.Sleep(3 * time.Second)
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	os.Stdout = stdout

	forbidden := []string{mark, "zq-marker", number, u.Hostname() + ":"}
	if clientAddr != "" {
		forbidden = append(forbidden, clientAddr)
	}
	if pw, _ := u.User.Password(); len(pw) >= 6 && pw != "postgres" {
		forbidden = append(forbidden, pw)
	}
	raw, err := os.ReadFile(printed.Name())
	if err != nil {
		t.Fatal(err)
	}
	var snap *model.Context
	seen := map[string]int{}
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var b telemetry.Batch
		var tree any
		if json.Unmarshal(line, &b) != nil || json.Unmarshal(line, &tree) != nil {
			t.Fatalf("not a batch: %.200s", line)
		}
		walkStrings("", tree, func(path, s string) {
			for _, m := range forbidden {
				if strings.Contains(strings.ToLower(s), m) {
					t.Errorf("%s holds %q: %.300s", path, m, s)
				}
			}
		})
		seen["sessions"] += len(b.Sessions)
		seen["blocking"] += len(b.Blocking)
		seen["queries"] += len(b.Queries)
		seen["logs"] += len(b.Logs)
		seen["plans"] += len(b.Plans)
		if len(b.Snapshot) > 0 {
			snap = new(model.Context)
			if err := json.Unmarshal(b.Snapshot, snap); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Empty parts prove nothing.
	for _, part := range []string{"sessions", "blocking", "queries", "logs", "plans"} {
		if seen[part] == 0 {
			t.Errorf("the batches have no %s", part)
		}
	}
	if snap == nil {
		t.Fatal("no batch carried an inspection")
	}
	if len(snap.Indexes.Catalog) < 4 || len(snap.Events) == 0 || len(snap.Activity.Connections) == 0 || len(snap.Settings.Overrides) == 0 || snap.Queries == nil || len(snap.Queries.Top) == 0 {
		t.Errorf("the inspection is too empty to prove anything: %d indexes, %d events, %d connection groups", len(snap.Indexes.Catalog), len(snap.Events), len(snap.Activity.Connections))
	}
	predicates := map[string]bool{}
	for _, ix := range snap.Indexes.Catalog {
		if strings.HasPrefix(ix.Name, "part_") {
			predicates[ix.Predicate] = true
		}
	}
	if len(predicates) != 3 {
		t.Errorf("three different conditions became %v", predicates)
	}
	if bodies.Len() == 0 {
		t.Error("nothing was sent")
	}
	// What was sent, spooled and kept, byte for byte. The baseline store belongs
	// to `inspect` and keeps the original.
	files := map[string][]byte{"sent": bodies.Bytes()}
	fixes := func(args ...string) string {
		out, err := runCmd(t, newFixCmd(), "", append(args, "--history", f.history)...)
		return must(t, out, err)
	}
	var doc fixDoc
	if err := json.Unmarshal([]byte(fixes("list", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	for _, x := range doc.Fixes {
		switch {
		case x.ID == "fix_a" && (x.State != outcome.StateApplied || x.AppliedSource != outcome.SourceEvent || x.Table != "public.orders"):
			t.Errorf("the new index was not seen: %+v", x)
		case x.ID == "fix_b" && (x.Verdict != outcome.Inconclusive || len(x.Checks) != 1 || x.Checks[0].Report.Observed == nil):
			t.Errorf("not judged: %+v", x)
		}
		files["fix "+x.ID] = []byte(fixes("show", x.ID) + fixes("show", x.ID, "--json"))
	}
	if len(doc.Fixes) != 2 {
		t.Errorf("%d fixes", len(doc.Fixes))
	}
	// A brief of everything there is to say, by the command and by evaluate from the
	// terminal's own inspection, which has all details.
	files["briefs"] = privateBriefs(t, flags.storePath, f.history, before)
	files["history tools"] = askHistoryTools(t, f.history)
	for _, pattern := range []string{"h.db*", "spool/*", "spool/*/*"} {
		paths, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, p := range paths {
			b, err := os.ReadFile(p)
			if err != nil {
				continue // a directory
			}
			if z, err := gzip.NewReader(bytes.NewReader(b)); err == nil {
				b, _ = io.ReadAll(z)
			}
			files[p] = b
		}
	}
	if len(files) < 3 {
		t.Errorf("no history or spool file: %d", len(files))
	}
	for name, b := range files {
		for _, m := range forbidden {
			if i := bytes.Index(bytes.ToLower(b), []byte(m)); i >= 0 {
				t.Errorf("%s holds %q: %q", name, m, b[max(0, i-100):min(len(b), i+60)])
			}
		}
	}
}

func privateBriefs(t *testing.T, storePath, historyPath string, before *model.Context) []byte {
	t.Helper()
	var out bytes.Buffer
	h, err := history.OpenExisting(historyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close() //nolint:errcheck // read only
	r, err := h.Report(history.Options{From: time.Now().Add(-time.Hour), To: time.Now(), Section: "incidents"})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range r.Incidents {
		s, err := reviewBrief(storePath, historyPath, before.Fingerprint, in.Kind+"/"+in.Key, "")
		if err != nil {
			t.Errorf("%s: %v", in.Kind, err)
		}
		out.WriteString(s)
	}
	for _, f := range before.Findings {
		if s, err := reviewBrief(storePath, historyPath, before.Fingerprint, f.ID, f.Object); err == nil { // the newest run may not have it
			out.WriteString(s)
		}
		input, _ := json.Marshal(map[string]any{"finding": f, "snapshot": before,
			"statements": []map[string]string{{"query_id": strings.TrimPrefix(f.Object, "q:"), "text": "/* zq_marker */ SELECT 'zq_marker' FROM orders WHERE amount = 73918465"}}})
		args, _ := json.Marshal(map[string]any{"kind": "brief", "input": json.RawMessage(input)})
		s, err := evaluateTool(context.Background(), args)
		out.WriteString(must(t, s, err))
	}
	if !strings.Contains(out.String(), "public.orders") {
		t.Errorf("the briefs are too empty to prove anything: %d incidents, %d findings", len(r.Incidents), len(before.Findings))
	}
	return out.Bytes()
}

// askHistoryTools reads a copy at the default path, the only one the tools serve.
func askHistoryTools(t *testing.T, historyPath string) []byte {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	b, err := os.ReadFile(historyPath)
	if err == nil {
		err = os.Mkdir(filepath.Join(state, "pgbot"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(state, "pgbot", "history.db"), b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for name, part := range map[string]string{"incidents": "incidents", "history": "blocking", "fix_outcome": "fixes"} {
		var doc map[string]any
		out.WriteString(askTool(t, name, nil, &doc))
		if rows, _ := doc[part].([]any); len(rows) == 0 && name != "incidents" { // seconds are too short for most incidents
			t.Errorf("%s has no %s, which proves nothing", name, part)
		}
	}
	return out.Bytes()
}

func appendTo(t *testing.T, path string, b []byte) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(b)
		_ = f.Close()
	}
	if err != nil {
		t.Error(err)
	}
}

// walkStrings visits every string of a JSON document, names of keys included.
func walkStrings(path string, v any, visit func(path, s string)) {
	switch x := v.(type) {
	case string:
		visit(path, x)
	case []any:
		for i, e := range x {
			walkStrings(fmt.Sprintf("%s[%d]", path, i), e, visit)
		}
	case map[string]any:
		for k, e := range x {
			visit(path+" key", k)
			walkStrings(path+"."+k, e, visit)
		}
	case float64:
		visit(path, fmt.Sprintf("%.0f", x))
	}
}
