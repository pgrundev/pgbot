package conn

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/pgrundev/pggo"
)

func TestIsRefusedStartupParam(t *testing.T) {
	if !isRefusedStartupParam(errors.New(`FATAL: unsupported startup parameter: default_transaction_read_only (SQLSTATE 08P01)`)) {
		t.Error("PgBouncer's refusal not recognised")
	}
	for _, e := range []error{nil, errors.New("password authentication failed"), errors.New("connection refused")} {
		if isRefusedStartupParam(e) {
			t.Errorf("%v misread as a refused startup parameter", e)
		}
	}
}

// Through a transaction pooler pgbot must leave nothing on the shared server
// connections: before the fix, one `pgbot inspect` through PgBouncer left
// default_transaction_read_only=on and statement_timeout=15s on a server
// connection, and 2 of 30 application INSERTs then failed as read-only.
// PGBOT_POOLER_TEST_DSNS: comma-separated DSNs through transaction poolers
// (e.g. PgBouncer default, and one with ignore_startup_parameters).
func TestIntegration_poolerSessionsAreLeftUntouched(t *testing.T) {
	list := os.Getenv("PGBOT_POOLER_TEST_DSNS")
	if list == "" {
		t.Skip("set PGBOT_POOLER_TEST_DSNS (DSNs through transaction poolers) to run")
	}
	ctx := context.Background()
	for _, dsn := range strings.Split(list, ",") {
		target, err := Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect through pooler: %v", err)
		}
		if !target.Pooler.SharedSessions || !target.Pooler.Detected {
			t.Errorf("pooler not recognised as shared sessions: %+v", target.Pooler)
		}
		for i := 0; i < 20; i++ {
			err := target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
				var st string
				if err := tx.QueryRow(ctx, "SELECT current_setting('statement_timeout')").Scan(&st); err != nil {
					return err
				}
				if st != "15s" {
					t.Errorf("statement_timeout inside pgbot's transaction = %q, want 15s", st)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("ReadOnlyTx: %v", err)
			}
			werr := target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
				_, err := tx.Exec(ctx, "CREATE TEMP TABLE pgbot_must_fail(x int)")
				return err
			})
			if werr == nil || !strings.Contains(werr.Error(), "read-only") {
				t.Errorf("a write inside pgbot's transaction was not refused as read-only: %v", werr)
			}
		}
		target.Close()

		// Many concurrent application clients, so they land on every server connection.
		cfg, err := pggo.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := 0; i < 25; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := pggo.ConnectConfig(ctx, cfg.Copy())
				if err != nil {
					t.Errorf("app connect: %v", err)
					return
				}
				defer c.Close()
				var ro, st, lt string
				if err := c.QueryRow(ctx, "SELECT current_setting('default_transaction_read_only'), current_setting('statement_timeout'), current_setting('lock_timeout')").Scan(&ro, &st, &lt); err != nil {
					t.Errorf("app read: %v", err)
					return
				}
				if ro != "off" || st != "0" || lt != "0" {
					t.Errorf("pgbot's settings leaked into an application session: read_only=%s statement_timeout=%s lock_timeout=%s", ro, st, lt)
				}
			}()
		}
		wg.Wait()
	}
}

// Directly on PostgreSQL the session pins stay as they were.
func TestIntegration_directSessionsKeepPins(t *testing.T) {
	d := os.Getenv("PGBOT_TEST_DSN")
	if d == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	ctx := context.Background()
	target, err := Connect(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if target.Pooler.SharedSessions {
		t.Fatalf("direct PostgreSQL misread as a pooler: %+v", target.Pooler)
	}
	var ro, st string
	if err := target.Pool.QueryRow(ctx, "SELECT current_setting('default_transaction_read_only'), current_setting('statement_timeout')").Scan(&ro, &st); err != nil {
		t.Fatal(err)
	}
	if ro != "on" || st != "15s" {
		t.Errorf("session pins: read_only=%s statement_timeout=%s", ro, st)
	}
}

func TestIsOutOfSlots(t *testing.T) {
	for _, m := range []string{
		"connect to 127.0.0.1:55419: FATAL: remaining connection slots are reserved for roles with the SUPERUSER attribute (SQLSTATE 53300)",
		"FATAL: sorry, too many clients already (SQLSTATE 53300)",
	} {
		if !isOutOfSlots(errors.New(m)) {
			t.Errorf("not recognised: %s", m)
		}
	}
	for _, e := range []error{nil, errors.New("connection refused"), errors.New("password authentication failed")} {
		if isOutOfSlots(e) {
			t.Errorf("misread as out of slots: %v", e)
		}
	}
}
