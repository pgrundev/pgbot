package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/incident"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

func connections(at time.Time, used float64) sampler.Envelope {
	b := &telemetry.Batch{SchemaVersion: telemetry.SchemaVersion, BatchID: at.Format(time.RFC3339), Target: telemetry.Target{Fingerprint: "t1", Database: "app"}, Start: at, End: at.Add(time.Minute),
		Coverage: telemetry.Coverage{WallSeconds: 60, CoveredSeconds: 60, Polls: 6}, Queries: []telemetry.QueryDelta{{QueryID: "1", Calls: 10, TotalMS: 10}},
		Snapshot: json.RawMessage(`{"findings":[{"id":"connection_saturation","severity":"warn"},{"id":"x","severity":"info"}]}`)}
	for name, v := range map[string]float64{"pg_connections_used": used, "pg_connections_usable": 100} {
		b.Metrics = append(b.Metrics, telemetry.Metric{Name: name, Kind: telemetry.KindGauge, Unit: "connections", At: at, Value: v})
	}
	return sampler.Envelope{Batch: b}
}

func TestWatcherKeepsIncidentsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	start := time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)
	var log []string
	step := func(minute int, used float64) {
		t.Helper()
		s, err := history.Open(path, history.Limits{}) // as after a restart
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close() //nolint:errcheck // test
		w := &Watcher{History: s, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }}
		e := connections(start.Add(time.Duration(minute)*time.Minute), used)
		if err := s.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the same batch again changes nothing
			if err := w.Write(context.Background(), e); err != nil {
				t.Fatal(err)
			}
		}
	}
	step(0, 90)
	step(1, 97)
	step(2, 91)
	step(3, 10)
	want := []string{"incident opened [warn] Connections near the limit: 90%, expected below 85%", "incident escalated [critical] Connections near the limit: 97%, expected below 85%",
		"incident resolved [critical] Connections near the limit: 10% (recovered)"}
	if strings.Join(log, "\n") != strings.Join(want, "\n") {
		t.Errorf("log:\n%s", strings.Join(log, "\n"))
	}
	s, err := history.Open(path, history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	r, err := s.Report(history.Options{From: start, To: start.Add(time.Hour), Section: "incidents"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Incidents) != 1 {
		t.Fatalf("%+v", r.Incidents)
	}
	in := r.Incidents[0]
	if in.Severity != "critical" || in.Peak != 0.97 || in.ResolvedAt == nil || in.ResolvedReason != "recovered" || !strings.Contains(string(in.Evidence), `"connections_used":97`) ||
		!strings.Contains(string(in.Evidence), `"findings":[{"id":"connection_saturation","severity":"warn"}]`) {
		t.Errorf("%+v %s", in, in.Evidence)
	}
	if r, err = s.Report(history.Options{From: start.Add(10 * time.Minute), To: start.Add(time.Hour), Section: "incidents"}); err != nil || len(r.Incidents) != 0 {
		t.Errorf("a period without incidents: %+v %v", r, err)
	}
}

func TestWatcherNeverStopsCollection(t *testing.T) {
	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	w := &Watcher{History: s, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }}
	now := time.Now().UTC()
	broken := connections(now, 1)
	broken.End = broken.Start
	for range 3 {
		if err := w.Write(context.Background(), broken); err != nil {
			t.Error(err)
		}
	}
	if err := w.Write(context.Background(), connections(now, 1)); err != nil {
		t.Error(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(context.Background(), connections(now.Add(time.Minute), 1)); err != nil {
		t.Error(err)
	}
	w.History = nil // panics
	if err := w.Write(context.Background(), connections(now.Add(time.Minute), 1)); err != nil {
		t.Error(err)
	}
	log = slices.DeleteFunc(log, func(s string) bool { return strings.HasPrefix(s, "fixes ") }) // these say the same
	if len(log) != 4 || !strings.Contains(log[1], "again") {
		t.Errorf("%q", log)
	}
}

func TestOverridesReachTheWatcher(t *testing.T) {
	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	off := false
	w := &Watcher{History: s, Rules: []incident.Override{{Kind: incident.Saturation, Enabled: &off}}, Logf: func(f string, a ...any) { t.Errorf(f, a...) }}
	if err := w.Write(context.Background(), connections(time.Now(), 99)); err != nil {
		t.Error(err)
	}
}

func TestIncidentsExpireWithTheHistory(t *testing.T) {
	s, err := history.Open(filepath.Join(t.TempDir(), "h.db"), history.Limits{Detail: time.Hour, Retention: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test
	w := &Watcher{History: s, Logf: func(string, ...any) {}}
	old := time.Now().UTC().Add(-48 * time.Hour)
	for _, e := range []sampler.Envelope{connections(old, 99), connections(old.Add(time.Minute), 1), connections(time.Now().UTC().Add(-time.Minute), 99)} {
		if err := s.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
		if err := w.Write(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	r, err := s.Report(history.Options{From: old.Add(-time.Hour), To: time.Now(), Section: "incidents"})
	if err != nil || len(r.Incidents) != 1 || r.Incidents[0].ResolvedAt != nil {
		t.Errorf("%+v %v", r, err)
	}
}
