package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/sampler"
)

// One forgotten transaction and 70 clients on a real server: one message, which ends
// up naming the transaction. The limits are short so that it does not take minutes.
func TestIntegration_forgottenTransactionIsOneProblem(t *testing.T) {
	dsn := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if dsn == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	open := func() *pggo.Conn {
		c, err := pggo.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() }) //nolint:errcheck // test
		return c
	}
	holder := open()
	run := func(sqls ...string) {
		t.Helper()
		for _, sql := range sqls {
			if _, err := holder.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
	}
	run(`DROP TABLE IF EXISTS pgbot_link_test`, `CREATE TABLE pgbot_link_test(id int PRIMARY KEY, n int)`, `INSERT INTO pgbot_link_test VALUES (1, 0)`)
	run(`BEGIN`, `UPDATE pgbot_link_test SET n = 1`)
	const clients = 70 // 2,485 pairs in each look, more than the collector takes
	done := make(chan error, clients)
	for range clients {
		c := open()
		go func() { _, err := c.Exec(ctx, `UPDATE pgbot_link_test SET n = n + 1`); done <- err }()
	}

	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	var log []string
	num := func(v float64) *float64 { return &v }
	sec := func(v int) *int { return &v }
	w := &Watcher{History: s, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }, Rules: []incident.Override{
		{Kind: incident.Blocking, Threshold: num(2)},
		{Kind: incident.Saturation, Threshold: num(0.2), Recover: num(0.15), ForSeconds: sec(1), RecoverForSeconds: sec(1)},
		{Kind: incident.IdleInTx, Threshold: num(10), Recover: num(1)}}}
	collect := func(d time.Duration) {
		t.Helper()
		c, err := sampler.New(sampler.Config{Mode: "custom", CollectorID: "test", Sinks: []sampler.Sink{s, w}, Cadence: sampler.Cadence{Activity: time.Second},
			Fingerprint: func(*conn.Target) string { return "fp" },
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
	collect(5 * time.Second)
	time.Sleep(5 * time.Second)
	collect(5 * time.Second)
	run(`ROLLBACK`)
	for range clients {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.Report(history.Options{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Section: "incidents", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	roles, messages := map[string]string{}, map[string]bool{}
	for _, in := range r.Incidents {
		roles[in.Kind], messages[in.Message] = in.Role, true
		var links []incident.Link
		if err := json.Unmarshal(in.Links, &links); err != nil || len(links) == 0 {
			t.Errorf("%s has no links: %v", in.Kind, err)
		}
		if strings.Contains(string(in.Links), "pgbot_link_test") {
			t.Errorf("SQL in the links: %s", in.Links)
		}
	}
	if roles[incident.IdleInTx] != incident.RoleCause || roles[incident.Blocking] != incident.RoleSymptom || roles[incident.Saturation] != incident.RoleSymptom || len(messages) != 1 {
		for _, in := range r.Incidents {
			t.Logf("%s opened %s: %s", in.Kind, in.OpenedAt.Format(time.RFC3339Nano), in.Links)
		}
		t.Errorf("roles %v, %d messages\n%s", roles, len(messages), strings.Join(log, "\n"))
	}
	opened := 0
	for _, l := range log {
		if strings.HasPrefix(l, "incident opened") {
			opened++
		}
	}
	if opened != 1 || !strings.Contains(strings.Join(log, "\n"), "70 sessions blocked by backend ") {
		t.Errorf("%d messages were opened:\n%s", opened, strings.Join(log, "\n"))
	}
	run(`DROP TABLE pgbot_link_test`)
}
