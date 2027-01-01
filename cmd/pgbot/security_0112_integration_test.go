package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pggo"
)

// securityDB creates a database of its own and returns its DSN and a connection.
func securityDB(t *testing.T, stmts ...string) (context.Context, string, *pggo.Conn) {
	t.Helper()
	super := os.Getenv("PGBOT_TEST_SUPERUSER_DSN")
	if super == "" {
		t.Skip("set PGBOT_TEST_SUPERUSER_DSN to run the security regression tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	admin, err := pggo.Connect(ctx, super)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("pgbot_sec_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	dsn := swapDatabase(t, super, name)
	db, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		if _, err := admin.Exec(context.Background(), `DROP DATABASE `+name+` WITH (FORCE)`); err != nil {
			t.Errorf("drop the fixture: %v", err)
		}
		_ = admin.Close()
		cancel()
	})
	for _, s := range stmts {
		if _, err := db.Exec(ctx, s); err != nil {
			if strings.Contains(err.Error(), "is not available") || strings.Contains(err.Error(), "extension control file") {
				t.Skipf("%s: %v", s, err)
			}
			t.Fatalf("%s: %v", s, err)
		}
	}
	return ctx, dsn, db
}

// What a user sees of another session, from the built program.
func TestIntegration_activityMasksOddQuotes(t *testing.T) {
	ctx, dsn, db := securityDB(t)
	bin := filepath.Join(t.TempDir(), "pgbot")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	done := make(chan error, 1)
	go func() {
		_, err := db.Exec(ctx, `SELECT pg_sleep(6) AS "it's", 'CANARY_VALUE' AS v`)
		done <- err
	}()
	time.Sleep(time.Second)
	out, err := exec.CommandContext(ctx, bin, "activity", dsn).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "pg_sleep") || strings.Contains(string(out), "CANARY") {
		t.Errorf("%v\n%s", err, out)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
