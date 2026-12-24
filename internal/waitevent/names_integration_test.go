package waitevent

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pgrundev/pggo"
)

// A name that PostgreSQL does not have explains nothing. pg_wait_events exists from
// 17 on; an entry has to be there, or be known to have left.
func TestIntegration_namesAreThoseOfTheServer(t *testing.T) {
	dsn := os.Getenv("PGBOT_TEST_DSN")
	if dsn == "" {
		t.Skip("set PGBOT_TEST_DSN to run integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := pggo.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close() //nolint:errcheck // test
	var version int
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 170000 {
		t.Skip("pg_wait_events is new in PostgreSQL 17")
	}
	rows, err := c.Query(ctx, `SELECT type, name FROM pg_wait_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	there := map[string]bool{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.Type, &e.Event); err != nil {
			t.Fatal(err)
		}
		there[key(e)] = true
		if x := Explain(e); x.Matched == Unknown {
			t.Errorf("nothing is known of %s:%s", e.Type, e.Event)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// first and last major version of those that not all of 17 to 19 have
	only := map[string][2]int{"lwlock:buffercontent": {14, 18}, "buffer:buffercleanup": {19, 99}, "buffer:bufferexclusive": {19, 99},
		"buffer:buffershareexclusive": {19, 99}, "buffer:buffershared": {19, 99}, "timeout:commitdelay": {19, 99},
		"io:aioiocompletion": {18, 99}, "io:aioiouringexecution": {18, 99}}
	for k := range events {
		if v, ok := only[k]; ok && (version/10000 < v[0] || version/10000 > v[1]) {
			continue
		}
		if !there[k] {
			t.Errorf("PostgreSQL %d has no %s", version/10000, k)
		}
	}
}
