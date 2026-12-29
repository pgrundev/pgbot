package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pggo"
)

// fixtureDB creates a database this test owns, runs the statements in it and
// drops it afterwards. It skips without PGBOT_TEST_SUPERUSER_DSN, below minVersion,
// or when an extension a statement creates is not installed on the server.
func fixtureDB(t *testing.T, minVersion int, stmts ...string) (dsn string, admin *pggo.Conn) {
	t.Helper()
	super := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if super == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run this integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	root, err := pggo.Connect(ctx, super)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	var version int
	if err := root.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < minVersion {
		_ = root.Close()
		t.Skipf("needs PostgreSQL %d+", minVersion/10000)
	}
	// The counter keeps parallel tests apart: macOS clocks tick in microseconds,
	// so two of them could read the same UnixNano.
	name := fmt.Sprintf("pgbot_fixture_%d_%d", time.Now().UnixNano(), fixtureSeq.Add(1))
	if _, err := root.Exec(ctx, `CREATE DATABASE `+conn.QuoteIdent(name)); err != nil {
		t.Fatalf("create fixture database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := root.Exec(ctx, `DROP DATABASE `+conn.QuoteIdent(name)+` WITH (FORCE)`); err != nil {
			t.Errorf("remove owned fixture database: %v", err)
		}
		_ = root.Close()
	})
	dsn = swapDatabase(t, super, name)
	admin, err = pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("fixture connect: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	if version < 150000 { // there a session reports its counters by itself, at most twice a second
		if _, err := admin.Exec(ctx, `CREATE FUNCTION pg_stat_force_next_flush() RETURNS void LANGUAGE sql AS 'SELECT pg_sleep(1)'`); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range stmts {
		if _, err := admin.Exec(ctx, s); err != nil {
			if strings.Contains(s, "CREATE EXTENSION") && strings.Contains(err.Error(), "is not available") {
				t.Skipf("extension missing on this server: %s", s)
			}
			t.Fatalf("fixture statement %.80q: %v", s, err)
		}
	}
	return dsn, admin
}

var fixtureSeq atomic.Int64
