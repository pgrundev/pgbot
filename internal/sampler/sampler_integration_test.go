package sampler_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/push"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pggo"
)

type capture struct {
	mu sync.Mutex
	bs []telemetry.Batch
}

func (c *capture) Write(_ context.Context, e sampler.Envelope) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bs = append(c.bs, *e.Batch)
	return nil
}

// lab makes two databases and a restricted monitoring role on the test server.
func lab(t *testing.T) (admin string, dsn func(user, db string) string) {
	t.Helper()
	admin = os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if admin == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run integration tests")
	}
	cfg, err := pggo.ParseConfig(admin)
	if err != nil {
		t.Fatal(err)
	}
	dsn = func(user, db string) string {
		return fmt.Sprintf("host=%s port=%d user=%s password=pgbot_mt dbname=%s sslmode=prefer", cfg.Host, cfg.Port, user, db)
	}
	exec(t, admin, `DROP DATABASE IF EXISTS pgbot_mt_a WITH (FORCE)`, `DROP DATABASE IF EXISTS pgbot_mt_b WITH (FORCE)`,
		`DROP ROLE IF EXISTS pgbot_mt_ro`, `DROP ROLE IF EXISTS pgbot_mt_app`,
		`CREATE ROLE pgbot_mt_ro LOGIN PASSWORD 'pgbot_mt'`, `GRANT pg_monitor TO pgbot_mt_ro`,
		`CREATE ROLE pgbot_mt_app LOGIN PASSWORD 'pgbot_mt'`,
		`CREATE DATABASE pgbot_mt_a OWNER pgbot_mt_app`, `CREATE DATABASE pgbot_mt_b OWNER pgbot_mt_app`)
	t.Cleanup(func() {
		exec(t, admin, `DROP DATABASE IF EXISTS pgbot_mt_a WITH (FORCE)`, `DROP DATABASE IF EXISTS pgbot_mt_b WITH (FORCE)`,
			`DROP ROLE IF EXISTS pgbot_mt_ro`, `DROP ROLE IF EXISTS pgbot_mt_app`)
	})
	c := open(t, admin, "pgbot_mt_a")
	if _, err := c.Exec(context.Background(), `CREATE EXTENSION pg_stat_statements`); err != nil {
		t.Fatal(err)
	}
	return admin, dsn
}

func open(t *testing.T, dsn, db string) *pggo.Conn {
	t.Helper()
	cfg, err := pggo.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if db != "" {
		cfg.Database = db
	}
	c, err := pggo.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func exec(t *testing.T, dsn string, stmts ...string) {
	t.Helper()
	c := open(t, dsn, "")
	defer c.Close()
	for _, s := range stmts {
		if _, err := c.Exec(context.Background(), s); err != nil {
			t.Fatalf("%.40s: %v", s, err)
		}
	}
}

func start(t *testing.T, dsn string, sinks ...sampler.Sink) (stop func()) {
	t.Helper()
	s, err := sampler.New(sampler.Config{Mode: "custom", CollectorID: "test", Sinks: sinks,
		Cadence:     sampler.Cadence{Activity: time.Second, Throughput: 2 * time.Second, Statements: 2 * time.Second, Relations: 5 * time.Second},
		Fingerprint: func(*conn.Target) string { return "fp" },
		Connect: func(ctx context.Context) (*conn.Target, error) {
			return conn.ConnectLimited(ctx, dsn, conn.Limits{MaxConns: sampler.PoolSize, StatementTimeout: sampler.QueryLimit})
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run: %v", err)
		}
	}
}

// One database is watched by a restricted role while its neighbour is busy: the
// blocking chain survives its sessions, and nothing of the neighbour, no literal
// and no statement of PGBot itself reaches the output or the disk.
func TestIntegration_collectsOneDatabasePrivately(t *testing.T) {
	_, dsn := lab(t)
	appA, appB := dsn("pgbot_mt_app", "pgbot_mt_a"), dsn("pgbot_mt_app", "pgbot_mt_b")
	exec(t, appA, `CREATE TABLE accounts (id int PRIMARY KEY, note text)`, `INSERT INTO accounts SELECT g, 'x' FROM generate_series(1, 3) g`)
	exec(t, appB, `CREATE TABLE neighbour_canary (id int, note text)`)

	dir := t.TempDir()
	path := filepath.Join(dir, "history.db")
	hist, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	cap := &capture{}
	// The receiver is down, so that every batch stays in the spool.
	spool := filepath.Join(dir, "spool")
	out, err := push.New(push.Config{Base: "http://127.0.0.1:1", Token: "canary-a-token", Dir: spool, MaxBytes: 1 << 20, MaxAge: time.Hour, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Start("fp"); err != nil {
		t.Fatal(err)
	}
	stop := start(t, dsn("pgbot_mt_ro", "pgbot_mt_a"), hist, cap, out)
	time.Sleep(1500 * time.Millisecond)

	ctx := context.Background()
	a, b, c, busy, other := open(t, appA, ""), open(t, appA, ""), open(t, appA, ""), open(t, appA, ""), open(t, appB, "")
	for _, s := range []string{`BEGIN`, `UPDATE accounts SET note = 'canary-a-literal' WHERE id = 1`} {
		if _, err := a.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for _, s := range []string{`BEGIN`, `UPDATE accounts SET note = 'canary-a-literal' WHERE id = 2`, `UPDATE accounts SET note = 'canary-a-literal' WHERE id = 1`, `ROLLBACK`} {
			_, _ = b.Exec(ctx, s)
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(500 * time.Millisecond)
		_, _ = c.Exec(ctx, `UPDATE accounts SET note = 'canary-a-literal' WHERE id = 2`)
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_, _ = busy.Exec(ctx, fmt.Sprintf(`SELECT count(*) /* canary-a-literal */ FROM accounts WHERE note <> 'canary-a-literal-%d'`, i))
			time.Sleep(30 * time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			_, _ = other.Exec(ctx, `SELECT pg_sleep(1), 'canary-b-literal' FROM (SELECT count(*) FROM neighbour_canary) x`)
		}
	}()
	time.Sleep(5 * time.Second)
	if _, err := a.Exec(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	mon := open(t, dsn("pgbot_mt_ro", "pgbot_mt_a"), "") // stands for PGBot's pooler and inspection transactions
	for _, x := range []*pggo.Conn{busy, mon} {
		for range 20 {
			_, _ = x.Exec(ctx, `BEGIN`)
			_, _ = x.Exec(ctx, `COMMIT`)
		}
	}
	for _, x := range []*pggo.Conn{a, b, c} {
		x.Close() // the evidence must outlive the sessions
	}
	time.Sleep(3 * time.Second)
	stop()

	r, err := hist.Report(history.Options{From: time.Now().Add(-5 * time.Minute), To: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var chain *history.BlockChain
	for i := range r.Blocking {
		if r.Blocking[i].Waiters == 2 {
			chain = &r.Blocking[i]
		}
	}
	if chain == nil {
		t.Fatalf("no C → B → A chain in %+v", r.Blocking)
	}
	root := chain.Root
	if root.State != "idle in transaction" || len(root.Waiters) != 1 || len(root.Waiters[0].Waiters) != 1 || !strings.Contains(root.LastSeenSQL, "UPDATE accounts") {
		t.Errorf("chain root %+v", root)
	}
	if r.Load == nil || r.Load.AAS == nil || *r.Load.AAS <= 0 || r.Waits[0].Class != "Lock" {
		t.Errorf("load %+v waits %+v", r.Load, r.Waits)
	}
	// PGBot's role commits too. That must not hide the application's own.
	all, err := hist.Report(history.Options{From: r.Range.From, To: r.Range.To, Section: "queries", All: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	begins := int64(0)
	for _, q := range all.Queries.Top {
		if strings.EqualFold(q.Text, "BEGIN") && q.Calls != nil {
			begins += *q.Calls
		}
	}
	// 22 were issued. Before PostgreSQL 17 the two seen first only set the base.
	if begins < 20 || begins > 22 {
		t.Errorf("%d BEGINs counted, want the application's 20 to 22 and not the monitoring role's 20 more", begins)
	}
	found := false
	for _, q := range r.Queries.Top {
		found = found || strings.HasPrefix(q.Text, "SELECT count(*)") && q.Calls != nil && *q.Calls > 100
	}
	if !found {
		t.Errorf("the application's own statement is missing: %+v", r.Queries.Top)
	}

	report, _ := json.Marshal(r)
	docs := map[string][]byte{"history": report}
	for i, b := range cap.bs {
		if err := b.Validate(); err != nil {
			t.Errorf("batch %d: %v", i, err)
		}
		raw, _ := json.Marshal(b)
		docs["ndjson"] = append(docs["ndjson"], raw...)
	}
	hist.Close()
	files, _ := filepath.Glob(filepath.Join(dir, "history.db*"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		docs[filepath.Base(f)] = raw
	}
	out.Close(0)
	waiting, _ := filepath.Glob(filepath.Join(spool, "fp", "*.gz"))
	for _, f := range waiting {
		z, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := gzip.NewReader(z)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		docs["spool"] = append(docs["spool"], raw...)
		z.Close()
	}
	if len(docs["spool"]) == 0 {
		t.Error("the spool is empty: the check would prove nothing")
	}
	for name, raw := range docs {
		if len(raw) == 0 && !strings.Contains(name, "-") {
			t.Errorf("%s is empty: the check would prove nothing", name)
		}
		for _, bad := range []string{"canary-a", "canary-b", "neighbour_canary", "pgbot_mt_b", "pgbot_mt_app", "pgbot_mt_ro", "/* pgbot", "pg_stat_activity", "127.0.0.1"} {
			if strings.Contains(string(raw), bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
}

// A role that cannot see other sessions must not report an idle database.
func TestIntegration_hiddenSessionsAreNotIdle(t *testing.T) {
	admin, dsn := lab(t)
	exec(t, admin, `REVOKE pg_monitor FROM pgbot_mt_ro`)
	busy := open(t, dsn("pgbot_mt_app", "pgbot_mt_a"), "")
	go func() { _, _ = busy.Exec(context.Background(), `SELECT pg_sleep(4)`) }()
	cap := &capture{}
	stop := start(t, dsn("pgbot_mt_ro", "pgbot_mt_a"), cap)
	time.Sleep(3500 * time.Millisecond)
	stop()
	if len(cap.bs) == 0 {
		t.Fatal("no batch")
	}
	for _, b := range cap.bs {
		if b.Coverage.CoveredSeconds > 0 {
			t.Errorf("claimed %vs of coverage without being able to see sessions", b.Coverage.CoveredSeconds)
		}
		if len(b.Collectors) == 0 || b.Collectors[0].Status != telemetry.StatusDenied {
			t.Errorf("status %+v", b.Collectors)
		}
	}
}

// The refusal does not come and go with the sessions that are hidden; it ends
// when the role may see them.
func TestIntegration_missingPrivilegeIsSteady(t *testing.T) {
	admin, dsn := lab(t)
	exec(t, admin, `REVOKE pg_monitor FROM pgbot_mt_ro`)
	busy := open(t, dsn("pgbot_mt_app", "pgbot_mt_a"), "")
	seen := make(chan string, 100)
	smp, err := sampler.New(sampler.Config{Mode: "custom", CollectorID: "test", Cadence: sampler.Cadence{Activity: time.Second},
		Fingerprint: func(*conn.Target) string { return "fp" },
		Connect: func(ctx context.Context) (*conn.Target, error) {
			return conn.ConnectLimited(ctx, dsn("pgbot_mt_ro", "pgbot_mt_a"), conn.Limits{MaxConns: 2})
		},
		OnStatus: func(c telemetry.CollectorStatus) {
			if c.Name == "activity" {
				seen <- c.Status
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- smp.Run(ctx) }()
	defer func() { cancel(); <-done }()
	next := func(d time.Duration) string {
		select {
		case s := <-seen:
			return s
		case <-time.After(d):
			return ""
		}
	}
	if got := next(10 * time.Second); got != telemetry.StatusDenied {
		t.Fatalf("got %q", got)
	}
	busy.Close()
	if got := next(4 * time.Second); got != "" {
		t.Errorf("alone in the database, the status became %q", got)
	}
	exec(t, admin, `GRANT pg_monitor TO pgbot_mt_ro`)
	if got := next(10 * time.Second); got != telemetry.StatusOK {
		t.Errorf("after the grant: %q", got)
	}
}

// proxy forwards to the test server until it is cut.
type proxy struct {
	net.Listener
	mu    sync.Mutex
	down  bool
	conns []net.Conn
}

func (p *proxy) cut(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *proxy) serve(to string) {
	for {
		in, err := p.Accept()
		if err != nil {
			return
		}
		out, err := net.Dial("tcp", to)
		p.mu.Lock()
		if p.down || err != nil {
			in.Close()
		} else {
			p.conns = append(p.conns, in, out)
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
		p.mu.Unlock()
	}
}

// While the source is unreachable nothing is covered: the outage is a gap with a
// reason, and neither idle time nor a counter jump afterwards.
func TestIntegration_outageIsAGap(t *testing.T) {
	admin, dsn := lab(t)
	cfg, err := pggo.ParseConfig(admin)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p := &proxy{Listener: l}
	go p.serve(net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port)))
	appA := dsn("pgbot_mt_app", "pgbot_mt_a")
	exec(t, appA, `CREATE TABLE outage (id int)`)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	hist, err := history.Open(filepath.Join(t.TempDir(), "history.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer hist.Close()
	cap := &capture{}
	stop := start(t, fmt.Sprintf("host=127.0.0.1 port=%s user=pgbot_mt_ro password=pgbot_mt dbname=pgbot_mt_a sslmode=disable", port), hist, cap)
	time.Sleep(4 * time.Second)
	p.cut(true)
	time.Sleep(6 * time.Second)
	p.cut(false)
	time.Sleep(12 * time.Second) // longer than any backoff that 6 s can build up
	stop()
	var wall, covered float64
	var failed, missed int
	for i, b := range cap.bs {
		if err := b.Validate(); err != nil {
			t.Errorf("batch %d: %v", i, err)
		}
		wall += b.Coverage.WallSeconds
		covered += b.Coverage.CoveredSeconds
		failed += b.Coverage.FailedPolls
		missed += b.Coverage.MissedPolls
	}
	if gap := wall - covered; gap < 4 || gap > 16 || covered < 6 || failed == 0 || missed == 0 {
		t.Errorf("wall %.1f covered %.1f failed %d missed %d", wall, covered, failed, missed)
	}
	last := cap.bs[len(cap.bs)-1]
	if last.Collectors[0].Status != telemetry.StatusOK {
		t.Errorf("no recovery: %+v", last.Collectors)
	}
}
