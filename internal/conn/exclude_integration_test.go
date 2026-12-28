package conn

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/pgrundev/pggo"
)

// Self-exclusion must key on backend PID, not the 'pgbot' application_name: a
// stranger's session that sets application_name='pgbot' stays visible
// (unspoofable), while every one of pgbot's own pool backends is dropped. The
// test checks specific PIDs, so it is immune to any other activity on the
// database (e.g. CI's concurrent write load).
func TestIntegration_excludeSelf_byPIDNotLabel(t *testing.T) {
	d := os.Getenv("PGBOT_TEST_DSN")
	if d == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	ctx := context.Background()
	target, err := Connect(ctx, d)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer target.Close()

	target.Warm(ctx) // register every one of our own backend PIDs up front
	own := target.self.list()
	if len(own) == 0 {
		t.Fatal("pool warmed but no own PIDs were captured")
	}

	// An impostor: an external connection labelled application_name='pgbot'.
	cfg, err := pggo.ParseConfig(d)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.RuntimeParams["application_name"] = "pgbot"
	imp, err := pggo.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("impostor connect: %v", err)
	}
	defer imp.Close()
	var impPID uint32
	if err := imp.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&impPID); err != nil {
		t.Fatalf("impostor pid: %v", err)
	}

	// Run the exact predicate the collectors use.
	sql := target.ExcludeSelf("SELECT pid FROM pg_stat_activity WHERE pid <> pg_backend_pid()")
	rows, err := target.Pool.Query(ctx, sql)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	visible := map[uint32]bool{}
	for rows.Next() {
		var pid uint32
		if err := rows.Scan(&pid); err != nil {
			t.Fatal(err)
		}
		visible[pid] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if !visible[impPID] {
		t.Errorf("external session labelled application_name='pgbot' (pid %d) must stay visible — exclude by PID, not label", impPID)
	}
	for _, p := range own {
		if visible[p] {
			t.Errorf("pgbot's own backend pid %d must be excluded", p)
		}
	}
}

// fakePIDProxy forwards one server's connections but rewrites the backend PID each
// session is told, as Neon's proxy does. The numbers are above int4's maximum.
func fakePIDProxy(t *testing.T, addr string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for fake := uint32(3_000_000_000); ; fake++ {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				server, err := net.Dial("tcp", addr)
				if err != nil {
					return
				}
				defer server.Close()
				go func() { _, _ = io.Copy(server, client); server.Close() }()
				for rewritten := false; !rewritten; { // one message at a time up to BackendKeyData
					head := make([]byte, 5)
					if _, err := io.ReadFull(server, head); err != nil {
						return
					}
					body := make([]byte, binary.BigEndian.Uint32(head[1:])-4)
					if _, err := io.ReadFull(server, body); err != nil {
						return
					}
					if rewritten = head[0] == 'K'; rewritten {
						binary.BigEndian.PutUint32(body, fake)
					}
					if _, err := client.Write(append(head, body...)); err != nil {
						return
					}
				}
				_, _ = io.Copy(client, server)
			}()
		}
	}()
	return ln.Addr().String()
}

// Behind a proxy that reports made-up PIDs, pgbot must still recognize its own
// sessions, and the reads carrying the filter must not overflow int4.
func TestIntegration_excludeSelf_proxiedPIDs(t *testing.T) {
	d := os.Getenv("PGBOT_TEST_DSN")
	if d == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	u, err := url.Parse(d)
	if err != nil || u.Host == "" || u.Query().Get("sslmode") != "disable" {
		t.Skip("needs a plaintext URL-style PGBOT_TEST_DSN to proxy")
	}
	u.Host = fakePIDProxy(t, u.Host)

	ctx := context.Background()
	target, err := Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer target.Close()

	c, err := target.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if c.Conn().PID() < 3_000_000_000 {
		t.Fatalf("the proxy did not rewrite the PID, got %d", c.Conn().PID())
	}
	// Look for c's session from another one: the filter always drops its own.
	var pid uint32
	if err := c.Conn().QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var visible bool
	sql := fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = %d AND pid <> pg_backend_pid())", pid)
	if err := target.Pool.QueryRow(ctx, target.ExcludeSelf(sql)).Scan(&visible); err != nil {
		t.Fatalf("self-exclusion behind a proxy: %v", err)
	}
	if visible {
		t.Errorf("pgbot's own session (pid %d) must be excluded behind a proxy", pid)
	}
}

// A pooler hands our backend to the next client with whatever we SET on it, so
// behind a proxy the safety pins must hold inside a transaction and nowhere else.
func TestIntegration_sharedBackend_noSessionState(t *testing.T) {
	d := os.Getenv("PGBOT_TEST_DSN")
	if d == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	u, err := url.Parse(d)
	if err != nil || u.Host == "" || u.Query().Get("sslmode") != "disable" {
		t.Skip("needs a plaintext URL-style PGBOT_TEST_DSN to proxy")
	}
	u.Host = fakePIDProxy(t, u.Host)
	ctx := context.Background()
	target, err := Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer target.Close()

	if err := target.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		for _, p := range sessionPins {
			var got string
			if err := tx.QueryRow(ctx, "SELECT current_setting('"+p.name+"')").Scan(&got); err != nil {
				return err
			}
			if want := strings.Trim(p.value, "'"); got != want {
				t.Errorf("inside a transaction %s = %q, want %q", p.name, got, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, p := range sessionPins {
		var changed bool
		if err := target.Pool.QueryRow(ctx, "SELECT setting <> reset_val FROM pg_settings WHERE name = '"+p.name+"'").Scan(&changed); err != nil {
			t.Fatal(err)
		}
		if changed {
			t.Errorf("%s is still changed on the backend after the transaction", p.name)
		}
	}
}
