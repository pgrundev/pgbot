package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pggo"
)

// An old snapshot keeps back vacuum in its own database only. A session of
// another one was named as the reason for dead rows here.
func TestIntegration_horizonIsThisDatabases(t *testing.T) {
	dsn, _ := fixtureDB(t, 140000)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pids := map[string]string{}
	for name, d := range map[string]string{"here": dsn, "elsewhere": os.Getenv("PGBOT_TEST_SUPERUSER_DSN")} {
		c, err := pggo.Connect(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close() //nolint:errcheck // test cleanup
		if _, err := c.Exec(ctx, `BEGIN ISOLATION LEVEL REPEATABLE READ`); err != nil {
			t.Fatal(err)
		}
		var pid string
		if err := c.QueryRow(ctx, `SELECT pg_backend_pid()::text`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		pids[pid] = name
	}
	writer, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close() //nolint:errcheck // test cleanup
	for range 3 {        // ages are counted in transactions
		if _, err := writer.Exec(ctx, `SELECT txid_current()`); err != nil {
			t.Fatal(err)
		}
	}
	target, err := conn.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	c, err := collect.Run(ctx, target, collect.Options{Interval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, h := range c.Horizon.Holders {
		seen[pids[h.Holder]] = true
	}
	if !seen["here"] || seen["elsewhere"] {
		t.Errorf("holders %+v, sessions %v", c.Horizon.Holders, pids)
	}
}
