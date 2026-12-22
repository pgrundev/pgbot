package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// The address leads to another database than last time, because it was created
// anew. The collector stops once to say so. It must not refuse for ever.
func TestIntegration_collectorAcceptsAReplacedDatabaseAtTheNextStart(t *testing.T) {
	dsn, _ := fixtureDB(t, 140000)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "h.db")
	h, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := connectionKey(dsn)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	if err := h.Write(context.Background(), sampler.Envelope{Batch: &telemetry.Batch{BatchID: "b", Epoch: "e", Start: at, End: at.Add(time.Minute),
		Target: telemetry.Target{Fingerprint: "replaced", Database: "gone"}}}); err != nil {
		t.Fatal(err)
	}
	if err := h.RememberConnection(key, "replaced"); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return runCollector(ctx, dsn, collectorFlags{mode: "eco", history: path, noInspect: true, quiet: true})
	}
	if err := run(); !errors.Is(err, sampler.ErrTargetChanged) {
		t.Fatalf("the change was not reported: %v", err)
	}
	if err := run(); err != nil {
		t.Errorf("the next start fails too: %v", err)
	}
}
