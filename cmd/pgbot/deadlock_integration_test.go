package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pggo"
)

// Two sessions lock the same two rows in opposite order. PostgreSQL cancels one,
// and the next run, compared with the stored one, reports exactly that.
func TestIntegration_deadlockSinceThePreviousRun(t *testing.T) {
	dsn, a := fixtureDB(t, 0, `CREATE TABLE acct (id int PRIMARY KEY, v int)`, `INSERT INTO acct VALUES (1,0),(2,0)`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	store := t.TempDir() + "/s.db"
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	deadlocks := func(c *model.Context) *model.Finding {
		for i, f := range c.Findings {
			if f.ID == "deadlocks" {
				return &c.Findings[i]
			}
		}
		return nil
	}
	if f := deadlocks(gatherWith(t, dsn, inspectFlags{storePath: store})); f != nil {
		t.Errorf("first run: %+v", f)
	}

	for c, id := range map[*pggo.Conn]int{a: 1, b: 2} {
		mustExec(t, ctx, c, `SET deadlock_timeout = '200ms'`, `BEGIN`)
		if _, err := c.Exec(ctx, `UPDATE acct SET v = v + 1 WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	errs := make(chan error, 2)
	for c, id := range map[*pggo.Conn]int{a: 2, b: 1} {
		go func() {
			_, err := c.Exec(ctx, `UPDATE acct SET v = v + 1 WHERE id = $1`, id)
			if _, rerr := c.Exec(ctx, `ROLLBACK`); err == nil {
				err = rerr
			}
			errs <- err
		}()
	}
	victims := 0
	for range 2 {
		if err := <-errs; err != nil {
			if !strings.Contains(err.Error(), "40P01") {
				t.Fatal(err)
			}
			victims++
		}
	}
	if victims != 1 {
		t.Fatalf("%d sessions were cancelled, want 1", victims)
	}

	// An idle session hands its counters over up to ten seconds late.
	for range 15 {
		var n int64
		if err := a.QueryRow(ctx, `SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			break
		}
		time.Sleep(time.Second)
	}
	f := deadlocks(gatherWith(t, dsn, inspectFlags{storePath: store}))
	if f == nil || f.Severity != model.SeverityInfo || !strings.HasPrefix(f.Title, "1 deadlock(s)") || !strings.Contains(f.Evidence[0], "counter 0 → 1") {
		t.Fatalf("one real deadlock: %+v", f)
	}
	if f := deadlocks(gatherWith(t, dsn, inspectFlags{storePath: store})); f != nil {
		t.Errorf("nothing new happened, yet: %+v", f)
	}
}
