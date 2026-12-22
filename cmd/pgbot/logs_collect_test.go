package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func TestLogsImportStoresOnceAndHidesText(t *testing.T) {
	dir := t.TempDir()
	hist, log := filepath.Join(dir, "h.db"), filepath.Join(dir, "postgresql.json")
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	h, err := history.Open(hist, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: "b", CollectorID: "c", Epoch: "e", Start: at, End: at.Add(time.Minute),
		Target: telemetry.Target{Fingerprint: "fp", Database: "app", VersionNum: 170000}}
	if err := h.Write(context.Background(), sampler.Envelope{Batch: b}); err != nil {
		t.Fatal(err)
	}
	h.Close()
	var lines strings.Builder
	for i, db := range []string{"app", "app", "other", ""} {
		fmt.Fprintf(&lines, `{"timestamp":"2026-03-01 10:00:%02d.000 UTC","pid":7,"session_id":"s.1","line_num":%d,"error_severity":"ERROR","state_code":"22012","dbname":%q,"message":"canary-m","statement":"select 'canary-s'"}`+"\n", i, i+1, db)
	}
	if err := os.WriteFile(log, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(f logsImportFlags) string {
		t.Helper()
		f.window.path = hist
		var out bytes.Buffer
		if err := runLogsImport(context.Background(), strings.NewReader(lines.String()), &out, log, f, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if s := run(logsImportFlags{}); !strings.Contains(s, "stored 2 new events") || !strings.Contains(s, "1 of other databases") || !strings.Contains(s, "1 naming no database") {
		t.Error(s)
	}
	if s := run(logsImportFlags{}); !strings.Contains(s, "stored 0 new events") {
		t.Errorf("a second import stored events again: %s", s)
	}
	if s := run(logsImportFlags{jsonOut: true, window: historyFlags{from: "2026-03-01 10:00:01"}}); strings.Contains(s, "canary") || !strings.Contains(s, `"events":1`) {
		t.Error(s)
	}
	raw, _ := os.ReadFile(hist)
	wal, _ := os.ReadFile(hist + "-wal")
	if bytes.Contains(append(raw, wal...), []byte("canary")) {
		t.Error("log text reached the disk")
	}
}
