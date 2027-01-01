package conn

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/pgrundev/pggo"
)

func TestMayBeRefusedParam(t *testing.T) {
	pg := func(code, msg string) error {
		return &pggo.ConnectError{Addr: "x:5432", Err: &pggo.PgError{Severity: "FATAL", Code: code, Message: msg}}
	}
	for _, e := range []error{
		pg("08P01", "unsupported startup parameter: pgbot.direct"), // PgBouncer
		pg("0A000", "Feature not supported: RDS Proxy currently doesn't support the option pgbot.direct"),
		pg("XX000", "something a pooler of tomorrow says"),
		pg("28P01", "startup parameter not allowed"), // its text wins over its code
		&pggo.ConnectError{Err: io.EOF},              // hangs up without a word
		&pggo.ConnectError{Err: &net.OpError{Op: "read", Err: syscall.ECONNRESET}},
	} {
		if !mayBeRefusedParam(e) {
			t.Errorf("not tried again without the parameter: %v", e)
		}
	}
	for _, e := range []error{
		nil,
		pg("28P01", "password authentication failed for user \"app\""),
		pg("3D000", "database \"nope\" does not exist"),
		pg("53300", "sorry, too many clients already"),
		pg("57P03", "the database system is starting up"),
		&pggo.ConnectError{Err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}},
		&pggo.ConnectError{Err: &pggo.AuthError{Err: errors.New("server requested a password but none was provided")}},
		&pggo.ConnectError{Err: &pggo.TLSError{Err: errors.New("server refused TLS")}},
	} {
		if mayBeRefusedParam(e) {
			t.Errorf("%v misread as a refused startup parameter", e)
		}
	}
}

// refusingProxy forwards to a PostgreSQL server, but answers a startup message that
// carries pgbot's parameter with answer (an ErrorResponse, or nil to hang up).
// It counts the connections.
func refusingProxy(t *testing.T, backend string, answer []byte) (addr string, seen *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	seen = &atomic.Int32{}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			seen.Add(1)
			go func() {
				defer c.Close()
				var msg []byte
				for {
					head := make([]byte, 8)
					if _, err := io.ReadFull(c, head); err != nil {
						return
					}
					rest := make([]byte, binary.BigEndian.Uint32(head)-8)
					if _, err := io.ReadFull(c, rest); err != nil {
						return
					}
					if binary.BigEndian.Uint32(head[4:]) != 80877103 { // not an SSLRequest
						msg = append(head, rest...)
						break
					}
					_, _ = c.Write([]byte{'N'})
				}
				if bytes.Contains(msg, []byte(sharedProbeParam)) {
					_, _ = c.Write(answer)
					return
				}
				if backend == "" {
					// Just enough of a server for the driver to call it connected.
					_, _ = c.Write([]byte("R\x00\x00\x00\x08\x00\x00\x00\x00" +
						"S\x00\x00\x00\x19client_encoding\x00UTF8\x00" +
						"S\x00\x00\x00\x17DateStyle\x00ISO, MDY\x00" +
						"Z\x00\x00\x00\x05I"))
					_, _ = io.Copy(io.Discard, c)
					return
				}
				s, err := net.Dial("tcp", backend)
				if err != nil {
					return
				}
				defer s.Close()
				_, _ = s.Write(msg)
				go func() { _, _ = io.Copy(s, c); s.Close() }()
				_, _ = io.Copy(c, s)
			}()
		}
	}()
	return l.Addr().String(), seen
}

func errorResponse(code, message string) []byte {
	body := []byte("SFATAL\x00C" + code + "\x00M" + message + "\x00\x00")
	return append(binary.BigEndian.AppendUint32([]byte{'E'}, uint32(len(body)+4)), body...)
}

var refusals = map[string][]byte{
	"PgBouncer": errorResponse("08P01", "unsupported startup parameter: pgbot.direct"),
	"RDS Proxy": errorResponse("0A000", "Feature not supported: RDS Proxy currently doesn't support this option"),
	"no words":  nil,
}

func TestConnectMarkedThroughRefusingPooler(t *testing.T) {
	try := func(answer []byte) (bool, int32, error) {
		addr, seen := refusingProxy(t, "", answer)
		cfg, err := pggo.ParseConfig("postgres://app@" + addr + "/app?sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		c, shared, err := connectMarked(context.Background(), cfg)
		if err == nil {
			c.Close()
		}
		return shared, seen.Load(), err
	}
	for name, answer := range refusals {
		if shared, seen, err := try(answer); err != nil || !shared || seen != 2 {
			t.Errorf("%s: shared=%v attempts=%d err=%v", name, shared, seen, err)
		}
	}
	// A wrong password is reported as it is, after one attempt.
	if shared, seen, err := try(errorResponse("28P01", "password authentication failed")); err == nil || shared || seen != 1 {
		t.Errorf("wrong password: shared=%v attempts=%d err=%v", shared, seen, err)
	}
}

// Any pooler that refuses the parameter, in whatever words: pgbot connects, and
// treats the sessions as shared.
func TestIntegration_poolerRefusesInItsOwnWords(t *testing.T) {
	d := os.Getenv("PGBOT_TEST_DSN")
	if d == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	cfg, err := pggo.ParseConfig(d)
	if err != nil {
		t.Fatal(err)
	}
	backend := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	for name, answer := range refusals {
		t.Run(name, func(t *testing.T) {
			addr, _ := refusingProxy(t, backend, answer)
			u, err := url.Parse(d)
			if err != nil {
				t.Fatal(err)
			}
			u.Host = addr
			q := u.Query()
			q.Set("sslmode", "disable")
			u.RawQuery = q.Encode()
			target, err := Connect(context.Background(), u.String())
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer target.Close()
			if !target.Pooler.Detected || !target.Pooler.SharedSessions {
				t.Errorf("not treated as a pooler: %+v", target.Pooler)
			}
			var ro string
			if err := target.Pool.QueryRow(context.Background(), "SELECT current_setting('default_transaction_read_only')").Scan(&ro); err != nil || ro != "off" {
				t.Errorf("a session setting was left behind: default_transaction_read_only=%q, %v", ro, err)
			}
		})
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
