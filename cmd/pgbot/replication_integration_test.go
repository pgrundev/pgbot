package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/findings"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pggo"
)

func findingIDs(c *model.Context) string {
	var ids []string
	for _, f := range c.Findings {
		ids = append(ids, f.ID)
	}
	return strings.Join(ids, " ")
}

// A real physical standby of the superuser server. An idle, caught-up pair is at
// zero and raises nothing; paused replay shows as a distance on both sides; a
// role that may not see the positions gets a gap, not a zero.
func TestIntegration_physicalStandby(t *testing.T) {
	super, standbyDSN := os.Getenv("PGBOT_TEST_SUPERUSER_DSN"), os.Getenv("PGBOT_TEST_STANDBY_DSN")
	if super == "" || standbyDSN == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN and PGBOT_TEST_STANDBY_DSN (its streaming standby)")
	}
	ctx := context.Background()
	primary, err := pggo.Connect(ctx, super)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = primary.Close() }) // after the role is dropped
	standby, err := pggo.Connect(ctx, standbyDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = standby.Close() }()
	waitCaughtUp := func() {
		t.Helper()
		for range 100 {
			var ok bool
			if err := primary.QueryRow(ctx, `SELECT coalesce(bool_and(replay_lsn = pg_current_wal_lsn()), false) FROM pg_stat_replication`).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("the standby never caught up")
	}
	var p *model.Context
	for range 5 { // the server itself writes a little WAL now and then
		waitCaughtUp()
		time.Sleep(3 * time.Second) // idle: the last write is now in the past
		if p = gatherFixture(t, super); p.Replication != nil && len(p.Replication.Replicas) == 1 && p.Replication.Replicas[0].ReplayLagB == 0 {
			break
		}
	}
	if p.Replication == nil || len(p.Replication.Replicas) != 1 {
		t.Fatalf("primary sees %+v", p.Replication)
	}
	if r := p.Replication.Replicas[0]; r.State != "streaming" || r.SendLagB == nil || *r.SendLagB != 0 || r.ReplayLagB != 0 {
		t.Errorf("idle standby: %+v", r)
	}
	s := gatherFixture(t, standbyDSN)
	if s.Replication == nil || !s.Replication.IsReplica || s.Replication.ReplayBehindBytes == nil || *s.Replication.ReplayBehindBytes != 0 {
		t.Errorf("standby side: %+v", s.Replication)
	}
	for _, c := range []*model.Context{p, s} {
		if ids := findingIDs(c); strings.Contains(ids, "replica_") {
			t.Errorf("an idle pair raised a replication finding: %s", ids)
		}
	}
	// The default threshold is 1 GiB, more than a test should write.
	behind := func(c *model.Context, limit int64) *model.Finding {
		tun := findings.DefaultTunables()
		if limit > 0 {
			tun.ReplicaBehindBytes = limit
		}
		for _, f := range findings.ComputeWithTunables(c, tun) {
			if f.ID == "replica_behind" {
				return &f
			}
		}
		return nil
	}
	if f := behind(p, 1<<20); f != nil {
		t.Errorf("a caught-up standby is behind by the lowered limit: %+v", f)
	}

	repeat(t, standby, 1, `SELECT pg_wal_replay_pause()`, nil)
	defer func() {
		repeat(t, standby, 1, `SELECT pg_wal_replay_resume()`, nil)
		repeat(t, primary, 1, `DROP TABLE IF EXISTS standby_fill`, nil)
		waitCaughtUp()
	}()
	repeat(t, primary, 1, `CREATE TABLE standby_fill AS SELECT g, repeat('x', 500) FROM generate_series(1,50000) g`, nil)
	time.Sleep(2 * time.Second)
	p = gatherFixture(t, super)
	if r := p.Replication.Replicas[0]; r.ReplayLagB < 20<<20 {
		t.Errorf("paused replay is not visible on the primary: %+v", r)
	} else {
		lag := *r.SendLagB + r.ReplayLagB
		if f := behind(p, lag); f == nil || f.Severity != model.SeverityWarn || !strings.Contains(strings.Join(f.Evidence, " "), "mostly not replayed") {
			t.Errorf("%d bytes behind with that limit: %+v", lag, f)
		}
		if behind(p, lag+1) != nil || behind(p, 0) != nil {
			t.Errorf("%d bytes behind raised a finding below its limit", lag)
		}
	}
	s = gatherFixture(t, standbyDSN)
	if b := s.Replication.ReplayBehindBytes; b == nil || *b < 20<<20 {
		t.Errorf("paused replay is not visible on the standby: %v", b)
	}

	role := restrictedRole(t, primary)
	u, err := url.Parse(super)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "pw")
	c := gatherFixture(t, u.String())
	told := false
	for _, n := range c.NotChecked {
		told = told || n.Area == "replication"
	}
	if !told {
		t.Errorf("hidden positions must be listed as not checked: %+v, %+v", c.Replication, c.NotChecked)
	}
}

// A real logical subscription that keeps hitting a duplicate key.
func TestIntegration_subscriptionErrors(t *testing.T) {
	src, pub := fixtureDB(t, 150000, `CREATE TABLE items (id int PRIMARY KEY)`, `CREATE PUBLICATION p FOR TABLE items`)
	dst, sub := fixtureDB(t, 150000, `CREATE TABLE items (id int PRIMARY KEY)`, `INSERT INTO items VALUES (1)`)
	ctx := context.Background()
	slot := fmt.Sprintf("pgbot_test_%d", time.Now().UnixNano())
	if _, err := pub.Exec(ctx, `SELECT pg_create_logical_replication_slot('`+slot+`', 'pgoutput')`); err != nil {
		t.Skipf("logical replication is not available here: %v", err)
	}
	u, err := url.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	// Publisher and subscriber are one server, which reaches itself on 5432.
	local := fmt.Sprintf("host=127.0.0.1 port=5432 user=postgres password=pw dbname=%s", strings.TrimPrefix(u.Path, "/"))
	if v := os.Getenv("PGBOT_TEST_SELF_CONNINFO"); v != "" {
		local = v + " dbname=" + strings.TrimPrefix(u.Path, "/")
	}
	if _, err := sub.Exec(ctx, `CREATE SUBSCRIPTION s CONNECTION '`+local+`' PUBLICATION p WITH (create_slot = false, slot_name = '`+slot+`', copy_data = false)`); err != nil {
		t.Skipf("cannot subscribe: %v", err)
	}
	defer func() {
		for _, q := range []string{`ALTER SUBSCRIPTION s DISABLE`, `ALTER SUBSCRIPTION s SET (slot_name = NONE)`, `DROP SUBSCRIPTION s`} {
			repeat(t, sub, 1, q, nil)
		}
		for i := 0; ; i++ {
			_, err := pub.Exec(ctx, `SELECT pg_drop_replication_slot('`+slot+`')`)
			if err == nil {
				return
			}
			if i == 50 {
				t.Errorf("slot left behind: %v", err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	before := gatherFixture(t, dst)
	repeat(t, pub, 1, `INSERT INTO items VALUES (1)`, nil)
	time.Sleep(8 * time.Second)
	now := gatherFixture(t, dst)
	now.Baseline = before
	if err := computeFindings(now, inspectFlags{noStore: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(findingIDs(now), "subscription_errors") {
		t.Errorf("apply errors went unnoticed: %+v, findings %s", now.Replication, findingIDs(now))
	}
}
