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
