package conn

import (
	"context"
	"os"
	"testing"

	"github.com/pgrundev/pggo"
)

// pgbot's own queries run without JIT; a transaction that shows the server's
// configuration, or runs a user's statement, gets the server's setting back.
func TestIntegration_jitIsOffForOwnQueriesOnly(t *testing.T) {
	dsn := os.Getenv("PGBOT_TEST_DSN")
	if dsn == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	ctx := context.Background()
	target, err := Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	read := func(tx *pggo.Tx) (now, server string) {
		if err := tx.QueryRow(ctx, "SELECT current_setting('jit'), reset_val FROM pg_settings WHERE name = 'jit'").Scan(&now, &server); err != nil {
			t.Fatal(err)
		}
		return now, server
	}
	for range 2 { // the second transaction shows that nothing was left behind
		err = target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
			if now, _ := read(tx); now != "off" {
				t.Errorf("jit = %s in pgbot's transaction", now)
			}
			if err := UnpinLocal(ctx, tx); err != nil {
				return err
			}
			if now, server := read(tx); now != server {
				t.Errorf("jit = %s after unpinning, the server has %s", now, server)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
