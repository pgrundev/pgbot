package main

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
)

// PostgreSQL refuses to drop one partition's part of a partitioned index,
// and a partitioned index CONCURRENTLY.
func TestIntegration_partitionIndexIsNotDroppedAlone(t *testing.T) {
	dsn, _ := fixtureDB(t, 140000,
		`CREATE TABLE p (a int, b int) PARTITION BY RANGE (a)`, `CREATE TABLE p1 PARTITION OF p FOR VALUES FROM (0) TO (9)`,
		`CREATE INDEX p_b ON p (b)`, `CREATE INDEX p_b_again ON p (b)`,
		`CREATE TABLE plain (b int)`, `CREATE INDEX plain_b ON plain (b)`, `CREATE INDEX plain_b_again ON plain (b)`)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	target, err := conn.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	c, err := collect.Run(ctx, target, collect.Options{Interval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	as, _ := analysis.Indexes(analysis.Evidence{Snapshot: c})
	got := map[string]string{}
	for _, a := range as {
		got[a.Object] = a.SQL
	}
	// The whole index can go, though not CONCURRENTLY.
	want := map[string]string{"public.plain_b_again": "DROP INDEX CONCURRENTLY public.plain_b_again;", "public.p_b_again": "DROP INDEX public.p_b_again;"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}
