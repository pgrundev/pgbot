package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// A real lock wait, from the server to `pgbot history incidents`.
func TestIntegration_realBlockingBecomesAnIncident(t *testing.T) {
	dsn := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if dsn == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	open := func() *pggo.Conn {
		c, err := pggo.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	holder, waiter := open(), open()
	const lock = `SELECT pg_advisory_xact_lock(620260)`
	for _, sql := range []string{`BEGIN`, lock} {
		if _, err := holder.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	waited := make(chan error, 1)
	go func() { _, err := waiter.Exec(ctx, lock); waited <- err }()

	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	var log []string
	short := 2.0
	w := &Watcher{History: s, Rules: []incident.Override{{Kind: incident.Blocking, Threshold: &short}}, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }}
	usable := false
	collect := func(d time.Duration) {
		t.Helper()
		c, err := sampler.New(sampler.Config{Mode: "custom", CollectorID: "test", Sinks: []sampler.Sink{s, w}, Cadence: sampler.Cadence{Activity: time.Second},
			Fingerprint: func(*conn.Target) string { return "fp" },
			OnBatch: func(b *telemetry.Batch, _ error) {
				usable = usable || slices.ContainsFunc(b.Metrics, func(m telemetry.Metric) bool { return m.Name == "pg_connections_usable" && m.Value > 0 })
			},
			Connect: func(ctx context.Context) (*conn.Target, error) {
				return conn.ConnectLimited(ctx, dsn, conn.Limits{MaxConns: sampler.PoolSize, StatementTimeout: sampler.QueryLimit})
			}})
		if err != nil {
			t.Fatal(err)
		}
		run, stop := context.WithTimeout(ctx, d)
		defer stop()
		if err := c.Run(run); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(3 * time.Second)
	collect(4 * time.Second)
	if _, err := holder.Exec(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	collect(4 * time.Second)

	r, err := s.Report(history.Options{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Section: "incidents"})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Incidents, func(x history.Incident) bool { return x.Kind == incident.Blocking })
	if i < 0 || r.Incidents[i].ResolvedReason != incident.Recovered || !strings.HasPrefix(r.Incidents[i].Title, "1 session blocked by backend ") || strings.Contains(string(r.Incidents[i].Evidence), "advisory_xact") {
		t.Errorf("%+v\n%s", r.Incidents, strings.Join(log, "\n"))
	}
	if len(log) < 2 || !usable {
		t.Errorf("log %q, pg_connections_usable seen: %v", log, usable)
	}
}

// archive_command = '/bin/false' on a real server: one message when archiving fails,
// however long it goes on, and one when it works again.
func TestIntegration_failedArchivingIsReportedOnceAndResolved(t *testing.T) {
	dsn := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if dsn == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	admin, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close() //nolint:errcheck // test
	var mode, source, was string
	if err := admin.QueryRow(ctx, `SELECT current_setting('archive_mode'), (SELECT source FROM pg_settings WHERE name = 'archive_command'), coalesce((SELECT setting FROM pg_file_settings WHERE name = 'archive_command' AND sourcefile LIKE '%postgresql.auto.conf'), '')`).Scan(&mode, &source, &was); err != nil {
		t.Fatal(err)
	}
	if mode == "off" || source == "command line" {
		t.Skip("needs a server with archive_mode = on, and archive_command not on its command line")
	}
	command := func(ctx context.Context, sql string) {
		t.Helper()
		for _, q := range []string{sql, `SELECT pg_reload_conf()`} {
			if _, err := admin.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	literal := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if was == "" {
			command(ctx, `ALTER SYSTEM RESET archive_command`)
			return
		}
		command(ctx, `ALTER SYSTEM SET archive_command = `+literal(was))
	}()
	failures := func() (n int64, failing bool) {
		t.Helper()
		if err := admin.QueryRow(ctx, `SELECT failed_count, coalesce(last_failed_time > coalesce(last_archived_time, '-infinity'), false) FROM pg_stat_archiver`).Scan(&n, &failing); err != nil {
			t.Fatal(err)
		}
		return n, failing
	}
	// segment ends a WAL file, which also wakes the archiver.
	segment := func() {
		t.Helper()
		if _, err := admin.Exec(ctx, `SELECT pg_logical_emit_message(false, 'pgbot', 'x'), pg_switch_wal()`); err != nil {
			t.Fatal(err)
		}
	}
	until := func(what string, done func() bool) {
		t.Helper()
		for start := time.Now(); !done(); time.Sleep(time.Second) {
			if time.Since(start) > 90*time.Second {
				t.Fatalf("the server did not come to this: %s", what)
			}
			segment()
		}
	}

	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	var log []string
	// Shorter than the ten minutes of the rule, longer than a pause of the archiver
	// that segment() wakes every second.
	soon := 8
	w := &Watcher{History: s, Rules: []incident.Override{{Kind: incident.ArchiveFailures, RecoverForSeconds: &soon}}, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }}
	collect := func(d time.Duration) {
		t.Helper()
		c, err := sampler.New(sampler.Config{Mode: "custom", CollectorID: "test", Sinks: []sampler.Sink{s, w}, Cadence: sampler.Cadence{Activity: time.Second, Throughput: time.Second},
			Fingerprint: func(*conn.Target) string { return "fp" },
			Connect: func(ctx context.Context) (*conn.Target, error) {
				return conn.ConnectLimited(ctx, dsn, conn.Limits{MaxConns: sampler.PoolSize, StatementTimeout: sampler.QueryLimit})
			}})
		if err != nil {
			t.Fatal(err)
		}
		run, stop := context.WithTimeout(ctx, d)
		defer stop()
		ended := make(chan error, 1)
		go func() { ended <- c.Run(run) }()
		for {
			select {
			case err := <-ended:
				if err != nil {
					t.Fatal(err)
				}
				return
			case <-time.After(time.Second):
				segment()
			}
		}
	}
	command(ctx, `ALTER SYSTEM SET archive_command = '/bin/false'`)
	before, _ := failures()
	until("archiving fails", func() bool { n, failing := failures(); return failing && n > before })
	for range 4 { // each run ends with a batch of its own
		collect(32 * time.Second)
	}
	opened := slices.Clone(log)
	command(ctx, `ALTER SYSTEM SET archive_command = '/bin/true'`)
	until("archiving works", func() bool { _, failing := failures(); return !failing })
	collect(15 * time.Second)

	if len(opened) != 1 || !strings.HasPrefix(opened[0], "incident opened [critical] WAL archiving fails: ") {
		t.Errorf("while it failed: %q", opened)
	}
	if len(log) != 2 || log[1] != "incident resolved [critical] WAL archiving fails: 0 failed attempts (recovered)" {
		t.Errorf("in all: %q", log)
	}
}
